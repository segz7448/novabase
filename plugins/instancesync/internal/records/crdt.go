package records

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/segz7448/novabase/plugins/instancesync/internal/causal"
)

// Conflict-free field kinds. A field without a kind keeps both values of a
// concurrent edit for review.
const (
	KindCounter = "counter" // whole number; concurrent changes add up
	KindSet     = "set"     // several choices; concurrent adds and removes combine
)

const (
	// maxTotal keeps the sum of every slot's totals exact in a float64.
	maxTotal    = 1 << 49
	maxElements = 500
)

// Counter keeps each slot's lifetime increases and decreases. Totals only
// grow, so merging takes the larger one and replays change nothing.
type Counter struct {
	Up   [causal.MaxReplicas]uint64 `json:"up"`
	Down [causal.MaxReplicas]uint64 `json:"down"`
}

func (c Counter) Value() int64 {
	var out int64
	for i := range c.Up {
		out += int64(c.Up[i]) - int64(c.Down[i])
	}
	return out
}

func (c Counter) validate() error {
	for i := range c.Up {
		if c.Up[i] > maxTotal || c.Down[i] > maxTotal {
			return errors.New("counter total out of range")
		}
	}
	return nil
}

// set moves the counter to next by recording the difference as this slot's own
// change. The caller read next from a row that showed the current value.
func (c Counter) set(replica uint8, next int64) (Counter, error) {
	if next > maxTotal || next < -maxTotal {
		return c, errors.New("counter value out of range")
	}
	if delta := next - c.Value(); delta > 0 {
		c.Up[replica] += uint64(delta)
	} else {
		c.Down[replica] += uint64(-delta)
	}
	return c, c.validate()
}

// Set keeps one presence register per choice. A choice is present while any
// live assignment adds it, so an add wins over a concurrent remove.
type Set map[string]causal.Field

func present(f causal.Field) bool {
	for _, e := range f.Live {
		if e != nil && string(e.Value) == "true" {
			return true
		}
	}
	return false
}

// Elements lists the present choices in a stable order.
func (s Set) Elements() []string {
	out := []string{}
	for element, f := range s {
		if present(f) {
			out = append(out, element)
		}
	}
	slices.Sort(out)
	return out
}

func (s Set) validate() error {
	if len(s) > maxElements {
		return errors.New("too many set choices")
	}
	for element, f := range s {
		if element == "" || len(element) > 1000 {
			return errors.New("invalid set choice")
		}
		if err := f.Validate(); err != nil {
			return err
		}
		for _, e := range f.Live {
			if e != nil && string(e.Value) != "true" && string(e.Value) != "false" {
				return errors.New("invalid set membership")
			}
		}
	}
	return nil
}

// change records only the choices this edit added or removed.
func (s Set) change(replica uint8, next []string) (Set, error) {
	if s == nil {
		s = Set{}
	}
	want := map[string]bool{}
	for _, element := range next {
		want[element] = true
	}
	assign := func(element, value string) error {
		f, err := s[element].Assign(replica, json.RawMessage(value))
		if err == nil {
			s[element] = f
		}
		return err
	}
	for _, element := range s.Elements() {
		if !want[element] {
			if err := assign(element, "false"); err != nil {
				return nil, err
			}
		}
	}
	for element := range want {
		if !present(s[element]) {
			if err := assign(element, "true"); err != nil {
				return nil, err
			}
		}
	}
	return s, s.validate()
}

// Stored values are the on-disk forms: a number, and a JSON string holding a
// JSON array.
func decodeCounter(raw json.RawMessage) (int64, error) {
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil || n != float64(int64(n)) {
		return 0, errors.New("counter fields hold whole numbers")
	}
	return int64(n), nil
}

func decodeSet(raw json.RawMessage) ([]string, error) {
	var stored string
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, errors.New("invalid set storage value")
	}
	var out []string
	if stored != "" {
		if err := json.Unmarshal([]byte(stored), &out); err != nil {
			return nil, errors.New("invalid set storage value")
		}
	}
	return out, nil
}

func (r *Record) capture(replica uint8, field, kind string, raw json.RawMessage) error {
	if replica >= causal.MaxReplicas {
		return errors.New("invalid replica")
	}
	switch kind {
	case KindCounter:
		n, err := decodeCounter(raw)
		if err != nil {
			return err
		}
		next, err := r.Counters[field].set(replica, n)
		if err != nil {
			return err
		}
		if r.Counters == nil {
			r.Counters = map[string]Counter{}
		}
		r.Counters[field] = next
	case KindSet:
		elements, err := decodeSet(raw)
		if err != nil {
			return err
		}
		next, err := r.Sets[field].change(replica, elements)
		if err != nil {
			return err
		}
		if r.Sets == nil {
			r.Sets = map[string]Set{}
		}
		r.Sets[field] = next
	default:
		return errors.New("unknown conflict-free field kind")
	}
	return nil
}

// mergeKinds folds a peer's conflict-free state into r.
func (r *Record) mergeKinds(in Record) error {
	for field, c := range in.Counters {
		mine := r.Counters[field]
		for i := range mine.Up {
			mine.Up[i] = max(mine.Up[i], c.Up[i])
			mine.Down[i] = max(mine.Down[i], c.Down[i])
		}
		if r.Counters == nil {
			r.Counters = map[string]Counter{}
		}
		r.Counters[field] = mine
	}
	for field, s := range in.Sets {
		mine := r.Sets[field]
		if mine == nil {
			mine = Set{}
		}
		for element, f := range s {
			joined, err := causal.Join(mine[element], f)
			if err != nil {
				return err
			}
			mine[element] = joined
		}
		if r.Sets == nil {
			r.Sets = map[string]Set{}
		}
		r.Sets[field] = mine
	}
	return nil
}

func (r Record) projectKinds(out map[string]json.RawMessage) {
	for field, c := range r.Counters {
		out[field], _ = json.Marshal(c.Value())
	}
	for field, s := range r.Sets {
		list, _ := json.Marshal(s.Elements())
		out[field], _ = json.Marshal(string(list))
	}
}
