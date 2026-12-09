// Package vector adds similarity search over embeddings stored in records.
//
// Store an embedding as a JSON number array in a normal JSON field, then
// register the field in the _nb_vector_fields collection:
//
//	collection    the collection name
//	field         the JSON field that holds the array
//	dims          required vector length (writes with another length are rejected)
//	metric        cosine (default) | dot | l2
//	embed_from    optional text field to embed automatically on create and update
//	embed_url     optional OpenAI-compatible embeddings endpoint
//	              (OpenAI, Ollama http://localhost:11434/v1/embeddings, LM Studio, ...)
//	embed_model   model name sent to the endpoint
//	embed_key_env optional name of the environment variable that holds the API key
//
// Vectors are mirrored into a compact float32 side table, so a search is one
// linear scan over raw bytes with no JSON parsing (brute force, exact). That is
// fast for hundreds of thousands of vectors and needs no extra service. The
// collection's listRule is applied to every hit, and hidden fields stay hidden.
//
//	POST /api/novabase/vector/{collection}/search
//	     {"vector":[...]}  or  {"text":"query"} (needs embed_url)
//	     optional: field, limit (default 10, max 100), min_score
//
// The response items hold the record and its score: cosine and dot are higher
// is better; for l2 the score is the negative distance, and distance is
// returned as well.
package vector

import (
	"bytes"
	"container/heap"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sync"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const ConfigCollection = "_nb_vector_fields"

var safeRe = regexp.MustCompile(`[^a-zA-Z0-9_]`)

type conf struct {
	collection, field, metric             string
	dims                                  int
	embedFrom, embedURL, embedModel, keyE string
}

type plugin struct{ app core.App }

// MustRegister registers the plugin and panics on error.
func MustRegister(app core.App) {
	if err := Register(app); err != nil {
		panic(err)
	}
}

// Register registers the vector search plugin.
func Register(app core.App) error {
	p := &plugin{app: app}
	instances.Store(app, p)
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		if err := p.ensureConfig(); err != nil {
			return err
		}
		for _, c := range p.confs("") {
			p.rebuildIfNeeded(c)
		}
		return nil
	})

	// a new or changed config builds its index
	cfgChanged := func(e *core.RecordEvent) error {
		err := e.Next()
		if e.Record.Collection().Name == ConfigCollection && err == nil {
			c := toConf(e.Record)
			p.dropTable(c)
			p.rebuildIfNeeded(c)
		}
		return err
	}
	app.OnRecordAfterCreateSuccess().BindFunc(cfgChanged)
	app.OnRecordAfterUpdateSuccess().BindFunc(cfgChanged)

	app.OnRecordValidate().BindFunc(func(e *core.RecordEvent) error {
		for _, c := range p.confs(e.Record.Collection().Name) {
			if _, err := parse(e.Record.GetString(c.field), c.dims, false); err != nil {
				return fmt.Errorf("%s: %w", c.field, err)
			}
		}
		return e.Next()
	})

	after := func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		for _, c := range p.confs(e.Record.Collection().Name) {
			p.upsert(c, e.Record)
			p.maybeEmbed(c, e.Record)
		}
		return nil
	}
	app.OnRecordAfterCreateSuccess().BindFunc(after)
	app.OnRecordAfterUpdateSuccess().BindFunc(after)
	app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		for _, c := range p.confs(e.Record.Collection().Name) {
			p.app.DB().NewQuery("DELETE FROM " + table(c) + " WHERE id={:i}").Bind(dbx.Params{"i": e.Record.Id}).Execute()
		}
		return nil
	})

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/vector/{collection}/search", p.search)
		return e.Next()
	})
	return nil
}

