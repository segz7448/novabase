package vector

import (
	"testing"

	"github.com/segz7448/novabase/core"
)

func BenchmarkCompactVector(b *testing.B) {
	corpus, qs := loadVectorFixture(b)
	for _, codec := range []string{int8Encoding, int4Encoding, binaryEncoding} {
		b.Run(codec, func(b *testing.B) {
			p, c := vectorBenchFixture(b, corpus, func(app core.App, c conf, id, raw string, _ []float32) error {
				c.encoding = codec
				return storeVector(app, c, id, raw)
			})
			c.encoding = codec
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
		})
	}
}

func TestCompactRecall(t *testing.T) {
	corpus, qs := loadVectorFixture(t)
	exact, ref := vectorBenchFixture(t, corpus, storeExactFixture)
	for _, codec := range []string{int8Encoding, int4Encoding, binaryEncoding} {
		t.Run(codec, func(t *testing.T) {
			p, c := vectorBenchFixture(t, corpus, func(app core.App, c conf, id, raw string, _ []float32) error {
				c.encoding = codec
				return storeVector(app, c, id, raw)
			})
			c.encoding = codec
			for _, metric := range []string{"cosine", "dot", "l2"} {
				c.metric, ref.metric = metric, metric
				total, minimum := 0, 10
				for _, q := range qs {
					want, err := exact.top(ref, q, 10)
					if err != nil {
						t.Fatal(err)
					}
					got, err := p.top(c, q, 10)
					if err != nil {
						t.Fatal(err)
					}
					n := 0
					for _, h := range want {
						for _, k := range got {
							if h.id == k.id {
								n++
								if h.score != k.score {
									t.Fatalf("rerank changed exact score %v %v", h, k)
								}
							}
						}
					}
					total += n
					minimum = min(minimum, n)
				}
				recall := float64(total) / (10 * float64(len(qs)))
				t.Logf("%s recall@10=%.4f, min hits=%d, queries=%d", metric, recall, minimum, len(qs))
				floor := .98
				if codec == binaryEncoding {
					floor = .90
				}
				if recall < floor {
					t.Fatalf("recall below tested floor %.2f", floor)
				}
			}
		})
	}
}
