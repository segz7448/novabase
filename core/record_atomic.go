package core

import (
	"strings"

	"github.com/pocketbase/dbx"
)

const atomicRecordWritesKey = "__nbAtomicRecordWrites__"

type atomicRecordPolicy struct {
	all    bool
	scopes []func(*Record) bool
}

// EnableAtomicRecordWrites lets enabled plugins save companion rows from
// record execute hooks in the same primary SQLite transaction. Configure it
// during startup, before accepting record writes.
func EnableAtomicRecordWrites(app App) {
	app.Store().Set(atomicRecordWritesKey, atomicRecordPolicy{all: true})
}

// AtomicRecordEligible excludes internal collections, which may hold secrets
// or the companion job rows themselves. Ordinary app and auth collections
// are eligible; callers must still enforce their collection policies.
func AtomicRecordEligible(r *Record) bool {
	return r != nil && !r.Collection().System && !r.Collection().IsView() && !strings.HasPrefix(r.Collection().Name, "_nb_")
}

// EnableScopedAtomicRecordWrites lets opt-in plugins declare their exact
// model scope without putting unrelated saves on the transaction path. Set
// predicates during startup; they must be side-effect-free and concurrency-safe.
func EnableScopedAtomicRecordWrites(app App, predicate func(*Record) bool) {
	if predicate == nil {
		return
	}
	policy, _ := app.Store().Get(atomicRecordWritesKey).(atomicRecordPolicy)
	if policy.all {
		return
	}
	policy.scopes = append(append([]func(*Record) bool(nil), policy.scopes...), predicate)
	app.Store().Set(atomicRecordWritesKey, policy)
}

func (app *BaseApp) needsRecordTransaction(m Model, auxiliary bool) bool {
	if auxiliary {
		return false
	}
	if _, ok := app.NonconcurrentDB().(*dbx.Tx); ok {
		return false
	}
	var r *Record
	switch m := m.(type) {
	case *Record:
		r = m
	case RecordProxy:
		r = m.ProxyRecord()
	}
	// an auto-numbered create must reserve its number and insert atomically
	if r != nil && r.IsNew() && len(collectionAutoNumbers(r.Collection())) > 0 {
		return true
	}
	policy, enabled := app.Store().Get(atomicRecordWritesKey).(atomicRecordPolicy)
	if !enabled || !AtomicRecordEligible(r) {
		return false
	}
	if policy.all {
		return true
	}
	for _, match := range policy.scopes {
		if match(r) {
			return true
		}
	}
	return false
}
