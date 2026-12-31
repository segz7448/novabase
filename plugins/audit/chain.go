package audit

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/types"
)

// Tamper evidence. Every new entry gets a sequence number and a hash that
// covers the entry's own fields plus the previous entry's hash, so editing,
// deleting or inserting a row in the middle of the log breaks the chain and
// GET /api/novabase/audit/verify (superusers) reports the first broken entry.
//
// With NB_AUDIT_KEY set the hash is HMAC-SHA256 under that key, which someone
// with only database access cannot recompute. Without it the hash is plain
// SHA-256: it catches accidental edits and naive tampering, but an attacker who
// can write the database can rebuild the whole chain. Removing the newest
// entries cannot be detected from inside the log: record the head hash
// returned by verify somewhere else to anchor it. Entries written before the
// chain existed (seq 0) are not covered.
var chainMu sync.Mutex

const managedAuditKey = "@novaManagedAuditChainKey"

// SetManagedRecoveryKey configures a new recovery chain's signing key before
// bootstrap. It is independent of the settings and field encryption keys.
func SetManagedRecoveryKey(app core.App, key string) { app.Store().Set(managedAuditKey, key) }

func signingKey(app core.App) string {
	if key, ok := app.Store().Get(managedAuditKey).(string); ok && key != "" {
		return key
	}
	return os.Getenv("NB_AUDIT_KEY")
}

func entryHash(key, prev string, seq int, event, collection, record, actor, actorCol, ip, diff, created string) string {
	msg := strings.Join([]string{prev, fmt.Sprint(seq), event, collection, record, actor, actorCol, ip, diff, created}, "\x1f")
	if key != "" {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(msg))
		return hex.EncodeToString(m.Sum(nil))
	}
	h := sha256.Sum256([]byte(msg))
	return hex.EncodeToString(h[:])
}

func saveChained(app core.App, rec *core.Record) error {
	chainMu.Lock()
	defer chainMu.Unlock()
	prev, seq := "", 0
	last, err := app.FindRecordsByFilter(CollectionName, "seq > 0", "-seq", 1, 0)
	if err != nil {
		return err
	}
	if len(last) == 1 {
		prev, seq = last[0].GetString("hash"), last[0].GetInt("seq")
	}
	seq++
	now := types.NowDateTime()
	rec.Set("ts", now.String())
	rec.Set("seq", seq)
	rec.Set("prev_hash", prev)
	rec.Set("hash", entryHash(signingKey(app), prev, seq, rec.GetString("event"), rec.GetString("collection"), rec.GetString("record"),
		rec.GetString("actor"), rec.GetString("actor_collection"), rec.GetString("ip"), rec.GetString("diff"), now.String()))
	return app.Save(rec)
}

// Verify walks the chain and returns the number of entries checked, the head
// hash and the first problem found (empty when intact).
func Verify(app core.App) (checked int, head string, problem string, err error) {
	chainMu.Lock()
	defer chainMu.Unlock()
	recs, err := app.FindRecordsByFilter(CollectionName, "seq > 0", "seq", 0, 0)
	if err != nil {
		return 0, "", "", err
	}
	prev, want := "", 1
	for _, r := range recs {
		seq := r.GetInt("seq")
		if seq != want {
			return checked, prev, fmt.Sprintf("entry %s: sequence jumps from %d to %d (entries missing or inserted)", r.Id, want-1, seq), nil
		}
		if r.GetString("prev_hash") != prev {
			return checked, prev, fmt.Sprintf("entry %s (seq %d): previous hash does not match", r.Id, seq), nil
		}
		h := entryHash(signingKey(app), prev, seq, r.GetString("event"), r.GetString("collection"), r.GetString("record"),
			r.GetString("actor"), r.GetString("actor_collection"), r.GetString("ip"), r.GetString("diff"), r.GetString("ts"))
		if h != r.GetString("hash") {
			return checked, prev, fmt.Sprintf("entry %s (seq %d): contents were changed after it was written", r.Id, seq), nil
		}
		prev = h
		want++
		checked++
	}
	return checked, prev, "", nil
}

func bindVerify(e *core.ServeEvent) {
	e.Router.GET("/api/novabase/audit/verify", func(re *core.RequestEvent) error {
		n, head, problem, err := Verify(re.App)
		if err != nil {
			return re.InternalServerError("", err)
		}
		return re.JSON(200, map[string]any{"ok": problem == "", "checked": n, "head": head, "problem": problem, "keyed": signingKey(re.App) != ""})
	}).Bind(apis.RequireSuperuserAuth())
}
