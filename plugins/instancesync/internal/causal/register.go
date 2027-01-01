// Package causal implements field-level merge for a fixed set of writable
// replicas. The caller assigns each durable replica identity a distinct slot
// and must not reuse a slot for a fork or a restored older copy.
package causal

import (
	"bytes"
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

// MaxReplicas bounds the causal metadata carried by each field.
const MaxReplicas = 8

// Field keeps the largest observed counter per replica and one active edit
// per slot. Concurrent edits survive until a later assignment observes them.
type Field struct {
	Seen [MaxReplicas]uint64
	Live [MaxReplicas]*Edit
}

type fieldJSON struct {
	Seen []uint64 `json:"seen"`
	Live []*Edit  `json:"live"`
}

// MarshalJSON preserves the two-entry representation used by existing pairs.
func (f Field) MarshalJSON() ([]byte, error) {
	n := 2
	for i := MaxReplicas - 1; i >= 2; i-- {
		if f.Seen[i] != 0 || f.Live[i] != nil {
			n = i + 1
			break
		}
	}
	return json.Marshal(fieldJSON{f.Seen[:n], f.Live[:n]})
}

func (f *Field) UnmarshalJSON(raw []byte) error {
	var w fieldJSON
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&w); err != nil {
		return err
	}
	if len(w.Seen) < 2 || len(w.Seen) > MaxReplicas || len(w.Seen) != len(w.Live) {
		return errors.New("invalid causal slot count")
	}
	var next Field
	copy(next.Seen[:], w.Seen)
	copy(next.Live[:], w.Live)
	if err := next.Validate(); err != nil {
		return err
	}
	*f = next
	return nil
}

// Within reports whether all observed edits belong to the enrolled slots.
func (f Field) Within(slots int) bool {
	if slots < 2 || slots > MaxReplicas {
		return false
	}
	for i := slots; i < MaxReplicas; i++ {
		if f.Seen[i] != 0 || f.Live[i] != nil {
			return false
		}
	}
	return true
}

func (f Field) Validate() error {
	if f.Live == ([MaxReplicas]*Edit{}) && f.Seen != ([MaxReplicas]uint64{}) {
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
	if replica >= MaxReplicas || f.Seen[replica] == math.MaxUint64 || value != nil && !json.Valid(value) {
		return Field{}, errors.New("invalid replica, counter or value")
	}
	f.Live = [MaxReplicas]*Edit{}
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
