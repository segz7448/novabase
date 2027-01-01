package pair

import (
	"encoding/json"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/tests"
)

// A window becomes an immutable feed entry once the voters commit it, so every
// defect that can be detected has to be refused before that.
func TestIngressRefusesWindowsThatWouldStallTheFeed(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const cid = "ingress_collection"
	members := []Member{
		{Node: "hub-node-0000000", Epoch: "hub-epoch-0000000"},
		{Node: "hub-node-0000001", Epoch: "hub-epoch-0000001"},
		{Node: "hub-node-0000002", Epoch: "hub-epoch-0000002"},
	}
	newNode := func(slot uint8) (*tests.TestApp, Pair) {
		t.Helper()
		a, err := tests.NewTestApp()
		check(err)
		t.Cleanup(a.Cleanup)
		check(cdc.Register(a, cdc.Config{Collections: "ingressnotes"}))
		check(a.Bootstrap())
		c := core.NewBaseCollection("ingressnotes")
		c.Id = cid
		c.Fields.Add(&core.TextField{Name: "title"})
		check(a.Save(c))
		schema, err := cdc.SchemaID(a, c)
		check(err)
		p := Pair{LocalID: members[slot].Node, Epoch: members[slot].Epoch, Slot: slot, Failover: true,
			Members: members, Scope: map[string]Projection{cid: {Schema: schema, Fields: map[string]bool{"title": true}}}}
		check(Install(a))
		check(p.Enroll(a, 0))
		return a, p
	}
	hub, h := newNode(0)
	writer, w := newNode(1)
	c, err := writer.FindCollectionByNameOrId(cid)
	check(err)
	r := core.NewRecord(c)
	r.Id = "111111111111111"
	r.Set("title", "edit")
	check(writer.Save(r))
	check(w.StagePending(writer))
	good, err := Next(writer)
	check(err)
	if good == nil {
		t.Fatal("no window")
	}
	check(h.ValidateIngress(hub, *good))

	raw, err := json.Marshal(good)
	check(err)
	for name, spoil := range map[string]func(*Window){
		"other group":       func(w *Window) { w.Contract = "0000" },
		"unknown slot":      func(w *Window) { w.Slot = 7 },
		"borrowed identity": func(w *Window) { w.Slot = 2 },
		"stale epoch":       func(w *Window) { w.Epoch = "hub-epoch-retired0" },
		"empty":             func(w *Window) { w.Records = nil },
		"duplicate row":     func(w *Window) { w.Records = append(w.Records, w.Records[0]) },
		"unselected field":  func(w *Window) { w.Records[0].Fields["secret"] = w.Records[0].Fields["title"] },
		"unselected table":  func(w *Window) { w.Records[0].Collection = "_superusers" },
		"stray attachment": func(w *Window) {
			w.Attachments = []Attachment{{Collection: cid, Record: "111111111111111", Name: "a.txt", Bytes: []byte("x"), Digest: digest([]byte("x"))}}
		},
		"malformed record id": func(w *Window) { w.Records[0].ID = "../x" },
	} {
		var bad Window
		check(json.Unmarshal(raw, &bad))
		spoil(&bad)
		if h.ValidateIngress(hub, bad) == nil {
			t.Error("accepted window with " + name)
		}
	}
}
