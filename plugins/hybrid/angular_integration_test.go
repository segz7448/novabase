package hybrid

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fts"
	"github.com/segz7448/novabase/plugins/vector"
)

func TestAngularHybridExactAndVisibility(t *testing.T) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	vector.MustRegister(app)
	fts.MustRegister(app)
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	defer app.ClearBootstrap()
	col := core.NewBaseCollection("search_docs")
	public := "public = true"
	col.ListRule = &public
	col.Fields.Add(&core.TextField{Name: "body"}, &core.BoolField{Name: "public"}, &core.JSONField{Name: "embedding"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	q := make([]float32, 48)
	for i := range q {
		q[i] = .5
	}
	var allowed string
	for i := 0; i < 32; i++ {
		r := core.NewRecord(col)
		v := append([]float32(nil), q...)
		v[i] = float32(i + 1)
		r.Set("embedding", v)
		r.Set("body", "planetary annulus")
		r.Set("public", i == 0)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			allowed = r.Id
		}
	}
	cfgCol, err := app.FindCollectionByNameOrId(vector.ConfigCollection)
	if err != nil {
		t.Fatal(err)
	}
	cfg := core.NewRecord(cfgCol)
	cfg.Set("collection", col.Name)
	cfg.Set("field", "embedding")
	cfg.Set("dims", len(q))
	cfg.Set("metric", "cosine")
	cfg.Set("index", "angular12")
	if err = app.Save(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Set("metric", "dot")
	if err = app.Save(cfg); err == nil {
		t.Fatal("opted into an unsupported metric")
	}
	cfg.Set("metric", "cosine")
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	for _, exact := range []bool{false, true} {
		raw, err := json.Marshal(map[string]any{"q": "annulus", "vector": q, "exactVector": exact, "limit": 10})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/novabase/hybrid/search_docs", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != 200 {
			t.Fatalf("api: %d %s", res.Code, res.Body.String())
		}
		var out struct {
			Used   map[string]string
			Vector vector.RankInfo
			Items  []struct {
				Record struct{ ID string }
				Ranks  map[string]int
			}
		}
		if err = json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Used["text"] != "ok" || out.Used["vector"] != "ok" || out.Vector.Index != "angular12" || out.Vector.Approximate == exact || len(out.Items) != 1 || out.Items[0].Record.ID != allowed || len(out.Items[0].Ranks) != 2 {
			t.Fatalf("hybrid exact=%t: %s", exact, res.Body.String())
		}
	}
	// Bypass the Go hook: this models a database commit that landed just
	// before the indexing process died. The configured query must use the
	// source vector until the pending marker can be replayed at startup.
	opposite := make([]float32, len(q))
	for i, x := range q {
		opposite[i] = -x
	}
	payload, err := json.Marshal(opposite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = app.DB().NewQuery(`UPDATE search_docs SET embedding={:v} WHERE id={:id}`).Bind(dbx.Params{"v": string(payload), "id": allowed}).Execute(); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		ids, _, err := vector.RankContext(context.Background(), app, col.Name, "embedding", q, "", 1, false)
		if err != nil || len(ids) != 1 || ids[0] == allowed {
			t.Fatalf("read stale index after a committed change: %v %v", ids, err)
		}
	}
	check()
	if err = app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	if err = app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	check()
	var pending int
	if err = app.DB().NewQuery(`SELECT count(*) FROM _nb_vector_pending__nbv_search_docs__embedding`).Row(&pending); err != nil || pending != 0 {
		t.Fatalf("pending change not replayed at restart: %d %v", pending, err)
	}

	// Raw inserts and deletes leave the same durable note, while ordinary
	// model writes clear theirs once indexed.
	count := func(want int) {
		t.Helper()
		var n int
		if err := app.DB().NewQuery(`SELECT count(*) FROM _nb_vector_pending__nbv_search_docs__embedding`).Row(&n); err != nil || n != want {
			t.Fatalf("pending %d want %d: %v", n, want, err)
		}
	}
	current, err := app.FindCollectionByNameOrId(col.Id)
	if err != nil {
		t.Fatal(err)
	}
	r := core.NewRecord(current)
	r.Set("embedding", q)
	r.Set("body", "later")
	if err = app.Save(r); err != nil {
		t.Fatal(err)
	}
	count(0)
	if err = app.Delete(r); err != nil {
		t.Fatal(err)
	}
	count(0)
	if _, err = app.DB().NewQuery(`INSERT INTO search_docs(id,embedding) VALUES ('rawinsert000001',{:v})`).Bind(dbx.Params{"v": string(payload)}).Execute(); err != nil {
		t.Fatal(err)
	}
	count(1)
	if _, err = app.DB().NewQuery(`DELETE FROM search_docs WHERE id={:id}`).Bind(dbx.Params{"id": allowed}).Execute(); err != nil {
		t.Fatal(err)
	}
	count(2)
	if err = app.Delete(current); err == nil {
		t.Fatal("deleted the source of an active angular index")
	}
	rule := "public = false"
	current.ListRule = &rule
	current.Fields.Add(&core.TextField{Name: "note"})
	if err = app.Save(current); err != nil {
		t.Fatalf("rule and unrelated field edit refused: %v", err)
	}
	current.Fields.RemoveByName("embedding")
	if err = app.Save(current); err == nil {
		t.Fatal("removed the vector field of an active angular index")
	}
}
