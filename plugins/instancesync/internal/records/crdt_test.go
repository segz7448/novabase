package records

import (
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

// Random offline edits and random, repeated, partial exchanges between eight
// copies must end in one state, with no increment lost or counted twice.
func TestCountersAndSetsConvergeUnderRandomExchange(t *testing.T) {
	const copies = 8
	kinds := map[string]string{"hits": KindCounter, "tags": KindSet}
	choices := []string{"a", "b", "c", "d"}
	for seed := range uint64(6) {
		rng := rand.New(rand.NewPCG(seed, 7))
		var apps [copies]*tests.TestApp
		for i := range apps {
			app, err := tests.NewTestApp()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(app.Cleanup)
			if err := Install(app); err != nil {
				t.Fatal(err)
			}
			apps[i] = app
		}
		stored := func(hits int64, tags []string) map[string]json.RawMessage {
			list, _ := json.Marshal(tags)
			quoted, _ := json.Marshal(string(list))
			return map[string]json.RawMessage{"hits": json.RawMessage(strconv.FormatInt(hits, 10)), "tags": quoted}
		}
		capture := func(i int, op string, values map[string]json.RawMessage) {
			t.Helper()
			if err := apps[i].RunInTransaction(func(tx core.App) error {
				_, err := Capture(tx, uint8(i), Local{Collection: "c", ID: "r", Schema: "v1", Operation: op, Values: values, Kinds: kinds})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		load := func(i int) Record {
			t.Helper()
			r, err := Load(apps[i], "c", "r")
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		send := func(from, to int) {
			t.Helper()
			raw, err := json.Marshal(load(from))
			if err != nil {
				t.Fatal(err)
			}
			var in Record
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Fatal(err)
			}
			if !in.Within(copies) {
				t.Fatal("record outside its slots")
			}
			if err := apps[to].RunInTransaction(func(tx core.App) error { _, err := Merge(tx, in); return err }); err != nil {
				t.Fatal(err)
			}
		}
		capture(0, "insert", stored(100, []string{"a"}))
		for i := 1; i < copies; i++ {
			send(0, i)
		}
		want := int64(100)
		for range 150 {
			i := rng.IntN(copies)
			if rng.IntN(3) == 0 {
				send(rng.IntN(copies), i)
				continue
			}
			values, _ := load(i).Projection()
			var hits int64
			if err := json.Unmarshal(values["hits"], &hits); err != nil {
				t.Fatal(err)
			}
			tags, err := decodeSet(values["tags"])
			if err != nil {
				t.Fatal(err)
			}
			delta := int64(rng.IntN(11) - 5)
			want += delta
			choice := choices[rng.IntN(len(choices))]
			if at := slices.Index(tags, choice); at >= 0 {
				tags = slices.Delete(tags, at, at+1)
			} else {
				tags = append(tags, choice)
			}
			capture(i, "update", stored(hits+delta, tags))
		}
		for range 2 {
			for from := range copies {
				for to := range copies {
					send(from, to)
				}
			}
		}
		first, conflict := load(0).Projection()
		if conflict || load(0).Conflicted() {
			t.Fatalf("seed %d: conflict-free fields reported a conflict", seed)
		}
		if got := string(first["hits"]); got != strconv.FormatInt(want, 10) {
			t.Fatalf("seed %d: counter %s, want %d", seed, got, want)
		}
		for i := 1; i < copies; i++ {
			if got, _ := load(i).Projection(); !reflect.DeepEqual(got, first) {
				t.Fatalf("seed %d: copy %d diverged: %s", seed, i, got)
			}
		}
	}
}

func TestSetAddWinsOverConcurrentRemove(t *testing.T) {
	base, err := Set(nil).change(0, []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	clone := func(s Set) Set {
		out := Set{}
		for k, v := range s {
			out[k] = v
		}
		return out
	}
	removed, err := clone(base).change(1, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The other copy removes and adds again, a newer add than the remove saw.
	again, err := clone(base).change(2, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err = again.change(2, []string{"x"})
	if err != nil {
		t.Fatal(err)
	}
	r := Record{Sets: map[string]Set{"tags": removed}}
	if err := r.mergeKinds(Record{Sets: map[string]Set{"tags": again}}); err != nil {
		t.Fatal(err)
	}
	if got := r.Sets["tags"].Elements(); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("add lost to a concurrent remove: %v", got)
	}
}
