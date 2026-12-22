package s3

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	lifecycleBase     = Base + "-admin/lifecycle"
	lifecycleBatch    = 50 // per operation, per rule, per sweep
	lifecycleMaxRules = 64
)

var uploadIDShape = regexp.MustCompile(`^[0-9a-f]{24}\.[a-z0-9]+$`)

type lifecycleRule struct {
	ID           int64  `db:"id" json:"id"`
	Bucket       string `db:"bucket" json:"bucket"`
	Prefix       string `db:"prefix" json:"prefix"`
	ExpireDays   int    `db:"expire_days" json:"expireDays"`
	InactiveDays int    `db:"inactive_days" json:"inactiveDays"`
	Enabled      bool   `db:"enabled" json:"enabled"`
}

type lifecycleReport struct {
	Objects int  `json:"objects"`
	Uploads int  `json:"uploads"`
	Failed  int  `json:"failed"`
	More    bool `json:"more"`
}

type storageLifecycle struct {
	app core.App
	// Changes to rules and scheduled/manual runs have one order. Request
	// writes use only a bucket lock; a sweep reselects under that same lock.
	mu      sync.Mutex
	buckets [128]sync.RWMutex
	cursors map[[2]int64]lifecycleCandidate
	wake    func()
}

func newLifecycle(app core.App) *storageLifecycle {
	return &storageLifecycle{app: app, cursors: make(map[[2]int64]lifecycleCandidate)}
}

func (l *storageLifecycle) bucketLock(bucket string) *sync.RWMutex {
	h := fnv.New32a()
	_, _ = io.WriteString(h, bucket)
	return &l.buckets[h.Sum32()%uint32(len(l.buckets))]
}

