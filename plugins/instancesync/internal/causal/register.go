// Package causal implements field-level merge for a fixed pair of writable
// replicas. The caller assigns each durable replica identity a distinct slot
// and must not reuse a slot for a fork or a restored older copy.
package causal

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
)

// Edit is the current value written by a replica to a field. Missing Value is
// a tombstone, distinct from the JSON literal null. Values must be canonical.
type Edit struct {
	Replica uint8           `json:"replica"`
	Counter uint64          `json:"counter"`
	Value   json.RawMessage `json:"value,omitempty"`
}

// Field keeps the largest observed counter per replica and up to two active
// edits. Two active edits indicate concurrent assignments, retained until an
// explicit assignment supersedes both. It does not use wall clocks.
type Field struct {
	Seen [2]uint64 `json:"seen"`
	Live [2]*Edit  `json:"live"`
}

func (f Field) Validate() error {
	if f.Live == ([2]*Edit{}) && f.Seen != ([2]uint64{}) {
		return errors.New("observed field has no active assignment")
	}
	for i, e := range f.Live {
		if e != nil && (e.Replica != uint8(i) || e.Counter == 0 || e.Counter != f.Seen[i] || e.Value != nil && !json.Valid(e.Value)) {
			return errors.New("invalid active assignment")
		}
	}
	return nil
}

func (f Field) Assign(replica uint8, value json.RawMessage) (Field, error) {
	if err := f.Validate(); err != nil {
		return Field{}, err
	}
	if replica >= 2 || f.Seen[replica] == math.MaxUint64 || value != nil && !json.Valid(value) {
		return Field{}, errors.New("invalid replica, counter or value")
	}
	f.Live = [2]*Edit{}
	f.Seen[replica]++
	f.Live[replica] = &Edit{replica, f.Seen[replica], slices.Clone(value)}
	return f, nil
}

// Join combines concurrent edits. A received edit covered by the local
// history and no longer active cannot be resurrected by a retry or replay.
func Join(a, b Field) (Field, error) {
	if err := a.Validate(); err != nil {
		return Field{}, err
	}
	if err := b.Validate(); err != nil {
		return Field{}, err
	}
	var out Field
	for i := range out.Seen {
		out.Seen[i] = max(a.Seen[i], b.Seen[i])
		l, r := a.Live[i], b.Live[i]
		var choice *Edit
		switch {
		case l != nil && r != nil && l.Counter == r.Counter:
			if !slices.Equal(l.Value, r.Value) {
				return Field{}, errors.New("replica fork: one edit has two values")
			}
			choice = l
		case l != nil && l.Counter > b.Seen[i]:
			choice = l
		case r != nil && r.Counter > a.Seen[i]:
			choice = r
		}
		if choice != nil {
			e := *choice
			e.Value = slices.Clone(e.Value)
			out.Live[i] = &e
		}
	}
	if err := out.Validate(); err != nil {
		return Field{}, err
	}
	return out, nil
}
