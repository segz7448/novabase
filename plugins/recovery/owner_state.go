package recovery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

const recoveryKeyDir = ".nb-recovery-keys"
const recoveryStateTable = "_nb_owner_recovery"
const keyFileBytes = 32

const stateDDL = `CREATE TABLE IF NOT EXISTS _nb_owner_recovery (
 id INTEGER PRIMARY KEY CHECK(id=1), kit_id TEXT NOT NULL DEFAULT '', code_hash BLOB, file_pub BLOB, agt_pub BLOB,
 tested TEXT NOT NULL DEFAULT '', settings_key_id TEXT NOT NULL DEFAULT '', last_snapshot TEXT NOT NULL DEFAULT '',
 quarantined INTEGER NOT NULL DEFAULT 0, retired INTEGER NOT NULL DEFAULT 0, settings_reset INTEGER NOT NULL DEFAULT 0,
 last_agt_approval TEXT NOT NULL DEFAULT '', binary_version TEXT NOT NULL DEFAULT '',
 audit_key_id TEXT NOT NULL DEFAULT '', audit_key_was_set INTEGER NOT NULL DEFAULT 0
)`

type recoveryState struct {
	kit, tested, keyID, snapshot, lastAGT, binaryVersion, auditKeyID string
	codeHash, filePub, agtPub                                        []byte
	quarantined, retired                                             int
	reset, auditKeyWasSet                                            bool
}

type inspection struct {
	state                                               recoveryState
	fault, storage                                      string
	settingsFault, auditFault, repairable, fresh        bool
	collections, records, admins, unreadable, auditRows int
	rawSettings                                         []byte
	settingsKey, auditKey                               string
	settingsWillReset                                   bool
	plan, auditDigest                                   string
	recoveryConfigured                                  bool
}

type ownerService struct {
	app          core.App
	version      string
	binaryStamp  string
	root         string
	rootError    error
	initialFresh bool
	normalGuard  *os.File
	guardMu      sync.Mutex
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *ownerService) path(name string) string { return filepath.Join(s.app.DataDir(), name) }

func tableExists(ctx context.Context, db queryer, name string) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name=? AND type='table')`, name).Scan(&ok)
	return ok, err
}

func readState(ctx context.Context, db queryer) (recoveryState, error) {
	var st recoveryState
	exists, err := tableExists(ctx, db, recoveryStateTable)
	if err != nil || !exists {
		return st, err
	}
	err = db.QueryRowContext(ctx, `SELECT kit_id,code_hash,file_pub,agt_pub,tested,settings_key_id,last_snapshot,quarantined,retired,settings_reset,last_agt_approval,binary_version,audit_key_id,audit_key_was_set FROM _nb_owner_recovery WHERE id=1`).Scan(&st.kit, &st.codeHash, &st.filePub, &st.agtPub, &st.tested, &st.keyID, &st.snapshot, &st.quarantined, &st.retired, &st.reset, &st.lastAGT, &st.binaryVersion, &st.auditKeyID, &st.auditKeyWasSet)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return st, err
}

func count(ctx context.Context, db queryer, table string) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM "`+strings.ReplaceAll(table, `"`, `""`)+`"`).Scan(&n)
	return n, err
}