func (p *plugin) ensureConfig() error {
	if _, err := p.app.FindCollectionByNameOrId(ConfigCollection); err == nil {
		return nil
	}
	c := core.NewBaseCollection(ConfigCollection)
	c.System = true
	c.Fields.Add(
		&core.TextField{Name: "collection", Required: true},
		&core.TextField{Name: "field", Required: true},
		&core.NumberField{Name: "dims", Required: true, OnlyInt: true, Min: floatPtr(1), Max: floatPtr(8192)},
		&core.SelectField{Name: "metric", MaxSelect: 1, Values: []string{"cosine", "dot", "l2"}},
		&core.TextField{Name: "embed_from"},
		&core.TextField{Name: "embed_url"},
		&core.TextField{Name: "embed_model"},
		&core.TextField{Name: "embed_key_env"},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	c.AddIndex("idx_nb_vec_cf", true, "collection, field", "")
	return p.app.Save(c)
}

func floatPtr(f float64) *float64 { return &f }

func toConf(r *core.Record) conf {
	m := r.GetString("metric")
	if m == "" {
		m = "cosine"
	}
	return conf{collection: r.GetString("collection"), field: r.GetString("field"), dims: r.GetInt("dims"), metric: m,
		embedFrom: r.GetString("embed_from"), embedURL: r.GetString("embed_url"), embedModel: r.GetString("embed_model"), keyE: r.GetString("embed_key_env")}
}

func (p *plugin) confs(collection string) []conf {
	recs, err := p.app.FindAllRecords(ConfigCollection)
	if err != nil {
		return nil
	}
	var out []conf
	for _, r := range recs {
		c := toConf(r)
		if collection == "" || c.collection == collection {
			out = append(out, c)
		}
	}
	return out
}

func table(c conf) string {
	return "`_nbv_" + safeRe.ReplaceAllString(c.collection, "_") + "__" + safeRe.ReplaceAllString(c.field, "_") + "`"
}

func (p *plugin) dropTable(c conf) {
	p.app.DB().NewQuery("DROP TABLE IF EXISTS " + table(c)).Execute()
}

func (p *plugin) ensureTable(c conf) {
	p.app.DB().NewQuery("CREATE TABLE IF NOT EXISTS " + table(c) + " (id TEXT PRIMARY KEY, norm REAL NOT NULL, vec BLOB NOT NULL)").Execute()
}

// parse reads a JSON number array. Empty input is allowed unless required.
func parse(raw string, dims int, required bool) ([]float32, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == `""` {
		if required {
			return nil, errors.New("vector is required")
		}
		return nil, nil
	}
	var arr []float64
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return nil, errors.New("must be a JSON array of numbers")
	}
	if len(arr) == 0 {
		return nil, nil
	}
	if dims > 0 && len(arr) != dims {
		return nil, fmt.Errorf("expected %d dimensions, got %d", dims, len(arr))
	}
	out := make([]float32, len(arr))
	for i, v := range arr {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("contains an invalid number")
		}
		out[i] = float32(v)
	}
	return out, nil
}

func encode(v []float32) ([]byte, float64) {
	b := make([]byte, 4*len(v))
	var s float64
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(x))
		s += float64(x) * float64(x)
	}
	return b, math.Sqrt(s)
}

func (p *plugin) upsert(c conf, r *core.Record) {
	p.ensureTable(c)
	v, err := parse(r.GetString(c.field), c.dims, false)
	if err != nil || v == nil {
		p.app.DB().NewQuery("DELETE FROM " + table(c) + " WHERE id={:i}").Bind(dbx.Params{"i": r.Id}).Execute()
		return
	}
	b, n := encode(v)
	p.app.DB().NewQuery("INSERT INTO " + table(c) + " (id, norm, vec) VALUES ({:i},{:n},{:v}) ON CONFLICT(id) DO UPDATE SET norm=excluded.norm, vec=excluded.vec").
		Bind(dbx.Params{"i": r.Id, "n": n, "v": b}).Execute()
}

func (p *plugin) rebuildIfNeeded(c conf) {
	col, err := p.app.FindCachedCollectionByNameOrId(c.collection)
	if err != nil {
		return
	}
	p.ensureTable(c)
	var have int
	p.app.DB().NewQuery("SELECT COUNT(*) FROM " + table(c)).Row(&have)
	if have > 0 {
		return
	}
	offset := 0
	for {
		recs, err := p.app.FindRecordsByFilter(col, "1=1", "created", 500, offset)
		if err != nil || len(recs) == 0 {
			return
		}
		for _, r := range recs {
			p.upsert(c, r)
		}
		offset += len(recs)
	}
}

