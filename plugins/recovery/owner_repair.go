package recovery

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/audit"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
	"github.com/segz7448/novabase/plugins/sqlitereplica"
)

const quarantineDDL = `CREATE TABLE IF NOT EXISTS _nb_owner_quarantine (
 snapshot_id TEXT NOT NULL, original_id TEXT NOT NULL, seq INTEGER NOT NULL,
 original_hash TEXT NOT NULL, original_prev_hash TEXT NOT NULL, value_sha256 TEXT NOT NULL,
 unreadable INTEGER NOT NULL CHECK(unreadable IN (0,1)), original_ciphertext BLOB, PRIMARY KEY(snapshot_id,original_id)
)`

type oldAuditEntry struct {
	ID, Hash, Previous, Digest string
	Sequence                   int64
	Unreadable                 bool
	Ciphertext                 []byte `json:"-"`
}

func sumText(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func inspectAudit(ctx context.Context, db queryer, use func(oldAuditEntry) error) (total, unreadable int, digest string, err error) {
	version, err := auditVersion(ctx, db)
	if err != nil {
		return 0, 0, "", err
	}
	rows, err := db.QueryContext(ctx, `SELECT id,CAST(coalesce(seq,0) AS INTEGER),coalesce(hash,''),coalesce(prev_hash,''),coalesce(CAST(diff AS TEXT),'') FROM _nb_audit ORDER BY id`)
	if err != nil {
		return 0, 0, "", err
	}
	defer rows.Close()
	combined := sha256.New()
	enc := json.NewEncoder(combined)
	for rows.Next() {
		var row oldAuditEntry
		var data string
		if err = rows.Scan(&row.ID, &row.Sequence, &row.Hash, &row.Previous, &data); err != nil {
			return 0, 0, "", err
		}
		total++
		row.Unreadable = !fieldcrypt.AuditValueReadable(row.ID, data, version)
		if row.Unreadable {
			unreadable++
			if use != nil {
				row.Ciphertext = quarantinableCiphertext(data)
			}
		}
		row.Digest = sumText([]byte(data))
		if err = enc.Encode(row); err != nil {
			return 0, 0, "", err
		}
		if use != nil {
			if err = use(row); err != nil {
				return 0, 0, "", err
			}
		}
	}
	if err = rows.Err(); err != nil {
		return 0, 0, "", err
	}
	return total, unreadable, hex.EncodeToString(combined.Sum(nil)), nil
}

// Keep recognizable ciphertext in quarantine. Any malformed or plaintext
// value stays only in the private, unchanged original snapshot.
func quarantinableCiphertext(value string) []byte {
	text := value
	if unquoted, err := strconv.Unquote(value); err == nil {
		text = unquoted
	}
	for _, prefix := range []string{"enc:v2:", "enc:v1:"} {
		if v, ok := strings.CutPrefix(text, prefix); ok {
			if data, err := base64.StdEncoding.DecodeString(v); err == nil && len(data) >= 28 {
				return []byte(value)
			}
		}
	}
	return nil
}

func planID(r inspection) string {
	return sumText(fmt.Appendf(nil, "NovaBase repair plan 1\n%s\n%s\n%t\n%s\n%t\n%s\n%s", r.state.kit, r.state.keyID, r.settingsFault, sumText(r.rawSettings), r.auditFault, r.auditDigest, r.state.auditKeyID))
}

type repairResult struct {
	Snapshot             string
	SettingsReset        bool
	SettingsResealed     bool
	Quarantined, Retired int
}

func (s *ownerService) repair(ctx context.Context, p ownerProof, expected string) (repairResult, error) {
	var out repairResult
	if expected == "" {
		return out, errors.New("Review the plan before confirming a repair.")
	}
	guard, err := s.guard(true)
	if err != nil {
		return out, errors.New("Stop all other NovaBase processes for this deployment before repairing.")
	}
	defer guard.Close()
	initial, err := s.inspect(ctx)
	if err != nil || !initial.repairable || initial.plan != expected {
		return out, errors.New("The repair plan changed or the fault requires a verified restore. Review recovery status again.")
	}
	db, err := s.writeDB(ctx)
	if err != nil {
		return out, errors.New("Could not open the database for the repair.")
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return out, errors.New("The database is busy. Stop any other NovaBase process for this deployment before repairing.")
	}
	defer tx.Rollback()
	r, err := s.inspectDB(ctx, tx)
	if err != nil || !r.repairable || r.plan != expected {
		return out, errors.New("The repair plan changed. Review recovery status again.")
	}
	token, err := p.verify(r.state, r.plan, time.Now())
	if err != nil {
		return out, err
	}
	if token != "" {
		if exists, err := tableExists(ctx, tx, "_nb_owner_agt_used"); err != nil {
			return out, errProof
		} else if exists {
			var spent bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM _nb_owner_agt_used WHERE kit_id=? AND token_id=?)`, r.state.kit, token).Scan(&spent); err != nil || spent {
				return out, errProof
			}
		}
	}

	out.Snapshot, err = s.snapshot(ctx, "owner-repair", r)
	if err != nil {
		return out, errors.New("Could not create and verify the rescue snapshot. No repair was made.")
	}
	snapshotID := filepath.Base(out.Snapshot)
	if token != "" {
		if _, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS _nb_owner_agt_used(kit_id TEXT NOT NULL, token_id TEXT NOT NULL, PRIMARY KEY(kit_id,token_id))`); err != nil {
			return out, errProof
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO _nb_owner_agt_used(kit_id,token_id) VALUES(?,?)`, r.state.kit, token); err != nil {
			return out, errProof
		}
	}
	keyID, auditKeyID := r.state.keyID, r.state.auditKeyID
	// The settings key is independent of field, push, function and audit
	// signing keys. This never rewrites or overrides those deployment secrets.
	if r.settingsFault {
		var newKey string
		keyID, newKey, err = s.writeManagedKey()
		if err != nil {
			return out, errors.New("Could not save the new private settings key. No repair was made.")
		}
		sealed, reset, err := core.SealRecoverySettings(r.rawSettings, r.settingsKey, newKey)
		if err != nil {
			return out, errors.New("Settings could not be resealed. No repair was made.")
		}

		if err = verifyConditionalExec(tx.ExecContext(ctx, `UPDATE _params SET value=?,updated=strftime('%Y-%m-%d %H:%M:%fZ') WHERE id='settings' AND coalesce(CAST(value AS TEXT),'')=?`, sealed, string(r.rawSettings))); err != nil {
			return out, errors.New("Settings could not be saved. No repair was made.")
		}
		out.SettingsResealed, out.SettingsReset = true, reset
	}
	if r.auditFault {
		auditKey := r.auditKey
		if auditKey == "" {
			auditKeyID, auditKey, err = s.writeManagedKey()
			if err != nil {
				return out, errors.New("Could not save the new private audit signing key. No repair was made.")
			}
		}
		if _, err = tx.ExecContext(ctx, quarantineDDL); err != nil {
			return out, errors.New("Could not create the audit quarantine. No repair was made.")
		}
		total, unreadable, digest, scanErr := inspectAudit(ctx, tx, func(row oldAuditEntry) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO _nb_owner_quarantine (snapshot_id,original_id,seq,original_hash,original_prev_hash,value_sha256,unreadable,original_ciphertext) VALUES(?,?,?,?,?,?,?,?)`, snapshotID, row.ID, row.Sequence, row.Hash, row.Previous, row.Digest, row.Unreadable, row.Ciphertext)
			return err
		})
		if scanErr != nil || digest != r.auditDigest {
			return out, errors.New("Could not preserve the original audit references. No repair was made.")
		}
		if res, err := tx.ExecContext(ctx, `DELETE FROM _nb_audit`); err != nil {
			return out, errors.New("Could not retire the old audit chain. No repair was made.")
		} else if n, err := res.RowsAffected(); err != nil || n != int64(total) {
			return out, errors.New("Audit history changed. No repair was made.")
		}
		ts, diff, hash := audit.RecoveryMarker(auditKey, snapshotID, digest)
		if _, err = tx.ExecContext(ctx, `INSERT INTO _nb_audit (id,event,collection,record,actor,actor_collection,ip,diff,seq,prev_hash,hash,ts,created) VALUES(?,'create','_nb_owner_quarantine',?,'','','',?,1,'',?,?,?)`, randomID()[:15], snapshotID+":"+digest, diff, hash, ts, ts); err != nil {
			return out, errors.New("Could not start a new audit chain. No repair was made.")
		}
		out.Quarantined, out.Retired = unreadable, total
	}
	if token == "" {
		token = r.state.lastAGT
	}
	if err = verifyConditionalExec(tx.ExecContext(ctx, `UPDATE _nb_owner_recovery SET settings_key_id=?,last_snapshot=?,quarantined=?,retired=?,settings_reset=?,last_agt_approval=?,tested=?,audit_key_id=?,audit_key_was_set=? WHERE id=1 AND kit_id=?`, keyID, snapshotID, out.Quarantined, out.Retired, out.SettingsReset, token, time.Now().UTC().Format(time.RFC3339), auditKeyID, r.auditKey != "" || r.auditFault, r.state.kit)); err != nil {
		return out, errors.New("Could not save the recovery report. No repair was made.")
	}
	if err = tx.Commit(); err != nil {
		return out, errors.New("The repair commit could not be confirmed. Keep the snapshot and run the health command before retrying.")
	}
	return out, nil
}

