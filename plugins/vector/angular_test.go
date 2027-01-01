package vector

import (
	"fmt"
	"testing"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

func angularFixture(t testing.TB, corpus [][]float32) (*plugin, conf, conf) {
	t.Helper()
	p, exact := vectorBenchFixture(t, corpus, storeExactFixture)
	indexed := exact
	indexed.index = angularIndex
	err := p.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery("ALTER TABLE " + table(indexed) + " ADD COLUMN bucket INTEGER NOT NULL DEFAULT 0").Execute(); err != nil {
			return err
		}
		for i, v := range corpus {
			sig, _ := angularSignature(v)
			if _, err := tx.DB().NewQuery("UPDATE " + table(indexed) + " SET bucket={:b} WHERE id={:id}").Bind(dbx.Params{"b": sig, "id": fmt.Sprintf("row%08d", i)}).Execute(); err != nil {
				return err
			}
		}
		if _, err := tx.DB().NewQuery("CREATE INDEX angular_proof ON " + table(indexed) + "(bucket)").Execute(); err != nil {
			return err
		}
		return installPending(tx, indexed)
	})
	if err != nil {
		t.Fatal(err)
	}
	return p, exact, indexed
}

func TestAngularRecallAndExactScores(t *testing.T) {
	corpus, qs := loadVectorFixture(t)
	p, exact, indexed := angularFixture(t, corpus)
	var found, total int
	for _, q := range qs {
		want, err := p.top(exact, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		got, err := p.top(indexed, q, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(want) != 10 || len(got) != 10 {
			t.Fatalf("got %d exact, %d indexed", len(want), len(got))
		}
		for _, w := range want {
			for _, g := range got {
				if g.id == w.id {
					if g.score != w.score {
						t.Fatalf("unequal score for %s", w.id)
					}
					found++
				}
			}
			total++
		}
	}
	recall := float64(found) / float64(total)
	t.Logf("angular12 recall@10 %.3f (%d/%d)", recall, found, total)
	if recall < .90 {
		t.Fatalf("recall below .90 on this fixture")
	}
}

func BenchmarkAngularQuery(b *testing.B) {
	corpus, qs := loadVectorFixture(b)
	p, exact, indexed := angularFixture(b, corpus)
	for _, entry := range []struct {
		name string
		c    conf
	}{{"exact", exact}, {"angular12", indexed}} {
		b.Run(entry.name, func(b *testing.B) {
			i := 0
			b.ReportAllocs()
			for b.Loop() {
				out, err := p.top(entry.c, qs[i%len(qs)], 10)
				if err != nil || len(out) != 10 {
					b.Fatalf("%v %v", out, err)
				}
				i++
			}
		})
	}
}