// ---- embeddings ----

func (c conf) embed(text string) ([]float32, error) {
	body, _ := json.Marshal(map[string]any{"model": c.embedModel, "input": text})
	req, err := http.NewRequest("POST", c.embedURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.keyE != "" {
		if k := os.Getenv(c.keyE); k != "" {
			req.Header.Set("Authorization", "Bearer "+k)
		}
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("embeddings endpoint returned %d: %.200s", resp.StatusCode, string(b))
	}
	var out struct {
		Data []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &out); err != nil || len(out.Data) == 0 {
		return nil, errors.New("unexpected embeddings response")
	}
	v := out.Data[0].Embedding
	if c.dims > 0 && len(v) != c.dims {
		return nil, fmt.Errorf("embedding has %d dimensions, config expects %d", len(v), c.dims)
	}
	return v, nil
}

func (p *plugin) maybeEmbed(c conf, r *core.Record) {
	if c.embedFrom == "" || c.embedURL == "" {
		return
	}
	text := r.GetString(c.embedFrom)
	if strings.TrimSpace(text) == "" {
		return
	}
	hasVec, _ := parse(r.GetString(c.field), c.dims, false)
	if hasVec != nil {
		if o := r.Original(); o == nil || o.GetString(c.embedFrom) == text {
			return
		}
		// source text changed on update: recompute (unless the caller also set a new vector)
		if o := r.Original(); o != nil && o.GetString(c.field) != r.GetString(c.field) {
			return
		}
	}
	id, col := r.Id, r.Collection().Name
	go func() {
		v, err := c.embed(text)
		if err != nil {
			p.app.Logger().Error("vector: embedding failed", "collection", col, "record", id, "error", err.Error())
			return
		}
		fresh, err := p.app.FindRecordById(col, id)
		if err != nil || fresh.GetString(c.embedFrom) != text {
			return
		}
		fresh.Set(c.field, v)
		if err := p.app.Save(fresh); err != nil {
			p.app.Logger().Error("vector: saving embedding failed", "record", id, "error", err.Error())
		}
	}()
}

// ---- search ----

type hit struct {
	id    string
	score float64
	dist  float64
}
type minHeap []hit

func (h minHeap) Len() int           { return len(h) }
func (h minHeap) Less(i, j int) bool { return h[i].score < h[j].score }
func (h minHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *minHeap) Push(x any)        { *h = append(*h, x.(hit)) }
func (h *minHeap) Pop() any          { o := *h; n := len(o); x := o[n-1]; *h = o[:n-1]; return x }

func (p *plugin) top(c conf, q []float32, k int) ([]hit, error) {
	qn := 0.0
	for _, x := range q {
		qn += float64(x) * float64(x)
	}
	qn = math.Sqrt(qn)
	rows, err := p.app.DB().NewQuery("SELECT id, norm, vec FROM " + table(c)).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h := &minHeap{}
	for rows.Next() {
		var id string
		var norm float64
		var blob []byte
		if err := rows.Scan(&id, &norm, &blob); err != nil {
			return nil, err
		}
		if len(blob) != 4*len(q) {
			continue
		}
		var dot float64
		for i := range q {
			dot += float64(q[i]) * float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:])))
		}
		var hi hit
		switch c.metric {
		case "dot":
			hi = hit{id: id, score: dot}
		case "l2":
			d2 := qn*qn + norm*norm - 2*dot
			if d2 < 0 {
				d2 = 0
			}
			d := math.Sqrt(d2)
			hi = hit{id: id, score: -d, dist: d}
		default:
			if norm == 0 || qn == 0 {
				continue
			}
			hi = hit{id: id, score: dot / (norm * qn)}
		}
		if h.Len() < k {
			heap.Push(h, hi)
		} else if hi.score > (*h)[0].score {
			(*h)[0] = hi
			heap.Fix(h, 0)
		}
	}
	out := []hit(*h)
	sort.Slice(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out, nil
}