func auditVersion(ctx context.Context, db queryer) (int, error) {
	has, err := tableExists(ctx, db, "_nb_crypt_rules")
	if err != nil || !has {
		return 1, err
	}
	var version int
	err = db.QueryRowContext(ctx, `SELECT storage_version FROM _nb_crypt_rules WHERE collection='_nb_audit' AND field='diff'`).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	if err != nil {
		var present bool
		if qerr := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('_nb_crypt_rules') WHERE name='storage_version')`).Scan(&present); qerr == nil && !present {
			return 1, nil
		}
	}
	return version, err
}

func (s *ownerService) inspect(ctx context.Context) (inspection, error) {
	return s.inspectDeployment(ctx, true)
}

// inspectDeployment always checks data.db in full. Without fullLogCheck the
// request log database only has to open, so that startup time does not grow
// with the logs; serve then checks it in the background.
func (s *ownerService) inspectDeployment(ctx context.Context, fullLogCheck bool) (inspection, error) {
	result := inspection{storage: "Not checked"}
	if info, err := os.Lstat(s.app.DataDir()); err == nil && !info.IsDir() {
		result.fault = "The deployment data path is not a directory."
		return result, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		result.fault = "The deployment data directory cannot be read."
		return result, nil
	}
	primary := s.path("data.db")
	if info, err := os.Lstat(primary); errors.Is(err, os.ErrNotExist) {
		if _, auxErr := os.Lstat(s.path("auxiliary.db")); !errors.Is(auxErr, os.ErrNotExist) {
			result.fault = "The primary database is missing but this folder still has a log database. Restore a verified backup."
			return result, nil
		}
		if hasSnapshot(s.root) {
			result.fault = "The primary database is missing. Restore a verified rescue snapshot into this folder before setup."
			return result, nil
		}
		if _, fsErr := os.Lstat(s.path(core.LocalStorageDirName)); !errors.Is(fsErr, os.ErrNotExist) {
			result.fault = "The primary database is missing while local storage still exists. Restore a verified backup."
			return result, nil
		}
		result.fresh = true
		result.storage = "Local storage has not been created yet"
		if key := core.SettingsKey(s.app); key != "" && len(key) != 32 {
			result.fault = "The configured settings key is not 32 bytes. Correct it before setup."
		}
		return result, nil
	} else if err != nil || !info.Mode().IsRegular() {
		result.fault = "The primary database path is not a readable regular file."
		return result, nil
	}
	db, err := sqlitereplica.OpenReadOnly(primary)
	if err != nil {
		result.fault = "The primary database cannot be opened as SQLite."
		return result, nil
	}
	defer db.Close()
	if err = quickCheck(ctx, db); err != nil {
		result.fault = "The primary database did not pass its SQLite integrity check. Restore a verified backup."
		return result, nil
	}
	if err = s.checkLogDB(ctx, fullLogCheck); err != nil {
		result.fault = "The auxiliary database did not pass its SQLite integrity check. Restore a verified backup."
		return result, nil
	}
	result, _ = s.inspectDB(ctx, db)
	return result, nil
}

func (s *ownerService) checkLogDB(ctx context.Context, full bool) error {
	db, err := sqlitereplica.OpenReadOnly(s.path("auxiliary.db"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	if full {
		return quickCheck(ctx, db)
	}
	var objects int
	return db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&objects)
}

// watchLogDB runs the deferred check. Damaged diagnostics are reported, on
// stderr first since the logger writes to that database, and do not stop serving.
func (s *ownerService) watchLogDB(ctx context.Context, app core.App, report io.Writer) {
	err := s.checkLogDB(ctx, true)
	if err == nil || ctx.Err() != nil {
		return
	}
	const message = "The request log database (auxiliary.db) did not pass its integrity check. NovaBase keeps serving. Restore it from a verified backup, or stop the server and move auxiliary.db aside to start a new log."
	fmt.Fprintln(report, "WARNING: "+message)
	app.Logger().Error(message)
}

func quickCheck(ctx context.Context, db *sql.DB) error {
	var value string
	if err := db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&value); err != nil || value != "ok" {
		return errors.New("integrity check failed")
	}
	return nil
}

func (s *ownerService) inspectDB(ctx context.Context, db queryer) (inspection, error) {
	r := inspection{storage: "Local storage has not been created yet"}
	fail := func(message string, err error) (inspection, error) { r.fault = message; return r, err }
	var err error
	if r.state, err = readState(ctx, db); err != nil {
		return fail("The recovery settings could not be read. Restore a verified backup.", err)
	}
	r.recoveryConfigured = r.state.kit != ""
	if info, err := os.Lstat(s.path(core.LocalStorageDirName)); err == nil && info.IsDir() {
		dir, err := os.Open(s.path(core.LocalStorageDirName))
		if err != nil {
			return fail("The local storage folder cannot be read.", err)
		}
		_ = dir.Close()
		r.storage = "Local storage folder is readable (remote storage was not contacted)"
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("The local storage path is not a readable folder.", errors.New("storage invalid"))
	}
	if ok, err := tableExists(ctx, db, "_collections"); err != nil || !ok {
		return fail("The NovaBase collection catalog is missing or invalid. Restore a verified backup.", errors.New("collection catalog unavailable"))
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM _collections WHERE system=0 AND type IN ('base','auth') ORDER BY name`)
	if err != nil {
		return fail("The NovaBase collection catalog could not be read.", err)
	}
	collections := []string{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fail("The NovaBase collection catalog could not be read.", err)
		}
		collections = append(collections, name)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return fail("The NovaBase collection catalog could not be read.", err)
	}
	r.collections = len(collections)
	for _, name := range collections {
		n, err := count(ctx, db, name)
		if err != nil {
			return fail("A collection table could not be read. Restore a verified backup.", err)
		}
		r.records += n
	}
	if r.admins, err = count(ctx, db, "_superusers"); err != nil {
		return fail("Superuser records could not be read. Restore a verified backup.", err)
	}
	if r.settingsKey, err = s.activeKey(r.state); err != nil {
		r.settingsFault = true
		r.fault = "The locally managed settings key is missing or unreadable."
	}
	err = db.QueryRowContext(ctx, `SELECT coalesce(CAST(value AS TEXT),'') FROM _params WHERE id='settings'`).Scan(&r.rawSettings)
	if err != nil {
		return fail("The settings row or its table is missing or unreadable. Restore a verified backup.", err)
	}
	if fault := core.InspectStoredSettings(r.rawSettings, r.settingsKey); fault != nil {
		r.settingsFault = true
		if r.fault == "" {
			r.fault = "Settings could not open: " + fault.Error() + "."
		}
	}
	r.settingsWillReset = r.settingsFault && !core.StoredSettingsReadable(r.rawSettings, r.settingsKey)
	if ok, err := tableExists(ctx, db, "_nb_audit"); err != nil {
		return fail("The audit table could not be inspected.", err)
	} else if ok {
		r.auditRows, r.unreadable, r.auditDigest, err = inspectAudit(ctx, db, nil)
		if err != nil {
			return fail("The audit table could not be read. Restore a verified backup.", err)
		}
		r.auditFault = r.unreadable > 0
		if r.auditFault {
			if r.fault != "" {
				r.fault += " "
			}
			r.fault += fmt.Sprintf("%d protected audit %s could not be read.", r.unreadable, plural(r.unreadable, "value", "values"))
		}
	}
	r.auditKey = os.Getenv("NB_AUDIT_KEY")
	if r.state.auditKeyID != "" {
		r.auditKey, _ = s.readManagedKey(r.state.auditKeyID)
	}
	if (r.state.auditKeyID != "" || r.state.auditKeyWasSet) && r.auditKey == "" {
		if r.fault != "" {
			r.fault += " "
		}
		r.fault += "The audit chain signing key is missing. A verified original key can preserve this chain; otherwise recovery can start a newly signed chain."
		r.auditFault = true
	}
	if ready, err := otherProtectionReady(ctx, db); err != nil || !ready {
		if r.fault != "" {
			r.fault += " "
		}
		r.fault += "Protected application or webhook fields could not be opened. Restore their original field key or a verified backup; this repair will not replace those values."
		return r, nil
	}
	r.repairable = r.settingsFault || r.auditFault
	r.plan = planID(r)
	return r, nil
}

