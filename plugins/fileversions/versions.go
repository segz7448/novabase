// Package fileversions preserves replaced single-file fields on local storage.
package fileversions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/forms"
	"github.com/segz7448/novabase/tools/filesystem"
	"github.com/segz7448/novabase/tools/hook"
	"github.com/segz7448/novabase/tools/sealedfs"
	"github.com/segz7448/novabase/tools/security"
)

const table = "_nb_file_versions"
const maxFile = 20 << 20
const maxTotal = 256 << 20
const keep = 10

type plugin struct {
	app               core.App
	collection, field string
}
type entry struct {
	ID      string `db:"id" json:"id"`
	Name    string `db:"name" json:"name"`
	Size    int64  `db:"size" json:"size"`
	Created string `db:"created" json:"created"`
}

// Register enables history for one explicitly selected local file field.
func Register(app core.App, selection string) error {
	if selection == "" {
		return nil
	}
	collection, field, ok := strings.Cut(selection, ".")
	if !ok || collection == "" || field == "" || strings.HasPrefix(collection, "_") {
		return errors.New("file versioning needs a non-system collection and field: collection.field")
	}
	p := &plugin{app: app, collection: collection, field: field}
	core.EnableAtomicRecordWrites(app)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := os.MkdirAll(p.dir(), 0700); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_file_versions (
  id TEXT PRIMARY KEY, collection_id TEXT NOT NULL, record_id TEXT NOT NULL, field_id TEXT NOT NULL,
  name TEXT NOT NULL,size INTEGER NOT NULL,created TEXT NOT NULL);
  CREATE INDEX IF NOT EXISTS ix_nb_file_versions_scope ON _nb_file_versions(collection_id,record_id,field_id,created);`).Execute()
		return err
	})
	app.Cron().MustAdd("__nbFileVersionsCleanup__", "29 * * * *", p.cleanup)
	app.OnRecordDeleteExecute(collection).Bind(&hook.Handler[*core.RecordEvent]{Priority: -90, Func: p.discardRecord})
	app.OnRecordUpdateExecute(collection).Bind(&hook.Handler[*core.RecordEvent]{Priority: -90, Func: p.capture})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		group := e.Router.Group("/api/novabase/file-versions/{record}").Bind(apis.RequireAuth())
		group.GET("", p.list)
		group.POST("/{version}/restore", p.restore).Bind(apis.BodyLimit(8 << 10))
		return e.Next()
	})
	return nil
}

func (p *plugin) dir() string { return filepath.Join(p.app.DataDir(), "file_versions") }
func (p *plugin) fieldFor(c *core.Collection) *core.FileField {
	if c.Name != p.collection || c.IsView() || c.System {
		return nil
	}
	f, _ := c.Fields.GetByName(p.field).(*core.FileField)
	if f == nil || f.IsMultiple() || f.Hidden || f.System {
		return nil
	}
	return f
}

// ConfigurationReady checks that the selected local file field is usable.
func ConfigurationReady(app core.App, selection string) bool {
	name, field, ok := strings.Cut(selection, ".")
	if !ok || name == "" || field == "" || strings.HasPrefix(name, "_") || app.Settings().S3.Enabled {
		return false
	}
	c, err := app.FindCachedCollectionByNameOrId(name)
	return err == nil && (&plugin{collection: name, field: field}).fieldFor(c) != nil
}

func (p *plugin) scope(r *core.Record, f *core.FileField) dbx.Params {
	return dbx.Params{"col": r.Collection().Id, "rec": r.Id, "field": f.Id}
}

const byScope = `collection_id={:col} AND record_id={:rec} AND field_id={:field}`

func (p *plugin) capture(e *core.RecordEvent) error {
	f := p.fieldFor(e.Record.Collection())
	if f == nil || e.App.Settings().S3.Enabled {
		return e.Next()
	}
	old, err := e.App.FindRecordById(e.Record.Collection(), e.Record.Id)
	if err != nil {
		return err
	}
	previous := old.GetString(f.Name)
	if previous == "" || (len(e.Record.GetUnsavedFiles(f.Name)) == 0 && previous == e.Record.GetString(f.Name)) {
		return e.Next()
	}
	if _, ok := e.App.NonconcurrentDB().(*dbx.Tx); !ok || e.App.TxInfo() == nil {
		return errors.New("file history requires the primary transaction")
	}
	key := security.RandomString(32)
	if !filepath.IsLocal(previous) || filepath.Base(previous) != previous {
		return errors.New("invalid stored file name")
	}
	n, err := p.copyBlob(e.Context, e.App, old.BaseFilesPath()+"/"+previous, key)
	if err != nil {
		return err
	}
	dst := filepath.Join(p.dir(), key)
	e.App.TxInfo().OnComplete(func(txErr error) error {
		if txErr != nil {
			_ = os.Remove(dst)
		}
		return nil
	})
	args := p.scope(old, f)
	args["id"], args["name"], args["size"], args["created"] = key, previous, n, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	_, err = e.App.DB().NewQuery(`INSERT INTO _nb_file_versions (id,collection_id,record_id,field_id,name,size,created) VALUES ({:id},{:col},{:rec},{:field},{:name},{:size},{:created})`).Bind(args).Execute()
	if err != nil {
		return err
	}
	var prune []entry
	args["keep"] = keep
	if err := e.App.DB().NewQuery(`SELECT id,name,size,created FROM _nb_file_versions WHERE ` + byScope + ` ORDER BY created DESC, id DESC LIMIT -1 OFFSET {:keep}`).Bind(args).All(&prune); err != nil {
		return err
	}
	for _, item := range prune {
		if _, err := e.App.DB().Delete(table, dbx.HashExp{"id": item.ID}).Execute(); err != nil {
			return err
		}
		e.App.TxInfo().OnComplete(func(txErr error) error {
			if txErr == nil {
				_ = os.Remove(filepath.Join(p.dir(), item.ID))
			}
			return nil
		})
	}
	var total int64
	if err := e.App.DB().NewQuery(`SELECT COALESCE(SUM(size),0) FROM _nb_file_versions`).Row(&total); err != nil {
		return err
	}
	if total > maxTotal {
		return errors.New("local file history quota exceeded")
	}
	return e.Next()
}

func (p *plugin) copyBlob(ctx context.Context, app core.App, source, key string) (int64, error) {
	fs, err := app.NewFilesystem()
	if err != nil {
		return 0, err
	}
	defer fs.Close()
	fs.SetContext(ctx)
	r, err := fs.GetReader(source)
	if err != nil {
		return 0, fmt.Errorf("read previous file for history: %w", err)
	}
	defer r.Close()
	dst := filepath.Join(p.dir(), key)
	w, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, err
	}
	// history is encrypted like the file it was taken from
	var out io.Writer = w
	var sealed io.WriteCloser
	if c := sealedfs.From(app.Store()); c.Encrypts() {
		if sealed, err = c.NewWriter(ctx, w); err != nil {
			_ = w.Close()
			_ = os.Remove(dst)
			return 0, err
		}
		out = sealed
	}
	n, err := io.Copy(out, io.LimitReader(r, maxFile+1))
	if sealed != nil && err == nil {
		err = sealed.Close()
	}
	err = errors.Join(err, w.Sync(), w.Close())
	if err == nil {
		d, openErr := os.Open(p.dir())
		if openErr == nil {
			err = errors.Join(d.Sync(), d.Close())
		} else {
			err = openErr
		}
	}
	if err != nil || n == 0 || n > maxFile {
		_ = os.Remove(dst)
		if err == nil {
			err = errors.New("previous file exceeds the history capture limit or is empty")
		}
		return 0, err
	}
	return n, nil
}

func (p *plugin) resolve(app core.App, e *core.RequestEvent, action string) (*core.Record, *core.FileField, error) {
	if app.Settings().S3.Enabled {
		return nil, nil, e.NotFoundError("File history is disabled for remote object storage.", nil)
	}
	c, err := app.FindCachedCollectionByNameOrId(p.collection)
	if err != nil {
		return nil, nil, e.NotFoundError("", nil)
	}
	f := p.fieldFor(c)
	if f == nil {
		return nil, nil, e.NotFoundError("", nil)
	}
	if err := apis.CheckRecordActionRateLimit(e, c, action); err != nil {
		return nil, nil, err
	}
	r, err := app.FindRecordById(c, e.Request.PathValue("record"))
	if err != nil {
		return nil, nil, e.NotFoundError("", nil)
	}
	info, err := e.RequestInfo()
	if err != nil {
		return nil, nil, err
	}
	view := *info
	view.Method = "GET"
	view.Body = nil
	if ok, _ := app.CanAccessRecord(r, &view, c.ViewRule); !ok {
		return nil, nil, e.NotFoundError("", nil)
	}
	return r, f, nil
}

func (p *plugin) list(e *core.RequestEvent) error {
	r, f, err := p.resolve(e.App, e, "view")
	if err != nil {
		return err
	}
	list := []entry{}
	if err := e.App.DB().NewQuery(`SELECT id,name,size,created FROM _nb_file_versions WHERE ` + byScope + ` ORDER BY created DESC, id DESC LIMIT 10`).Bind(p.scope(r, f)).All(&list); err != nil {
		return err
	}
	e.Response.Header().Set("Cache-Control", "no-store")
	return e.JSON(200, map[string]any{"versions": list})
}

func (p *plugin) restore(e *core.RequestEvent) error {
	e.Response.Header().Set("Cache-Control", "no-store")
	var current string
	err := e.App.RunInTransaction(func(tx core.App) error {
		r, f, err := p.resolve(tx, e, "update")
		if err != nil {
			return err
		}
		args := p.scope(r, f)
		args["id"] = e.Request.PathValue("version")
		var v entry
		if err := tx.DB().NewQuery(`SELECT id,name,size,created FROM _nb_file_versions WHERE ` + byScope + ` AND id={:id}`).Bind(args).One(&v); errors.Is(err, sql.ErrNoRows) {
			return e.NotFoundError("", nil)
		} else if err != nil {
			return err
		}
		if !validKey(v.ID) {
			return errors.New("invalid version metadata")
		}
		raw, err := os.Open(filepath.Join(p.dir(), v.ID))
		if err != nil {
			return err
		}
		defer raw.Close()
		plain, err := sealedfs.From(tx.Store()).Reader(e.Request.Context(), raw)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(plain, maxFile+1))
		if err != nil || int64(len(body)) != v.Size || len(body) > maxFile {
			return errors.New("version bytes missing or inconsistent")
		}
		file, err := filesystem.NewFileFromBytes(body, v.Name)
		if err != nil {
			return err
		}
		reqInfo, err := e.RequestInfo()
		if err != nil {
			return err
		}
		updateInfo := *reqInfo
		updateInfo.Body = map[string]any{f.Name: file}
		updateInfo.Method = "PATCH"
		if ok, _ := tx.CanAccessRecord(r, &updateInfo, r.Collection().UpdateRule); !ok {
			return e.NotFoundError("", nil)
		}
		form := forms.NewRecordUpsert(tx, r)
		form.SetContext(e.Request.Context())
		if e.HasSuperuserAuth() {
			form.GrantSuperuserAccess()
		}
		form.Load(updateInfo.Body)
		requestEvent := &core.RecordRequestEvent{RequestEvent: e, Collection: r.Collection(), Record: r}
		oldApp := e.App
		e.App = tx
		defer func() { e.App = oldApp }()
		originalInfo := *reqInfo
		*reqInfo = updateInfo
		defer func() { *reqInfo = originalInfo }()
		if err := tx.OnRecordUpdateRequest().Trigger(requestEvent, func(ev *core.RecordRequestEvent) error {
			form.SetApp(ev.App)
			form.SetRecord(ev.Record)
			return form.Submit()
		}); err != nil {
			return e.BadRequestError("The version does not satisfy the current file field or history policy.", err)
		}
		current = requestEvent.Record.GetString(f.Name)
		return nil
	})
	if err != nil {
		return err
	}
	return e.JSON(200, map[string]string{"file": current})
}

func validKey(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func (p *plugin) discardRecord(e *core.RecordEvent) error {
	f := p.fieldFor(e.Record.Collection())
	if f == nil {
		return e.Next()
	}
	if err := e.Next(); err != nil {
		return err
	}
	if _, ok := e.App.NonconcurrentDB().(*dbx.Tx); !ok {
		return errors.New("file history cleanup requires a transaction")
	}
	args := dbx.Params{"col": e.Record.Collection().Id, "rec": e.Record.Id}
	var ids []string
	if err := e.App.DB().NewQuery(`SELECT id FROM _nb_file_versions WHERE collection_id={:col} AND record_id={:rec}`).Bind(args).Column(&ids); err != nil {
		return err
	}
	if _, err := e.App.DB().NewQuery(`DELETE FROM _nb_file_versions WHERE collection_id={:col} AND record_id={:rec}`).Bind(args).Execute(); err != nil {
		return err
	}
	e.App.TxInfo().OnComplete(func(txErr error) error {
		if txErr == nil {
			for _, id := range ids {
				if validKey(id) {
					_ = os.Remove(filepath.Join(p.dir(), id))
				}
			}
		}
		return nil
	})
	return nil
}

func (p *plugin) cleanup() {
	entries, err := os.ReadDir(p.dir())
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, e := range entries {
		id := e.Name()
		if !e.Type().IsRegular() || !validKey(id) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		var n int
		if err := p.app.DB().NewQuery(`SELECT 1 FROM _nb_file_versions WHERE id={:id}`).Bind(dbx.Params{"id": id}).Row(&n); errors.Is(err, sql.ErrNoRows) {
			_ = os.Remove(filepath.Join(p.dir(), id))
		}
	}
}