func (s *ownerService) writeManagedKey() (string, string, error) {
	id := randomID()
	var key [keyFileBytes]byte
	rand.Read(key[:])
	defer clear(key[:])
	dir := s.path(recoveryKeyDir)
	if err := privateDir(dir); err != nil {
		return "", "", err
	}
	if err := writePrivate(filepath.Join(dir, id), key[:]); err != nil {
		return "", "", err
	}
	if err := syncDirectory(dir); err != nil {
		return "", "", err
	}
	if err := syncDirectory(s.app.DataDir()); err != nil {
		return "", "", err
	}
	return id, string(key[:]), nil
}

func (s *ownerService) restoreSnapshot(ctx context.Context, id string, p ownerProof) error {
	if !validID(id) {
		return errors.New("select a rescue snapshot ID from recovery status")
	}
	guard, err := s.guard(true)
	if err != nil {
		return errors.New("Stop all other NovaBase processes for this deployment before restoring.")
	}
	defer guard.Close()
	dir := filepath.Join(s.root, id)
	m, err := verifySnapshot(ctx, dir)
	if err != nil {
		return err
	}
	db, err := sqlitereplica.OpenReadOnly(filepath.Join(dir, "data.db"))
	if err != nil {
		return err
	}
	st, err := readState(ctx, db)
	_ = db.Close()
	if err != nil {
		return err
	}
	if _, err = p.verify(st, "", time.Now()); err != nil {
		return err
	}
	// Only an empty or missing deployment can be restored by this command.
	dest, err := filepath.Abs(s.app.DataDir())
	if err != nil {
		return err
	}
	// Restore in place: a mounted volume cannot be removed or renamed, and its
	// parent may not be writable.
	if err = os.MkdirAll(dest, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != rescueDirName || !entry.IsDir() {
			return errors.New("restore-snapshot requires an empty deployment folder")
		}
	}
	work, err := os.MkdirTemp(dest, ".novabase-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	for name, want := range m.Files {
		from, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		to, err := os.OpenFile(filepath.Join(work, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			_ = from.Close()
			return err
		}
		_, err = io.Copy(to, contextReader{ctx: ctx, r: from})
		err = errors.Join(err, to.Sync(), to.Close(), from.Close())
		if err != nil {
			return err
		}
		if got, err := fileHash(ctx, filepath.Join(work, name)); err != nil || got != want {
			return errors.New("restored copy checksum check failed")
		}
	}
	if err = syncDirectory(work); err != nil {
		return err
	}
	// data.db goes last, so an interrupted restore never looks complete.
	for _, name := range []string{"auxiliary.db", "data.db"} {
		if _, ok := m.Files[name]; !ok {
			continue
		}
		target := filepath.Join(dest, name)
		if _, err = os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return errors.New("a database already exists; nothing was replaced")
		}
		if err = os.Rename(filepath.Join(work, name), target); err != nil {
			return err
		}
	}
	return syncDirectory(dest)
}

// Check the stored trust binding, not the local executable's standard input,
// when proof is presented via a signed deployment-controller approval.
func getStateFromDB(ctx context.Context, file string) (recoveryState, error) {
	db, err := sqlitereplica.OpenReadOnly(file)
	if err != nil {
		return recoveryState{}, err
	}
	defer db.Close()
	return readState(ctx, db)
}

var _ queryer = (*sql.Tx)(nil)
