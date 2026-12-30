package fts

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

// BenchmarkSearch exercises the same API and model paths on both revisions.
func BenchmarkSearch(b *testing.B) {
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: b.TempDir(), HideStartBanner: true})
	MustRegister(app)
	if err := app.Bootstrap(); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = app.ClearBootstrap() })
	c := core.NewBaseCollection("benchdocs")
	public := ""
	c.ListRule = &public
	c.Fields.Add(&core.TextField{Name: "title"}, &core.TextField{Name: "body"}, &core.NumberField{Name: "views"})
	if err := app.Save(c); err != nil {
		b.Fatal(err)
	}
	rs := make([]*core.Record, 3000)
	for i := range rs {
		r := core.NewRecord(c)
		r.Set("title", fmt.Sprintf("document common number %d", i))
		text := strings.Repeat("engine ranked public search index with updates ", 16)
		if i%100 == 0 {
			text += " rareword"
		}
		r.Set("body", text)
		if err := app.Save(r); err != nil {
			b.Fatal(err)
		}
		rs[i] = r
	}
	r, err := apis.NewRouter(app)
	if err != nil {
		b.Fatal(err)
	}
	if err := app.OnServe().Trigger(&core.ServeEvent{App: app, Router: r}); err != nil {
		b.Fatal(err)
	}
	mux, err := r.BuildMux()
	if err != nil {
		b.Fatal(err)
	}
	for _, term := range []string{"common", "rareword"} {
		b.Run(term, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, httptest.NewRequest("GET", "/api/novabase/search/benchdocs?q="+term+"&limit=20", nil))
				if res.Code != 200 {
					b.Fatalf("search: %d %s", res.Code, res.Body.String())
				}
			}
		})
	}
	b.Run("update-other-field", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			rr := rs[i%len(rs)]
			rr.Set("views", i)
			if err := app.Save(rr); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
	b.Run("update-indexed-field", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			rr := rs[i%len(rs)]
			rr.Set("title", fmt.Sprintf("updated common %d", i))
			if err := app.Save(rr); err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}
