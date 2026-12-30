package offlinesync

import (
	"bytes"
	"encoding/json"
)

func validBase(base, edits map[string]any) bool {
	if base == nil {
		return true
	} // older clients keep strict revision semantics
	if len(base) != len(edits) {
		return false
	}
	for name := range edits {
		if _, ok := base[name]; !ok {
			return false
		}
	}
	return true
}

// compareBase performs a per-field compare and swap for a stale revision.
// The caller has already authorized and projected the current row and will
// validate the full update again. A client's base is its expected value, never
// authority to read a field or bypass policy. Do not merge deletes.
func compareBase(base, edits, current map[string]any) (merge, alreadyApplied bool) {
	if base == nil || len(edits) == 0 || !validBase(base, edits) {
		return false, false
	}
	alreadyApplied = true
	for name, proposed := range edits {
		latest, shown := current[name]
		if !shown {
			return false, false
		}
		if sameJSON(latest, proposed) {
			continue
		}
		if !sameJSON(latest, base[name]) {
			return false, false
		}
		alreadyApplied = false
	}
	return true, alreadyApplied
}

func sameJSON(a, b any) bool {
	left, leftErr := json.Marshal(a)
	right, rightErr := json.Marshal(b)
	return leftErr == nil && rightErr == nil && bytes.Equal(left, right)
}