func (p *plugin) search(e *core.RequestEvent) error {
	col, err := e.App.FindCachedCollectionByNameOrId(e.Request.PathValue("collection"))
	if err != nil || col.IsView() {
		return e.NotFoundError("Missing collection.", err)
	}
	if col.ListRule == nil && !e.HasSuperuserAuth() {
		return e.ForbiddenError("Only superusers can search this collection.", nil)
	}
	var in struct {
		Field    string          `json:"field"`
		Vector   json.RawMessage `json:"vector"`
		Text     string          `json:"text"`
		Limit    int             `json:"limit"`
		MinScore *float64        `json:"min_score"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	var c *conf
	for _, x := range p.confs(col.Name) {
		if in.Field == "" || x.field == in.Field {
			x := x
			c = &x
			break
		}
	}
	if c == nil {
		return e.BadRequestError("No vector field is registered for this collection.", nil)
	}
	var q []float32
	if len(in.Vector) > 0 {
		q, err = parse(string(in.Vector), c.dims, true)
		if err != nil {
			return e.BadRequestError("vector: "+err.Error(), nil)
		}
	} else if in.Text != "" {
		if c.embedURL == "" {
			return e.BadRequestError("This field has no embed_url, send a vector instead.", nil)
		}
		if q, err = c.embed(in.Text); err != nil {
			return e.JSON(http.StatusBadGateway, map[string]any{"status": 502, "message": "Embedding failed: " + err.Error(), "data": map[string]any{}})
		}
	} else {
		return e.BadRequestError("Send a vector or text.", nil)
	}
	limit := in.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	p.ensureTable(*c)
	// over-fetch so listRule filtering can still fill the page
	hits, err := p.top(*c, q, limit*5)
	if err != nil {
		return e.InternalServerError("", err)
	}
	info, err := e.RequestInfo()
	if err != nil {
		return e.InternalServerError("", err)
	}
	superuser := e.HasSuperuserAuth()
	var kept []*core.Record
	var items []map[string]any
	for _, h := range hits {
		if len(items) >= limit {
			break
		}
		if in.MinScore != nil && h.score < *in.MinScore {
			break
		}
		rec, err := e.App.FindRecordById(col, h.id)
		if err != nil {
			continue
		}
		if !superuser {
			if ok, _ := e.App.CanAccessRecord(rec, info, col.ListRule); !ok {
				continue
			}
		}
		kept = append(kept, rec)
		it := map[string]any{"score": h.score}
		if c.metric == "l2" {
			it["distance"] = h.dist
		}
		items = append(items, it)
	}
	if err := apis.EnrichRecords(e, kept); err != nil {
		return e.InternalServerError("", err)
	}
	for i, r := range kept {
		items[i]["record"] = r
	}
	if items == nil {
		items = []map[string]any{}
	}
	return e.JSON(http.StatusOK, map[string]any{"metric": c.metric, "field": c.field, "total": len(items), "items": items})
}

var instances sync.Map // core.App -> *plugin

// Rank returns up to n record ids of the collection ordered by similarity to
// the query vector, or to the embedding of text when vec is nil. field may be
// empty to use the first registered vector field. It does not apply access
// rules, the caller must.
func Rank(app core.App, collection, field string, vec []float32, text string, n int) ([]string, error) {
	v, ok := instances.Load(app)
	if !ok {
		return nil, errors.New("vector plugin is not registered")
	}
	p := v.(*plugin)
	var c *conf
	for _, x := range p.confs(collection) {
		if field == "" || x.field == field {
			x := x
			c = &x
			break
		}
	}
	if c == nil {
		return nil, errors.New("no vector field is registered for this collection")
	}
	q := vec
	if q == nil {
		if c.embedURL == "" {
			return nil, errors.New("this field has no embed_url, send a vector instead")
		}
		var err error
		if q, err = c.embed(text); err != nil {
			return nil, fmt.Errorf("embedding failed: %w", err)
		}
	}
	if len(q) != c.dims {
		return nil, fmt.Errorf("vector has %d dimensions, expected %d", len(q), c.dims)
	}
	p.ensureTable(*c)
	hits, err := p.top(*c, q, n)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.id
	}
	return ids, nil
}
