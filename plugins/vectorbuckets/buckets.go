// Package vectorbuckets stores independent, owner-scoped vector indexes in SQLite.
package vectorbuckets

import (
	"container/heap"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"regexp"
	"sort"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const maxItems = 10000
const maxBytes = 32 << 20

var bucketName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
var itemKey = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,120}$`)

func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		return e.App.RunInTransaction(func(tx core.App) error {
			for _, sql := range []string{
				`CREATE TABLE IF NOT EXISTS _nb_vector_buckets (owner_collection TEXT NOT NULL, owner TEXT NOT NULL, name TEXT NOT NULL, dims INTEGER NOT NULL, metric TEXT NOT NULL, PRIMARY KEY(owner_collection,owner,name))`,
				`CREATE TABLE IF NOT EXISTS _nb_vector_bucket_items (owner_collection TEXT NOT NULL, owner TEXT NOT NULL, name TEXT NOT NULL, item TEXT NOT NULL, vec BLOB NOT NULL, norm REAL NOT NULL, PRIMARY KEY(owner_collection,owner,name,item), FOREIGN KEY(owner_collection,owner,name) REFERENCES _nb_vector_buckets(owner_collection,owner,name) ON DELETE CASCADE)`,
			} {
				if _, err := tx.DB().NewQuery(sql).Execute(); err != nil {
					return err
				}
			}
			return nil
		})
	})
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		g := e.Router.Group("/api/novabase/vector-buckets").Bind(apis.RequireAuth())
		g.GET("", list)
		g.POST("/{bucket}", create)
		g.DELETE("/{bucket}", drop)
		g.PUT("/{bucket}/items/{key}", put)
		g.GET("/{bucket}/items/{key}", get)
		g.DELETE("/{bucket}/items/{key}", remove)
		g.POST("/{bucket}/search", search)
		return e.Next()
	})
	app.OnRecordDelete().BindFunc(func(e *core.RecordEvent) error {
		if !e.Record.Collection().IsAuth() {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			if _, err := tx.DB().Delete("_nb_vector_buckets", dbx.HashExp{"owner_collection": e.Record.Collection().Id, "owner": e.Record.Id}).Execute(); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
	app.OnCollectionDelete().BindFunc(func(e *core.CollectionEvent) error {
		if !e.Collection.IsAuth() {
			return e.Next()
		}
		a := e.App
		return a.RunInTransaction(func(tx core.App) error {
			if _, err := tx.DB().Delete("_nb_vector_buckets", dbx.HashExp{"owner_collection": e.Collection.Id}).Execute(); err != nil {
				return err
			}
			e.App = tx
			defer func() { e.App = a }()
			return e.Next()
		})
	})
}

type bucket struct {
	Name   string `db:"name" json:"name"`
	Dims   int    `db:"dims" json:"dimensions"`
	Metric string `db:"metric" json:"metric"`
}

func owner(e *core.RequestEvent) dbx.HashExp {
	return dbx.HashExp{"owner_collection": e.Auth.Collection().Id, "owner": e.Auth.Id}
}
func scope(e *core.RequestEvent) dbx.HashExp {
	s := owner(e)
	s["name"] = e.Request.PathValue("bucket")
	return s
}
func item(e *core.RequestEvent) dbx.HashExp {
	s := scope(e)
	s["item"] = e.Request.PathValue("key")
	return s
}
func lookup(app core.App, s dbx.HashExp) (bucket, error) {
	var b bucket
	err := app.DB().Select("name", "dims", "metric").From("_nb_vector_buckets").Where(s).One(&b)
	return b, err
}
func list(e *core.RequestEvent) error {
	b := []bucket{}
	if err := e.App.DB().Select("name", "dims", "metric").From("_nb_vector_buckets").Where(owner(e)).OrderBy("name").All(&b); err != nil {
		return err
	}
	return e.JSON(200, b)
}
func create(e *core.RequestEvent) error {
	var b bucket
	if !bucketName.MatchString(e.Request.PathValue("bucket")) || e.BindBody(&b) != nil || b.Dims < 1 || b.Dims > 2048 || (b.Metric != "cosine" && b.Metric != "dot" && b.Metric != "l2") {
		return e.BadRequestError("Invalid name, dimensions (1-2048), or metric (cosine, dot, l2).", nil)
	}
	b.Name = e.Request.PathValue("bucket")
	err := e.App.RunInTransaction(func(tx core.App) error {
		n := 0
		if err := tx.DB().Select("COUNT(*)").From("_nb_vector_buckets").Where(owner(e)).Row(&n); err != nil {
			return err
		}
		if n >= 16 {
			return e.BadRequestError("Bucket limit reached.", nil)
		}
		s := owner(e)
		p := dbx.Params{"owner_collection": s["owner_collection"], "owner": s["owner"], "name": b.Name, "dims": b.Dims, "metric": b.Metric}
		if _, err := lookup(tx, scope(e)); err == nil {
			return e.BadRequestError("Bucket already exists.", nil)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err := tx.DB().Insert("_nb_vector_buckets", p).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.JSON(201, b)
}
func drop(e *core.RequestEvent) error {
	r, err := e.App.DB().Delete("_nb_vector_buckets", scope(e)).Execute()
	return deleted(e, r, err)
}
func remove(e *core.RequestEvent) error {
	r, err := e.App.DB().Delete("_nb_vector_bucket_items", item(e)).Execute()
	return deleted(e, r, err)
}
func deleted(e *core.RequestEvent, r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return e.NotFoundError("Not found.", nil)
	}
	return e.NoContent(204)
}
func input(raw []float64, dims int) ([]byte, float64, bool) {
	if len(raw) != dims {
		return nil, 0, false
	}
	v := make([]byte, 4*dims)
	sum := 0.0
	for i, f := range raw {
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > math.MaxFloat32 {
			return nil, 0, false
		}
		x := float32(f)
		binary.LittleEndian.PutUint32(v[i*4:], math.Float32bits(x))
		sum += float64(x) * float64(x)
	}
	return v, math.Sqrt(sum), true
}
func value(blob []byte, i int) float64 {
	return float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[4*i:])))
}
func put(e *core.RequestEvent) error {
	var in struct {
		Vector []float64 `json:"vector"`
	}
	if !itemKey.MatchString(e.Request.PathValue("key")) || e.BindBody(&in) != nil {
		return e.BadRequestError("Invalid vector item.", nil)
	}
	err := e.App.RunInTransaction(func(tx core.App) error {
		b, err := lookup(tx, scope(e))
		if errors.Is(err, sql.ErrNoRows) {
			return e.NotFoundError("Bucket not found.", nil)
		}
		if err != nil {
			return err
		}
		blob, norm, ok := input(in.Vector, b.Dims)
		if !ok || (b.Metric == "cosine" && norm == 0) {
			return e.BadRequestError("Wrong vector dimensions or unsupported values.", nil)
		}
		var n, bytes int
		if err := tx.DB().Select("COUNT(*)", "COALESCE(SUM(length(vec)),0)").From("_nb_vector_bucket_items").Where(scope(e)).Row(&n, &bytes); err != nil {
			return err
		}
		if n >= maxItems || bytes+len(blob) > maxBytes {
			var v int
			err := tx.DB().Select("1").From("_nb_vector_bucket_items").Where(item(e)).Row(&v)
			if errors.Is(err, sql.ErrNoRows) {
				return e.BadRequestError("Vector bucket quota reached.", nil)
			}
			if err != nil {
				return err
			}
		}
		p := item(e)
		p["vec"] = blob
		p["norm"] = norm
		_, err = tx.DB().NewQuery(`INSERT INTO _nb_vector_bucket_items(owner_collection,owner,name,item,vec,norm) VALUES({:owner_collection},{:owner},{:name},{:item},{:vec},{:norm}) ON CONFLICT(owner_collection,owner,name,item) DO UPDATE SET vec=excluded.vec,norm=excluded.norm`).Bind(dbx.Params(p)).Execute()
		return err
	})
	if err != nil {
		return err
	}
	return e.NoContent(204)
}
func get(e *core.RequestEvent) error {
	var blob []byte
	err := e.App.DB().Select("vec").From("_nb_vector_bucket_items").Where(item(e)).Row(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Vector not found.", nil)
	}
	if err != nil {
		return err
	}
	out := make([]float64, len(blob)/4)
	for i := range out {
		out[i] = value(blob, i)
	}
	return e.JSON(200, map[string]any{"key": e.Request.PathValue("key"), "vector": out})
}

type hit struct {
	Key   string  `json:"key"`
	Score float64 `json:"score"`
}
type hits []hit

func (h hits) Len() int { return len(h) }
func (h hits) Less(i, j int) bool {
	if h[i].Score == h[j].Score {
		return h[i].Key > h[j].Key
	}
	return h[i].Score < h[j].Score
}
func (h hits) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *hits) Push(a any)   { *h = append(*h, a.(hit)) }
func (h *hits) Pop() any     { o := *h; i := len(o) - 1; v := o[i]; *h = o[:i]; return v }
func search(e *core.RequestEvent) error {
	var in struct {
		Vector []float64 `json:"vector"`
		Limit  int       `json:"limit"`
	}
	if err := e.BindBody(&in); err != nil || in.Limit < 0 || in.Limit > 100 {
		return e.BadRequestError("Invalid search.", nil)
	}
	if in.Limit == 0 {
		in.Limit = 10
	}
	if err := apis.CheckRateLimit(e, "nb_vector_bucket_search", core.RateLimitRule{MaxRequests: 120, Duration: 60}); err != nil {
		return err
	}
	b, err := lookup(e.App, scope(e))
	if errors.Is(err, sql.ErrNoRows) {
		return e.NotFoundError("Bucket not found.", nil)
	}
	if err != nil {
		return err
	}
	blob, norm, ok := input(in.Vector, b.Dims)
	if !ok || (b.Metric == "cosine" && norm == 0) {
		return e.BadRequestError("Wrong vector dimensions or unsupported values.", nil)
	}
	rows, err := e.App.DB().Select("item", "vec", "norm").From("_nb_vector_bucket_items").Where(scope(e)).WithContext(e.Request.Context()).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	out := hits{}
	for rows.Next() {
		var key string
		var v []byte
		var n float64
		if err := rows.Scan(&key, &v, &n); err != nil {
			return err
		}
		if len(v) != len(blob) {
			continue
		}
		score := 0.0
		for i := 0; i < b.Dims; i++ {
			score += value(v, i) * value(blob, i)
		}
		if b.Metric == "cosine" {
			if n == 0 {
				continue
			}
			score /= norm * n
		}
		if b.Metric == "l2" {
			score = -math.Sqrt(max(0, n*n+norm*norm-2*score))
		}
		h := hit{key, score}
		if len(out) < in.Limit {
			heap.Push(&out, h)
		} else if out[0].Score < score || (out[0].Score == score && key < out[0].Key) {
			out[0] = h
			heap.Fix(&out, 0)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	sort.Sort(sort.Reverse(out))
	return e.JSON(http.StatusOK, map[string]any{"items": out})
}
