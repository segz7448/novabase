// Package hybrid combines full-text (FTS5, BM25) and vector search with
// Reciprocal Rank Fusion.
//
//	POST /api/novabase/hybrid/{collection}
//	     {"q":"text query", "vector":[...] (optional, else embedded from q),
//	      "limit":10, "k":60, "weights":{"text":1,"vector":1}, "field":"embedding"}
//
// Each ranker returns its top candidates. A record's fused score is the sum of
// weight/(k+rank) over the rankers that returned it (rank starts at 1). If only
// one ranker is available (no vector field, or no embed_url and no vector sent)
// the response says so in "used" and the result is that ranker alone. The
// collection's listRule is applied to every hit.
package hybrid

import (
	"net/http"
	"sort"

	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fts"
	"github.com/segz7448/novabase/plugins/vector"
)

// Fuse merges ranked id lists with weighted Reciprocal Rank Fusion.
func Fuse(lists [][]string, weights []float64, k float64) (ids []string, scores map[string]float64) {
	scores = map[string]float64{}
	for li, l := range lists {
		for i, id := range l {
			scores[id] += weights[li] / (k + float64(i+1))
		}
	}
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool {
		if scores[ids[a]] != scores[ids[b]] {
			return scores[ids[a]] > scores[ids[b]]
		}
		return ids[a] < ids[b]
	})
	return ids, scores
}

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/hybrid/{collection}", search)
		return e.Next()
	})
}

func search(e *core.RequestEvent) error {
	col, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || col.IsView() {
		return e.NotFoundError("Missing collection.", err)
	}
	if col.ListRule == nil && !e.HasSuperuserAuth() {
		return e.ForbiddenError("Only superusers can search this collection.", nil)
	}
	var in struct {
		Q           string             `json:"q"`
		Vector      []float32          `json:"vector"`
		Field       string             `json:"field"`
		Limit       int                `json:"limit"`
		K           float64            `json:"k"`
		Weights     map[string]float64 `json:"weights"`
		ExactVector bool               `json:"exactVector"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	if in.Q == "" && in.Vector == nil {
		return e.BadRequestError("Send q, a vector, or both.", nil)
	}
	if in.Limit <= 0 {
		in.Limit = 10
	}
	if in.Limit > 100 {
		in.Limit = 100
	}
	if in.K <= 0 {
		in.K = 60
	}
	wt, wv := 1.0, 1.0
	if w, ok := in.Weights["text"]; ok {
		wt = w
	}
	if w, ok := in.Weights["vector"]; ok {
		wv = w
	}
	pool := in.Limit * 5

	var lists [][]string
	var weights []float64
	used := map[string]string{}
	var vectorInfo *vector.RankInfo
	if in.Q != "" {
		if ids, err := fts.Rank(e.App, col, in.Q, pool); err == nil {
			lists, weights = append(lists, ids), append(weights, wt)
			used["text"] = "ok"
		} else {
			used["text"] = "skipped: " + err.Error()
		}
	}
	if in.Vector != nil || in.Q != "" {
		if ids, rankInfo, err := vector.RankContext(e.Request.Context(), e.App, col.Name, in.Field, in.Vector, in.Q, pool, in.ExactVector); err == nil {
			vectorInfo = &rankInfo
			lists, weights = append(lists, ids), append(weights, wv)
			used["vector"] = "ok"
		} else {
			used["vector"] = "skipped: " + err.Error()
		}
	}
	if len(lists) == 0 {
		return e.BadRequestError("No ranker could run: text="+used["text"]+" vector="+used["vector"], nil)
	}

	ids, scores := Fuse(lists, weights, in.K)
	// per-ranker rank for transparency
	rankOf := make([]map[string]int, len(lists))
	for i, l := range lists {
		rankOf[i] = map[string]int{}
		for j, id := range l {
			rankOf[i][id] = j + 1
		}
	}
	info, err := e.RequestInfo()
	if err != nil {
		return e.InternalServerError("", err)
	}
	super := e.HasSuperuserAuth()
	var kept []*core.Record
	items := []map[string]any{}
	for _, id := range ids {
		if len(items) >= in.Limit {
			break
		}
		rec, err := e.App.FindRecordById(col, id)
		if err != nil {
			continue
		}
		if !super {
			if ok, _ := e.App.CanAccessRecord(rec, info, col.ListRule); !ok {
				continue
			}
		}
		kept = append(kept, rec)
		it := map[string]any{"score": scores[id]}
		ranks := map[string]int{}
		li := 0
		if used["text"] == "ok" {
			if r, ok := rankOf[li][id]; ok {
				ranks["text"] = r
			}
			li++
		}
		if used["vector"] == "ok" {
			if r, ok := rankOf[li][id]; ok {
				ranks["vector"] = r
			}
		}
		it["ranks"] = ranks
		items = append(items, it)
	}
	if err := apis.EnrichRecords(e, kept); err != nil {
		return e.InternalServerError("", err)
	}
	for i, r := range kept {
		items[i]["record"] = r
	}
	return e.JSON(http.StatusOK, map[string]any{"k": in.K, "used": used, "vector": vectorInfo, "total": len(items), "items": items})
}