func (l *storageLifecycle) bootstrap() error {
	_, err := l.app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_s3_lifecycle (
		id INTEGER PRIMARY KEY, bucket TEXT NOT NULL, prefix TEXT NOT NULL,
		expire_days INTEGER NOT NULL, inactive_days INTEGER NOT NULL, enabled INTEGER NOT NULL,
		UNIQUE(bucket,prefix));
		CREATE INDEX IF NOT EXISTS _nb_s3_lifecycle_modified ON _nb_s3_objects(bucket,modified,key);
		CREATE INDEX IF NOT EXISTS _nb_s3_lifecycle_uploads ON _nb_s3_parts(bucket,created,upload) WHERE part=0;
		CREATE INDEX IF NOT EXISTS _nb_s3_lifecycle_activity ON _nb_s3_parts(upload,created);`).Execute()
	return err
}

func (l *storageLifecycle) routes(e *core.ServeEvent) {
	admin := apis.RequireSuperuserAuth()
	e.Router.GET(lifecycleBase+"/rules", l.listHTTP).Bind(admin)
	e.Router.PUT(lifecycleBase+"/rules", l.putHTTP).Bind(admin, apis.BodyLimit(8<<10))
	e.Router.DELETE(lifecycleBase+"/rules/{id}", l.deleteHTTP).Bind(admin)
	e.Router.GET(lifecycleBase+"/preview", l.previewHTTP).Bind(admin)
	e.Router.POST(lifecycleBase+"/preview", l.previewRuleHTTP).Bind(admin, apis.BodyLimit(8<<10))
	e.Router.POST(lifecycleBase+"/sweep", l.sweepHTTP).Bind(admin, apis.BodyLimit(128))
}

func decodeLifecycle(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errInput
	}
	return nil
}

func (l *storageLifecycle) rules() ([]lifecycleRule, error) {
	rows := []lifecycleRule{}
	err := l.app.DB().NewQuery(`SELECT * FROM _nb_s3_lifecycle ORDER BY bucket,prefix`).All(&rows)
	return rows, err
}

func (l *storageLifecycle) listHTTP(e *core.RequestEvent) error {
	rows, err := l.rules()
	if err != nil {
		return e.InternalServerError("Could not load lifecycle rules.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": rows})
}

const lifecycleInvalidMessage = "Give a valid S3 bucket, an optional literal prefix and at least one age in days (1–3650; 0 disables that action)."

func (rule lifecycleRule) valid() bool {
	return rule.ID == 0 && bucketShape.MatchString(rule.Bucket) && len(rule.Prefix) <= 1024 &&
		!strings.ContainsFunc(rule.Prefix, unicode.IsControl) && rule.ExpireDays >= 0 && rule.ExpireDays <= 3650 &&
		rule.InactiveDays >= 0 && rule.InactiveDays <= 3650 && rule.ExpireDays+rule.InactiveDays > 0
}

func (l *storageLifecycle) previewRuleHTTP(e *core.RequestEvent) error {
	var rule lifecycleRule
	if decodeLifecycle(e.Request, &rule) != nil || !rule.valid() {
		return e.BadRequestError(lifecycleInvalidMessage, nil)
	}
	var out lifecycleReport
	guard := l.bucketLock(rule.Bucket)
	guard.Lock()
	l.apply(rule, time.Now(), true, &out, map[[3]string]bool{})
	guard.Unlock()
	return e.JSON(http.StatusOK, out)
}

func (l *storageLifecycle) putHTTP(e *core.RequestEvent) error {
	var rule lifecycleRule
	if decodeLifecycle(e.Request, &rule) != nil || !rule.valid() {
		return e.BadRequestError(lifecycleInvalidMessage, nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	p := dbx.Params{"b": rule.Bucket, "k": rule.Prefix, "expire": rule.ExpireDays, "inactive": rule.InactiveDays, "enabled": rule.Enabled, "cap": lifecycleMaxRules}
	res, err := l.app.DB().NewQuery(`INSERT INTO _nb_s3_lifecycle(bucket,prefix,expire_days,inactive_days,enabled)
		SELECT {:b},{:k},{:expire},{:inactive},{:enabled}
		WHERE EXISTS (SELECT 1 FROM _nb_s3_lifecycle WHERE bucket={:b} AND prefix={:k})
		OR (SELECT count(*) FROM _nb_s3_lifecycle)<{:cap}
		ON CONFLICT(bucket,prefix) DO UPDATE SET expire_days=excluded.expire_days,inactive_days=excluded.inactive_days,enabled=excluded.enabled`).Bind(p).Execute()
	if err != nil {
		return e.InternalServerError("Could not save the lifecycle rule.", nil)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e.BadRequestError("At most 64 lifecycle rules are supported.", nil)
	}
	if err := l.app.DB().NewQuery(`SELECT * FROM _nb_s3_lifecycle WHERE bucket={:b} AND prefix={:k}`).Bind(p).One(&rule); err != nil {
		return e.InternalServerError("Could not read the lifecycle rule.", nil)
	}
	delete(l.cursors, [2]int64{rule.ID, 0})
	delete(l.cursors, [2]int64{rule.ID, 1})
	if l.wake != nil {
		l.wake()
	}
	return e.JSON(http.StatusOK, rule)
}

func (l *storageLifecycle) deleteHTTP(e *core.RequestEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	res, err := l.app.DB().NewQuery(`DELETE FROM _nb_s3_lifecycle WHERE id={:id}`).Bind(dbx.Params{"id": e.Request.PathValue("id")}).Execute()
	if err != nil {
		return e.InternalServerError("Could not remove the lifecycle rule.", nil)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e.NotFoundError("Lifecycle rule not found.", nil)
	}
	id, _ := strconv.ParseInt(e.Request.PathValue("id"), 10, 64)
	delete(l.cursors, [2]int64{id, 0})
	delete(l.cursors, [2]int64{id, 1})
	if l.wake != nil {
		l.wake()
	}
	return e.NoContent(http.StatusNoContent)
}

func (l *storageLifecycle) previewHTTP(e *core.RequestEvent) error {
	report, err := l.run(time.Now(), true)
	if err != nil {
		return e.InternalServerError("Could not preview lifecycle cleanup.", nil)
	}
	return e.JSON(http.StatusOK, report)
}

func (l *storageLifecycle) sweepHTTP(e *core.RequestEvent) error {
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if decodeLifecycle(e.Request, &in) != nil || !in.Confirm {
		return e.BadRequestError("Confirm permanent deletion before running lifecycle cleanup.", nil)
	}
	report, err := l.run(time.Now(), false)
	if err != nil {
		return e.InternalServerError("Could not start lifecycle cleanup.", nil)
	}
	return e.JSON(http.StatusOK, report)
}

func (l *storageLifecycle) scheduledSweep() {
	res, err := l.run(time.Now(), false)
	if err != nil || res.Failed > 0 {
		l.app.Logger().Warn("S3 lifecycle cleanup could not finish all work", "failed", res.Failed, "error", err)
	}
}

func cutoffMillis(now time.Time, days int) int64 {
	return now.UnixMilli() - int64(days)*86400000
}

type lifecycleCandidate struct {
	Key    string `db:"key"`
	Upload string `db:"upload"`
	Stamp  int64  `db:"stamp"`
}

func (l *storageLifecycle) run(now time.Time, preview bool) (lifecycleReport, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out lifecycleReport
	rules, err := l.rules()
	if err != nil {
		return out, err
	}
	seen := map[[3]string]bool{}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		guard := l.bucketLock(rule.Bucket)
		guard.Lock()
		l.apply(rule, now, preview, &out, seen)
		guard.Unlock()
	}
	return out, nil
}

func (l *storageLifecycle) apply(rule lifecycleRule, now time.Time, preview bool, out *lifecycleReport, seen map[[3]string]bool) {
	for mode, days := range []int{rule.ExpireDays, rule.InactiveDays} {
		if days <= 0 {
			continue
		}
		key := [2]int64{rule.ID, int64(mode)}
		cursor := lifecycleCandidate{Stamp: math.MinInt64}
		if !preview {
			if previous, ok := l.cursors[key]; ok {
				cursor = previous
			}
		}
		p := dbx.Params{"b": rule.Bucket, "prefix": rule.Prefix, "limit": lifecycleBatch + 1, "cut": cutoffMillis(now, days), "after": cursor.Stamp}
		var due []lifecycleCandidate
		var err error
		if mode == 0 {
			p["name"] = cursor.Key
			err = l.app.DB().NewQuery(`SELECT key,modified AS stamp FROM _nb_s3_objects WHERE bucket={:b} AND modified<={:cut}
				AND (modified,key)>({:after},{:name}) AND substr(key,1,length({:prefix}))={:prefix} COLLATE BINARY
				ORDER BY modified,key LIMIT {:limit}`).Bind(p).All(&due)
		} else {
			p["name"] = cursor.Upload
			err = l.app.DB().NewQuery(`SELECT marker.key,marker.upload,marker.created AS stamp FROM _nb_s3_parts marker
				WHERE marker.part=0 AND marker.bucket={:b} AND marker.created<={:cut}
				AND (marker.created,marker.upload)>({:after},{:name}) AND substr(marker.key,1,length({:prefix}))={:prefix} COLLATE BINARY
				AND NOT EXISTS (SELECT 1 FROM _nb_s3_parts active WHERE active.upload=marker.upload AND active.created>{:cut})
				ORDER BY marker.created,marker.upload LIMIT {:limit}`).Bind(p).All(&due)
		}
		if !preview && err == nil {
			// Rotate through batches even when the earliest files fail deletion.
			if len(due) > lifecycleBatch {
				l.cursors[key] = due[lifecycleBatch-1]
			} else {
				delete(l.cursors, key)
			}
		}
		l.applyCandidates(rule, due, preview, out, seen, mode == 1, err)
	}
}

func (l *storageLifecycle) applyCandidates(rule lifecycleRule, due []lifecycleCandidate, preview bool, out *lifecycleReport, seen map[[3]string]bool, multipart bool, err error) {
	if err != nil {
		out.Failed++
		return
	}
	if len(due) > lifecycleBatch {
		out.More = true
		due = due[:lifecycleBatch]
	}
	if len(due) == 0 {
		return
	}
	var objects []string
	if !preview && !multipart {
		// On Windows, legacy alternate names, casing and path separators can
		// identify the same file. On Linux, non-canonical spellings can too.
		// Never delete bytes belonging to a different indexed key.
		query := `SELECT key FROM _nb_s3_objects WHERE bucket={:b}`
		if runtime.GOOS != "windows" {
			query += ` AND (instr(key,'//')>0 OR instr(key,'/./')>0 OR substr(key,1,2)='./' OR substr(key,-2)='/.' OR substr(key,-1)='/')`
		}
		if err := l.app.DB().NewQuery(query).Bind(dbx.Params{"b": rule.Bucket}).Column(&objects); err != nil {
			out.Failed += len(due)
			return
		}
	}
	for _, candidate := range due {
		id := [3]string{rule.Bucket, candidate.Key, candidate.Upload}
		if seen[id] {
			continue
		}
		seen[id] = true
		if multipart {
			if !preview && l.removeUpload(candidate.Upload) != nil {
				out.Failed++
				continue
			}
			out.Uploads++
		} else {
			if !preview && l.removeObject(rule.Bucket, candidate.Key, objects) != nil {
				out.Failed++
				continue
			}
			out.Objects++
		}
	}
}

func openStorageRoot(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errInput
	}
	return os.OpenRoot(path)
}

func (l *storageLifecycle) removeObject(bucket, key string, others []string) error {
	path, err := objectPath(l.app, bucket, key)
	if err != nil {
		return err
	}
	// Legacy non-canonical candidates are deliberately skipped rather than
	// risking their alias. Windows object aliases are also checked by file ID.
	name := filepath.FromSlash(key)
	if name != filepath.Clean(name) || filepath.ToSlash(name) != key || !filepath.IsLocal(name) {
		return errInput
	}
	base := filepath.Join(dataRoot(l.app), "objects", bucket)
	if err := removeObjectFile(base, path, name, key, others); err != nil {
		return err
	}
	_, err = l.app.DB().NewQuery(`DELETE FROM _nb_s3_objects WHERE bucket={:b} AND key={:k}`).Bind(dbx.Params{"b": bucket, "k": key}).Execute()
	return err
}

func removeObjectFile(base, path, name, key string, others []string) error {
	root, err := openStorageRoot(base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	// A path through a symlink must not delete a different logical object.
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errInput
		}
	}
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return errInput
	}
	for _, other := range others {
		if other == key {
			continue
		}
		alt := filepath.Clean(filepath.FromSlash(other))
		if !filepath.IsLocal(alt) {
			continue
		}
		if path == filepath.Join(base, alt) {
			return errInput
		}
		if runtime.GOOS == "windows" {
			otherInfo, err := root.Stat(alt)
			if err == nil && os.SameFile(info, otherInfo) {
				return errInput
			}
		}
	}
	return root.Remove(name)
}

func (l *storageLifecycle) removeUpload(id string) error {
	if !uploadIDShape.MatchString(id) {
		return fmt.Errorf("invalid stored multipart id")
	}
	root, err := openStorageRoot(filepath.Join(dataRoot(l.app), "parts"))
	if err == nil {
		defer root.Close()
		if err = root.RemoveAll(id); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_, err = l.app.DB().NewQuery(`DELETE FROM _nb_s3_parts WHERE upload={:u}`).Bind(dbx.Params{"u": id}).Execute()
	return err
}
