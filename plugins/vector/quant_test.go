package vector

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

func TestCompressedConfigLifecycle(t *testing.T) {
	dir := t.TempDir()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: dir, HideStartBanner: true})
	// Simulate upgrading an old config definition without the encoding field.
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	p := plugin{app: app}
	if err := p.ensureConfig(); err != nil {
		t.Fatal(err)
	}
	old, err := app.FindCollectionByNameOrId(ConfigCollection)
	if err != nil {
		t.Fatal(err)
	}
	old.Fields.RemoveByName("encoding")
	if err := app.Save(old); err != nil {
		t.Fatal(err)
	}
	if err := app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	access := "public = true"
	col := core.NewBaseCollection("features")
	col.ListRule = &access
	col.Fields.Add(&core.JSONField{Name: "embedding"}, &core.BoolField{Name: "public"})
	if err := app.Save(col); err != nil {
		t.Fatal(err)
	}
	vectors := [][]float32{{-1, 0, 0, 0, 1, 0, 0, 0, 0}, {.8, .2, .4, .3, 0, .1, 0, -.01, 0}, {1, 0, 0, 0, 0, 0, 0, 0, 0}, {.5, -.4, 0, 0, 0, 0, 0, 0, .1}}
	records := make([]*core.Record, 0, len(vectors))
	for i, v := range vectors {
		r := core.NewRecord(col)
		r.Set("embedding", v)
		r.Set("public", i != 2)
		if err := app.Save(r); err != nil {
			t.Fatal(err)
		}
		records = append(records, r)
	}
	configs, err := app.FindCollectionByNameOrId(ConfigCollection)
	if err != nil {
		t.Fatal(err)
	}
	cfg := core.NewRecord(configs)
	cfg.Set("collection", col.Name)
	cfg.Set("field", "embedding")
	cfg.Set("dims", 9)
	if err := app.Save(cfg); err != nil {
		t.Fatal(err)
	}
	q := []float32{1, 0, 0, 0, 0, 0, 0, 0, 0}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	for _, metric := range []string{"cosine", "dot", "l2"} {
		cfg.Set("metric", metric)
		cfg.Set("encoding", float32Encoding)
		if err := app.Save(cfg); err != nil {
			t.Fatal(err)
		}
		want, err := p.top(toConf(cfg), q, 3)
		if err != nil {
			t.Fatal(err)
		}
		for _, encoding := range []string{int8Encoding, int4Encoding, binaryEncoding} {
			cfg.Set("encoding", encoding)
			if err := app.Save(cfg); err != nil {
				t.Fatal(err)
			}
			c := toConf(cfg)
			var bytes int
			if err := app.DB().NewQuery("SELECT sum(length(vec)) FROM " + table(c)).Row(&bytes); err != nil || bytes != len(vectors)*compactSize(encoding, len(q)) {
				t.Fatalf("%s bytes=%d error=%v", encoding, bytes, err)
			}
			got, err := p.top(c, q, 3)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("%s %s got %+v want %+v: %v", metric, encoding, got, want, err)
			}
			for _, exact := range []string{"true", "false"} {
				res := httptest.NewRecorder()
				req := httptest.NewRequest("POST", "/api/novabase/vector/features/search", strings.NewReader(`{"vector":[1,0,0,0,0,0,0,0,0],"limit":3,"exact":`+exact+`}`))
				req.Header.Set("Content-Type", "application/json")
				mux.ServeHTTP(res, req)
				if res.Code != 200 {
					t.Fatalf("api %d %s", res.Code, res.Body.String())
				}
				var out struct {
					Approximate bool
					Items       []struct {
						Score  float64
						Record struct{ Id string }
					}
				}
				if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.Approximate != (exact == "false") || len(out.Items) != 3 || out.Items[0].Record.Id != records[1].Id {
					t.Fatalf("public results %v %s", err, res.Body.String())
				}
			}
		}
	}
	// Reject a bad config update without losing the active index.
	cfg.Set("field", "missing")
	if err := app.Save(cfg); err == nil {
		t.Fatal("invalid field change allowed")
	}
	cfg.Set("field", "embedding")
	if err := app.ClearBootstrap(); err != nil {
		t.Fatal(err)
	}
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	if ids, err := Rank(app, col.Name, "", q, "", 3); err != nil || len(ids) != 3 || ids[0] != records[2].Id {
		t.Fatalf("restart: %v %v", ids, err)
	}
	records[2].Set("embedding", nil)
	if err := app.Save(records[2]); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := app.DB().NewQuery("SELECT count(*) FROM " + table(toConf(cfg)) + " WHERE id={:id}").Bind(dbx.Params{"id": records[2].Id}).Row(&n); err != nil || n != 0 {
		t.Fatalf("unset left index entry %d %v", n, err)
	}
	cfg.Set("encoding", float32Encoding)
	if err := app.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if n, err := p.top(toConf(cfg), q, 3); err != nil || len(n) != 3 {
		t.Fatalf("restore exact %v %v", n, err)
	}
	if err := app.Delete(cfg); err != nil {
		t.Fatal(err)
	}
	if app.HasTable(tableName(toConf(cfg))) {
		t.Fatal("deleted config left index table")
	}
}

func TestPackedDotAndFloatValidation(t *testing.T) {
	q := []float32{-5, 6, 4, -2, -1, 3, 0, 4}
	v := []float32{3, -3, 3, -3, 3, -3, 3, -3}
	for _, enc := range []string{int8Encoding, int4Encoding, binaryEncoding} {
		blob, _, scale, center := encodeCompact(v, enc)
		got := compactDot(q, blob, enc, binaryLookup(q)) * scale
		for _, a := range q {
			got += float64(a) * center
		}
		want := 0.0
		for i, x := range q {
			want += float64(x * v[i])
		}
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("%s dot=%v want %v", enc, got, want)
		}
	}
	if _, err := parse(`[1e40]`, 1, true); err == nil {
		t.Fatal("overflow allowed")
	}
	if _, err := parse(`[]`, 1, true); err == nil {
		t.Fatal("empty query allowed")
	}
}
