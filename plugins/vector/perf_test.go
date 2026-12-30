package vector

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
)

const fixtureRows = 8000
const fixtureDims = 384

// Reproducible dense, signed clustered vectors plus held-out query vectors.
// NVEC_FIXTURE may supply another corpus: {"vectors":[...],"queries":[...]}.
func loadVectorFixture(t testing.TB) ([][]float32, [][]float32) {
	t.Helper()
	if path := os.Getenv("NVEC_FIXTURE"); path != "" {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var d struct{ Vectors, Queries [][]float32 }
		if err := json.NewDecoder(io.LimitReader(f, 256<<20)).Decode(&d); err != nil {
			t.Fatal(err)
		}
		if len(d.Vectors) < 100 || len(d.Queries) == 0 || len(d.Vectors[0]) == 0 {
			t.Fatal("bad external fixture")
		}
		return d.Vectors, d.Queries
	}
	r := rand.New(rand.NewPCG(539, 833))
	centers := make([][]float32, 64)
	for i := range centers {
		centers[i] = make([]float32, fixtureDims)
		for j := range centers[i] {
			centers[i][j] = float32(r.NormFloat64())
		}
	}
	makeV := func(i int) []float32 {
		v := make([]float32, fixtureDims)
		for j, x := range centers[i%len(centers)] {
			v[j] = x + float32(r.NormFloat64()*.58)
		}
		return v
	}
	corpus := make([][]float32, fixtureRows)
	for i := range corpus {
		corpus[i] = makeV(i)
	}
	qs := make([][]float32, 32)
	for i := range qs {
		qs[i] = makeV(i * 2)
	}
	return corpus, qs
}

func vectorBenchFixture(t testing.TB, vs [][]float32, store func(core.App, conf, string, string, []float32) error) (*plugin, conf) {
	t.Helper()
	app := novabase.NewWithConfig(novabase.Config{DefaultDataDir: t.TempDir(), HideStartBanner: true})
	if err := app.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.ClearBootstrap() })
	c := conf{collection: "embdocs", field: "embedding", metric: "cosine", dims: len(vs[0])}
	err := app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`CREATE TABLE embdocs(id TEXT PRIMARY KEY,embedding TEXT NOT NULL)`).Execute(); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery("CREATE TABLE " + table(c) + " (id TEXT PRIMARY KEY,norm REAL NOT NULL,vec BLOB NOT NULL,scale REAL NOT NULL DEFAULT 0,center REAL NOT NULL DEFAULT 0)").Execute(); err != nil {
			return err
		}
		for i, v := range vs {
			id := fmt.Sprintf("row%08d", i)
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if _, err := tx.DB().NewQuery(`INSERT INTO embdocs VALUES ({:i},{:v})`).Bind(dbx.Params{"i": id, "v": string(raw)}).Execute(); err != nil {
				return err
			}
			if err := store(tx, c, id, string(raw), v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return &plugin{app: app}, c
}

func storeExactFixture(app core.App, c conf, id, raw string, v []float32) error {
	blob, n := encode(v)
	_, err := app.DB().NewQuery("INSERT INTO " + table(c) + "(id,norm,vec) VALUES ({:i},{:n},{:v})").Bind(dbx.Params{"i": id, "n": n, "v": blob}).Execute()
	return err
}

func BenchmarkExactVector(b *testing.B) {
	corpus, qs := loadVectorFixture(b)
	p, c := vectorBenchFixture(b, corpus, storeExactFixture)

	i := 0
	b.ReportAllocs()
	for b.Loop() {
		hits, err := p.top(c, qs[i%len(qs)], 10)
		if err != nil || len(hits) != 10 {
			b.Fatalf("top: %v %v", hits, err)
		}
		i++
	}
	reportStorage(b, p, c)
}

func reportStorage(b *testing.B, p *plugin, c conf) {
	var payload, physical int64
	if err := p.app.DB().NewQuery("SELECT SUM(length(vec)) FROM " + table(c)).Row(&payload); err != nil {
		b.Fatal(err)
	}
	base := table(c)[1 : len(table(c))-1]
	if err := p.app.DB().NewQuery("SELECT SUM(pgsize) FROM dbstat WHERE name IN ({:t},{:index})").Bind(dbx.Params{"t": base, "index": "sqlite_autoindex_" + base + "_1"}).Row(&physical); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(payload), "index-blob-bytes")
	b.ReportMetric(float64(physical), "index-page-bytes")
}
