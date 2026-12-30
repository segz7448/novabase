package instancesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/cdc"
	"github.com/segz7448/novabase/plugins/instancesync/internal/records"
	"github.com/segz7448/novabase/tests"
	"github.com/segz7448/novabase/tools/filesystem"
)

func TestPairedAppsOverTLSConvergeAfterDisconnect(t *testing.T) {
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const id = "111111111111111"
	const cid = "sync_collection"
	cfg := []Config{
		{Node: "integration-node-left", Epoch: "integration-node-left-epoch", Peer: "integration-node-right", PeerEpoch: "integration-node-right-epoch", InboundTokenEnv: "NB_TEST_LEFT_IN", OutboundTokenEnv: "NB_TEST_RIGHT_IN"},
		{Node: "integration-node-right", Epoch: "integration-node-right-epoch", Peer: "integration-node-left", PeerEpoch: "integration-node-left-epoch", Slot: 1, InboundTokenEnv: "NB_TEST_RIGHT_IN", OutboundTokenEnv: "NB_TEST_LEFT_IN"},
	}
	t.Setenv(cfg[0].InboundTokenEnv, strings.Repeat("A", 43))
	t.Setenv(cfg[1].InboundTokenEnv, strings.Repeat("B", 43))
	apps := make([]*tests.TestApp, 2)
	servers := make([]*httptest.Server, 2)
	routes := make([]atomic.Pointer[http.Handler], 2)
	var connected atomic.Bool
	baseline, err := filesystem.NewFileFromBytes([]byte("baseline attachment contents\n"), "baseline.txt")
	check(err)
	for i := range apps {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := routes[i].Load()
			if !connected.Load() || h == nil {
				w.WriteHeader(503)
				return
			}
			(*h).ServeHTTP(w, r)
		}))
		servers[i] = server
		t.Cleanup(server.Close)
		a, err := tests.NewTestApp()
		check(err)
		t.Cleanup(a.Cleanup)
		apps[i] = a
		col := core.NewBaseCollection("syncnotes")
		col.Id = cid
		col.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"}, &core.FileField{Name: "photo", MaxSelect: 1})
		check(a.Save(col))
		record := core.NewRecord(col)
		record.Id = id
		record.Set("title", "initial title")
		record.Set("body", "initial body")
		record.Set("photo", baseline)
		check(a.Save(record))
		check(cdc.Register(a, cdc.Config{Collections: "syncnotes"}))
		check(a.Bootstrap())
		cfg[i].Collections = map[string][]string{cid: {"title", "body", "photo"}}
	}
	for i, a := range apps {
		cfg[i].PeerOrigin = servers[1-i].URL
		scope, err := describe(a, cfg[i])
		check(err)
		base, err := scope.Fingerprint(context.Background(), a)
		check(err)
		if i == 1 && cfg[0].BaselineDigest != base.Digest {
			t.Fatal("the identical starting attachments must match")
		}
		if i == 0 {
			r, err := a.FindRecordById(cid, id)
			check(err)
			fs, err := a.NewFilesystem()
			check(err)
			key := r.BaseFilesPath() + "/" + baseline.Name
			check(fs.Upload([]byte("different bytes with the same filename"), key))
			changed, err := scope.Fingerprint(context.Background(), a)
			check(err)
			if changed.Digest == base.Digest {
				t.Fatal("attachment replacement not detected by baseline proof")
			}
			check(fs.Upload([]byte("baseline attachment contents\n"), key))
			check(fs.Close())
		}
		cfg[i].BaselineDigest = base.Digest
		configFile := filepath.Join(t.TempDir(), "pair.json")
		payload, err := json.Marshal(cfg[i])
		check(err)
		check(os.WriteFile(configFile, payload, 0600))
		check(register(a, configFile, servers[1-i].Client().Transport))
		check(a.Bootstrap())
		r, err := apis.NewRouter(a)
		check(err)
		check(a.OnServe().Trigger(&core.ServeEvent{App: a, Router: r}))
		h, err := r.BuildMux()
		check(err)
		routes[i].Store(&h)
		// Register termination after installing the route so it drains before
		// httptest closes its TLS listener or TestApp closes SQLite handles.
		t.Cleanup(func() { _ = a.ResetBootstrapState() })
	}
	fileBytes := []byte("test attachment stored and transferred by NovaBase\n")
	file, err := filesystem.NewFileFromBytes(fileBytes, "probe.txt")
	check(err)
	for i, k := range []string{"title", "body"} {
		r, err := apps[i].FindRecordById(cid, id)
		check(err)
		r.Set(k, []string{"left edit", "right edit"}[i])
		if i == 0 {
			r.Set("photo", file)
		}
		check(apps[i].Save(r))
	}

	// Check an explicit rollback and an offline attachment deleted before the
	// pair stages it. The archive must share the application transaction.
	canceled := errors.New("rollback upload probe")
	rolled, err := filesystem.NewFileFromBytes([]byte("roll me back"), "rollback.txt")
	check(err)
	checkRollback := apps[0].RunInTransaction(func(tx core.App) error {
		r, err := tx.FindRecordById(cid, id)
		if err != nil {
			return err
		}
		r.Set("photo", rolled)
		if err := tx.Save(r); err != nil {
			return err
		}
		return canceled
	})
	if !errors.Is(checkRollback, canceled) {
		t.Fatal(checkRollback)
	}
	var archiveRows int
	check(apps[0].DB().NewQuery(`SELECT count(*) FROM _nb_instance_files WHERE name LIKE 'rollback%'`).Row(&archiveRows))
	if archiveRows != 0 {
		t.Fatal("rolled back upload entered attachment archive")
	}
	newCol, err := apps[0].FindCollectionByNameOrId(cid)
	check(err)
	transient := core.NewRecord(newCol)
	transient.Id = "222222222222222"
	tmpFile, err := filesystem.NewFileFromBytes([]byte("exists briefly while offline"), "transient.txt")
	check(err)
	transient.Set("photo", tmpFile)
	check(apps[0].Save(transient))
	check(apps[0].Delete(transient))
	connected.Store(true)
	wait := func(why string, f func() bool) {
		t.Helper()
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			if f() {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatal(why)
	}
	wait("TLS peers did not converge on disjoint fields", func() bool {
		for _, a := range apps {
			r, err := a.FindRecordById(cid, id)
			check(err)
			if r.GetString("title") != "left edit" || r.GetString("body") != "right edit" {
				return false
			}
		}
		return true
	})
	wait("offline attachment tombstone did not replicate", func() bool {
		r, err := records.Load(apps[1], cid, transient.Id)
		check(err)
		return r.Schema != "" && !r.Exists()
	})
	r, err := apps[1].FindRecordById(cid, id)
	check(err)
	if r.GetString("photo") != file.Name {
		t.Fatalf("attachment name did not converge: %q vs %q", r.GetString("photo"), file.Name)
	}
	fs, err := apps[1].NewFilesystem()
	check(err)
	defer fs.Close()
	reader, err := fs.GetReader(r.BaseFilesPath() + "/" + file.Name)
	check(err)
	got, err := io.ReadAll(reader)
	check(err)
	check(reader.Close())
	if !bytes.Equal(got, fileBytes) {
		t.Fatal("replicated attachment did not match the uploaded bytes")
	}

	connected.Store(false)
	for i, a := range apps {
		r, err := a.FindRecordById(cid, id)
		check(err)
		r.Set("title", []string{"phone title", "server title"}[i])
		check(a.Save(r))
	}
	connected.Store(true)
	wait("same-field conflict did not reach both peers", func() bool {
		for _, a := range apps {
			r, err := records.Load(a, cid, id)
			check(err)
			if !r.Conflicted() {
				return false
			}
		}
		return true
	})
	super, err := apps[0].FindCollectionByNameOrId(core.CollectionNameSuperusers)
	check(err)
	admin := core.NewRecord(super)
	admin.SetEmail("sync-test@example.test")
	admin.SetPassword("local-test-only-password")
	check(apps[0].Save(admin))
	token, err := admin.NewAuthToken()
	check(err)
	endpoint := servers[0].URL + "/api/novabase/instance-sync/v1/admin/conflicts/" + cid
	resp, err := servers[0].Client().Get(endpoint)
	check(err)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatal("anonymous conflict read", resp.StatusCode)
	}
	req, err := http.NewRequest("GET", endpoint, nil)
	check(err)
	req.Header.Set("Authorization", token)
	resp, err = servers[0].Client().Do(req)
	check(err)
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatal("conflict list", resp.StatusCode)
	}
	var list struct {
		Items []records.Conflict `json:"items"`
	}
	check(json.NewDecoder(resp.Body).Decode(&list))
	resp.Body.Close()
	if len(list.Items) != 1 {
		t.Fatal("missing durable admin conflict", list.Items)
	}
	// Resolve to the already displayed provisional title. Even this must
	// publish an owner choice to the peer, rather than rely on a new CDC row.
	body, err := json.Marshal(map[string]any{"revision": list.Items[0].Revision, "choices": map[string]uint8{"title": 0}})
	check(err)
	resolve := func() int {
		req, err := http.NewRequest("POST", endpoint+"/"+id, bytes.NewReader(body))
		check(err)
		req.Header.Set("Authorization", token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := servers[0].Client().Do(req)
		check(err)
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := resolve(); code != 204 {
		t.Fatal("resolve", code)
	}
	if code := resolve(); code != 409 {
		t.Fatal("stale resolution allowed", code)
	}
	wait("owner resolution did not converge", func() bool {
		for _, a := range apps {
			r, err := records.Load(a, cid, id)
			check(err)
			v, conflict := r.Projection()
			if conflict || string(v["title"]) != `"phone title"` {
				return false
			}
		}
		return true
	})

	// Both sides replace the same attachment while apart. Keeping the one that
	// is not displayed must deliver its real bytes and drop the other copy.
	connected.Store(false)
	contents := [][]byte{[]byte("photo chosen on the left\n"), []byte("photo chosen on the right\n")}
	names := make([]string, 2)
	for i, a := range apps {
		f, err := filesystem.NewFileFromBytes(contents[i], []string{"leftphoto.txt", "rightphoto.txt"}[i])
		check(err)
		names[i] = f.Name
		r, err := a.FindRecordById(cid, id)
		check(err)
		r.Set("photo", f)
		check(a.Save(r))
	}
	connected.Store(true)
	wait("attachment conflict did not reach both peers", func() bool {
		for _, a := range apps {
			r, err := records.Load(a, cid, id)
			check(err)
			if !r.Conflicted() {
				return false
			}
		}
		return true
	})
	held := func(a *tests.TestApp, name string) int {
		var n int
		check(a.DB().NewQuery(`SELECT count(*) FROM _nb_instance_files WHERE name={:n}`).Bind(dbx.Params{"n": name}).Row(&n))
		return n
	}
	for i, a := range apps {
		for _, name := range names {
			if held(a, name) == 0 {
				t.Fatalf("peer %d dropped an unresolved alternative %s", i, name)
			}
		}
	}
	current, err := records.ListConflicts(apps[0], cid, "")
	check(err)
	if len(current) != 1 {
		t.Fatal("expected one attachment conflict", current)
	}
	body, err = json.Marshal(map[string]any{"revision": current[0].Revision, "choices": map[string]uint8{"photo": 1}})
	check(err)
	if code := resolve(); code != 204 {
		t.Fatal("resolve attachment", code)
	}
	wait("chosen attachment did not converge", func() bool {
		for _, a := range apps {
			state, err := records.Load(a, cid, id)
			check(err)
			r, err := a.FindRecordById(cid, id)
			check(err)
			if state.Conflicted() || r.GetString("photo") != names[1] || held(a, names[0]) != 0 {
				return false
			}
		}
		return true
	})
	for i, a := range apps {
		r, err := a.FindRecordById(cid, id)
		check(err)
		fsys, err := a.NewFilesystem()
		check(err)
		reader, err := fsys.GetReader(r.BaseFilesPath() + "/" + names[1])
		check(err)
		got, err := io.ReadAll(reader)
		check(err)
		check(reader.Close())
		check(fsys.Close())
		if !bytes.Equal(got, contents[1]) || held(a, names[1]) == 0 {
			t.Fatalf("peer %d does not hold the chosen attachment bytes", i)
		}
	}
}