func (s *ownerService) activeKey(st recoveryState) (string, error) {
	if st.keyID == "" {
		return core.SettingsKey(s.app), nil
	}
	return s.readManagedKey(st.keyID)
}

func (s *ownerService) readManagedKey(id string) (string, error) {
	if !validID(id) {
		return "", errors.New("invalid key reference")
	}
	path := s.path(filepath.Join(recoveryKeyDir, id))
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !dir.IsDir() || (runtime.GOOS != "windows" && dir.Mode().Perm()&0077 != 0) {
		return "", errors.New("private settings key directory unavailable")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != keyFileBytes || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return "", errors.New("private settings key unavailable")
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) != keyFileBytes {
		return "", errors.New("private settings key unavailable")
	}
	return string(data), nil
}

func (s *ownerService) guard(exclusive bool) (*os.File, error) {
	data, err := filepath.Abs(s.app.DataDir())
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(data); err == nil {
		data = resolved
	}
	f, err := openOwnerLock(data)
	if err != nil {
		return nil, err
	}
	if err = lockOwnerFile(f, exclusive); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func (s *ownerService) Release() {
	s.guardMu.Lock()
	defer s.guardMu.Unlock()
	if s.normalGuard != nil {
		_ = s.normalGuard.Close()
		s.normalGuard = nil
	}
}

func (s *ownerService) Prepare(ctx context.Context) (http.Handler, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	lock, err := s.guard(false)
	if err != nil {
		return newRecoveryPage(s, inspection{fault: "The deployment lock could not be acquired. Check its folder or wait for the recovery operation to finish."}), nil
	}
	keep := false
	defer func() {
		if !keep {
			_ = lock.Close()
		}
	}()
	r, err := s.inspectDeployment(ctx, false)
	if err != nil {
		return nil, err
	}
	if r.fault != "" {
		return newRecoveryPage(s, r), nil
	}
	if s.rootError != nil {
		return newRecoveryPage(s, inspection{fault: "The rescue snapshot path must be private and outside the deployment."}), nil
	}
	s.initialFresh = r.fresh
	// Distribution builds record their release version. Local and Docker
	// builds without a version label still need to identify binary changes.
	s.binaryStamp = s.version
	if s.version == "" || s.version == "(untracked)" {
		path, hashErr := os.Executable()
		if hashErr == nil {
			path, hashErr = filepath.EvalSymlinks(path)
		}
		var digest string
		if hashErr == nil {
			digest, hashErr = fileHash(ctx, path)
		}
		if hashErr != nil {
			r.fault = "NovaBase could not identify this unversioned binary. Use a versioned build or check that the executable is readable."
			return newRecoveryPage(s, r), nil
		}
		s.binaryStamp = "sha256:" + digest
	}
	if !r.fresh && r.state.binaryVersion != s.binaryStamp {
		if _, err = s.snapshot(ctx, "before-binary-upgrade", r); err != nil {
			r.fault = "NovaBase could not verify a rescue snapshot before startup with this version. Check the private rescue folder and free space."
			r.repairable = false
			return newRecoveryPage(s, r), nil
		}
	}
	if r.state.keyID != "" {
		core.SetManagedSettingsKey(s.app, r.settingsKey)
	}
	if r.state.auditKeyID != "" {
		audit.SetManagedRecoveryKey(s.app, r.auditKey)
	}
	keep = true
	s.guardMu.Lock()
	s.normalGuard = lock
	s.guardMu.Unlock()
	return nil, nil
}

func (s *ownerService) writeDB(ctx context.Context) (*sql.DB, error) {
	abs, err := filepath.Abs(s.path("data.db"))
	if err != nil {
		return nil, err
	}
	uri := (&url.URL{Scheme: "file", Path: sqlitereplica.URIPath(abs), RawQuery: "mode=rw&_pragma=busy_timeout(10000)&_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)&_txlock=immediate&_defensive=1"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func otherProtectionReady(ctx context.Context, db queryer) (bool, error) {
	enabled, err := tableExists(ctx, db, "_nb_crypt_rules")
	if !enabled || err != nil {
		return !enabled, err
	}
	var hasVersion bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('_nb_crypt_rules') WHERE name='storage_version')`).Scan(&hasVersion); err != nil {
		return false, err
	}
	version := "1"
	if hasVersion {
		version = "r.storage_version"
	}
	rules, err := db.QueryContext(ctx, `SELECT coalesce(c.name,''), r.field, `+version+` FROM _nb_crypt_rules r LEFT JOIN _collections c ON r.collection=c.id OR r.collection=c.name WHERE coalesce(c.name,'')!='_nb_audit'`)
	if err != nil {
		return false, err
	}
	type rule struct {
		name, field string
		version     int
	}
	all := []rule{}
	for rules.Next() {
		var r rule
		if err = rules.Scan(&r.name, &r.field, &r.version); err != nil {
			_ = rules.Close()
			return false, err
		}
		all = append(all, r)
	}
	if err = errors.Join(rules.Err(), rules.Close()); err != nil {
		return false, err
	}
	quote := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	for _, r := range all {
		if r.name == "" || (r.version != 1 && r.version != 2) {
			return false, nil
		}
		ft := quote(r.field)
		nonBlank := ft + ` IS NOT NULL AND ` + ft + ` != ''`
		if r.name == "_nb_hooks" && r.field == "headers" {
			nonBlank += ` AND ` + ft + ` NOT IN ('{}','null')`
		}
		var id, value string
		err = db.QueryRowContext(ctx, `SELECT id,CAST(`+ft+` AS TEXT) FROM `+quote(r.name)+` WHERE `+nonBlank+` LIMIT 1`).Scan(&id, &value)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !fieldcrypt.RecoveryValueReadable(r.name, r.field, id, value, r.version) {
			return false, nil
		}
	}
	return true, nil
}
