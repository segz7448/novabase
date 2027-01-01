package records

import (
	"encoding/json"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tests"
)

func TestTwoSQLiteDatabasesMergeEditsAndKeepDeleteConflict(t *testing.T) {
	nodes := make([]core.App, 2)
	for i := range nodes {
		a, err := tests.NewTestApp()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Cleanup)
		nodes[i] = a
		if err := Install(a); err != nil {
			t.Fatal(err)
		}
	}
	mutate := func(node uint8, op string, values map[string]json.RawMessage) Record {
		t.Helper()
		a := nodes[node]
		var out Record
		if err := a.RunInTransaction(func(tx core.App) error {
			var err error
			out, err = Capture(tx, node, Local{"notes", "example", "v1", op, values, nil})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	apply := func(node uint8, in Record) Record {
		t.Helper()
		var out Record
		if err := nodes[node].RunInTransaction(func(tx core.App) error { var err error; out, err = Merge(tx, in); return err }); err != nil {
			t.Fatal(err)
		}
		return out
	}
	ins := mutate(0, "insert", map[string]json.RawMessage{"title": json.RawMessage(`"init"`), "body": json.RawMessage(`"init"`)})
	apply(1, ins)
	left := mutate(0, "update", map[string]json.RawMessage{"title": json.RawMessage(`"new title"`)})
	right := mutate(1, "update", map[string]json.RawMessage{"body": json.RawMessage(`"new body"`)})
	for _, r := range []Record{apply(0, right), apply(1, left)} {
		vals, conflict := r.Projection()
		if conflict || string(vals["title"]) != `"new title"` || string(vals["body"]) != `"new body"` {
			t.Fatal(vals, conflict)
		}
	}
	left = mutate(0, "update", map[string]json.RawMessage{"title": json.RawMessage(`"phone"`)})
	right = mutate(1, "update", map[string]json.RawMessage{"title": json.RawMessage(`"server"`)})
	for _, r := range []Record{apply(0, right), apply(1, left)} {
		vals, conflict := r.Projection()
		if !conflict || string(vals["title"]) != `"phone"` || string(r.Fields["title"].Live[1].Value) != `"server"` {
			t.Fatal(vals, conflict)
		}
	}
	left = mutate(0, "delete", nil)
	right = mutate(1, "update", map[string]json.RawMessage{"body": json.RawMessage(`"retained on review"`)})
	for _, r := range []Record{apply(0, right), apply(1, left)} {
		vals, conflict := r.Projection()
		if !conflict || len(vals) != 0 || r.Exists() {
			t.Fatal(vals, conflict)
		}
	}
}
