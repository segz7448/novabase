package core

import (
	"strings"

	"github.com/pocketbase/dbx"
)

const atomicRecordWritesKey = "__nbAtomicRecordWrites__"

// EnableAtomicRecordWrites lets enabled plugins save companion rows from
// record execute hooks in the same primary SQLite transaction. Configure it
// during startup, before accepting record writes.
func EnableAtomicRecordWrites(app App) {
	app.Store().Set(atomicRecordWritesKey, true)
}

// AtomicRecordEligible excludes internal collections, which may hold secrets
// or the companion job rows themselves. Ordinary app and auth collections
// are eligible; callers must still enforce their collection policies.
func AtomicRecordEligible(r *Record) bool {
	return r != nil && !r.Collection().System && !r.Collection().IsView() && !strings.HasPrefix(r.Collection().Name, "_nb_")
}

func (app *BaseApp) needsRecordTransaction(m Model, auxiliary bool) bool {
	if auxiliary || !app.Store().Has(atomicRecordWritesKey) {
		return false
	}
	if _, ok := app.NonconcurrentDB().(*dbx.Tx); ok {
		return false
	}
	switch r := m.(type) {
	case *Record:
		return AtomicRecordEligible(r)
	case RecordProxy:
		return AtomicRecordEligible(r.ProxyRecord())
	default:
		return false
	}
}
