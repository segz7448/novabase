// Package vector adds similarity search over embeddings stored in records.
//
// Store an embedding as a JSON number array in a normal JSON field, then
// register the field in the _nb_vector_fields collection:
//
//	collection    the collection name
//	field         the JSON field that holds the array
//	dims          required vector length (writes with another length are rejected)
//	metric        cosine (default) | dot | l2
//	encoding      float32 (default) | int8 | int4 | binary
//	embed_from    optional text field to embed automatically on create and update
//	embed_url     optional OpenAI-compatible embeddings endpoint
//	              (OpenAI, Ollama http://localhost:11434/v1/embeddings, LM Studio, ...)
//	embed_model   model name sent to the endpoint
//	embed_key_env optional name of the environment variable that holds the API key
//
// The default float32 index scans raw bytes exactly. Optional compact modes
// scan quantized bytes and rerank a bounded shortlist using the original record
// vectors. Only records allowed by the collection's list rule are returned.
//
//	POST /api/novabase/vector/{collection}/search
//	     {"vector":[...]}  or  {"text":"query"} (needs embed_url)
//	     optional: field, limit (default 10, max 100), min_score, exact
//
// The response items hold the record and its score: cosine and dot are higher
// is better; for l2 the score is the negative distance, and distance is
// returned as well.
package vector

import (
	"bytes"
	"container/heap"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/fieldcrypt"
)

const ConfigCollection = "_nb_vector_fields"
const configReady = "__nbVectorConfigReady"

var safeRe = regexp.MustCompile(`[^a-zA-Z0-9_]`)

type conf struct {
	collection, field, metric, encoding, index string
	dims                                       int
	embedFrom, embedURL, embedModel, keyE      string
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
	app.OnCollectionUpdateExecute().BindFunc(func(e *core.CollectionEvent) error {
		if err := keepAngularSources(e.App, e.Collection); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnCollectionDeleteExecute().BindFunc(func(e *core.CollectionEvent) error {
		if err := refuseAngularSourceEdit(e.App, e.Collection); err != nil {
			return err
		}
		return e.Next()
	})
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		e.App.Store().Remove(configReady)
		if err := e.Next(); err != nil {
			return err
		}
		if err := p.ensureConfig(); err != nil {
			return err
		}
		cs, err := confs(e.App, "")
		if err != nil {
			return err
		}
		for _, c := range cs {
			if err := e.App.RunInTransaction(func(tx core.App) error { return rebuild(tx, c, false) }); err != nil {
				e.App.Logger().Error("vector: failed to open index", "collection", c.collection, "field", c.field, "error", err)
			}
		}
		e.App.Store().Set(configReady, true)
		return nil
	})
	// Config and its replacement index commit together. Queries never see a
	// half-built table or a new encoding pointed at old bytes.
	config := func(update, remove bool) func(*core.RecordEvent) error {
		return func(e *core.RecordEvent) error {
			if e.Record.Collection().Name != ConfigCollection {
				return e.Next()
			}
			current := toConf(e.Record)
			return e.App.RunInTransaction(func(tx core.App) error {
				old := e.App
				e.App = tx
				defer func() { e.App = old }()
				var prior conf
				if update || remove {
					r, err := tx.FindRecordById(ConfigCollection, e.Record.Id)
					if err != nil {
						return err
					}
					prior = toConf(r)
				}
				// Legacy table names use a separator. Refuse ambiguous config pairs
				// rather than overwriting or dropping another vector field's index.
				saved, err := tx.FindAllRecords(ConfigCollection)
				if err != nil {
					return err
				}
				for _, r := range saved {
					if r.Id != e.Record.Id && (strings.EqualFold(table(prior), table(toConf(r))) || strings.EqualFold(table(current), table(toConf(r)))) {
						return errors.New("vector fields resolve to the same index name")
					}
				}
				if err := e.Next(); err != nil {
					return err
				}
				if remove {
					return dropIndex(tx, prior)
				}
				if update && !strings.EqualFold(table(prior), table(current)) {
					if err := dropIndex(tx, prior); err != nil {
						return err
					}
				}

				return rebuild(tx, current, true)
			})
		}
	}
	app.OnRecordCreate().BindFunc(config(false, false))
	app.OnRecordUpdate().BindFunc(config(true, false))
	app.OnRecordDelete().BindFunc(config(false, true))
	app.OnRecordValidate().BindFunc(func(e *core.RecordEvent) error {
		if e.Record.Collection().Name == ConfigCollection || e.App.Store().Get(configReady) == nil {
			return e.Next()
		}
		cs, err := confs(e.App, e.Record.Collection().Name)
		if err != nil {
			return err
		}
		for _, c := range cs {
			if _, err := parse(e.Record.GetString(c.field), c.dims, false); err != nil {
				return fmt.Errorf("%s: %w", c.field, err)
			}
		}
		return e.Next()
	})
	syncRecord := func(remove bool) func(*core.RecordEvent) error {
		return func(e *core.RecordEvent) error {
			if err := e.Next(); err != nil {
				return err
			}
			if e.Record.Collection().Name == ConfigCollection || e.App.Store().Get(configReady) == nil {
				return nil
			}
			cs, err := confs(e.App, e.Record.Collection().Name)
			if err != nil {
				e.App.Logger().Error("vector: failed to load configuration", "error", err)
				return nil
			}
			if len(cs) == 0 {
				return nil
			}
			if err := e.App.RunInTransaction(func(tx core.App) error {
				// Re-read under the same writer lock used for index replacement.
				fresh, err := confs(tx, e.Record.Collection().Name)
				if err != nil {
					return err
				}
				for _, c := range fresh {
					if err := syncOne(tx, c, e.Record.Id); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				e.App.Logger().Error("vector: failed to update index", "collection", e.Record.Collection().Name, "error", err)
			}
			if !remove {
				for _, c := range cs {
					p.maybeEmbed(c, e.Record)
				}
			}
			return nil
		}
	}
	app.OnRecordAfterCreateSuccess().BindFunc(syncRecord(false))
	app.OnRecordAfterUpdateSuccess().BindFunc(syncRecord(false))
	app.OnRecordAfterDeleteSuccess().BindFunc(syncRecord(true))

	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.POST("/api/novabase/vector/{collection}/search", p.search)
		return e.Next()
	})
	return nil
}

func (p *plugin) ensureConfig() error {
	encoding := &core.SelectField{Name: "encoding", MaxSelect: 1, Values: []string{float32Encoding, int8Encoding, int4Encoding, binaryEncoding}}
	index := &core.SelectField{Name: "index", MaxSelect: 1, Values: []string{angularIndex}}
	if existing, err := p.app.FindCollectionByNameOrId(ConfigCollection); err == nil {
		changed := false
		for _, f := range []core.Field{encoding, index} {
			if existing.Fields.GetByName(f.GetName()) == nil {
				existing.Fields.Add(f)
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return p.app.Save(existing)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	c := core.NewBaseCollection(ConfigCollection)
	c.System = true
	c.Fields.Add(
		encoding,
		index,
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
	encoding := r.GetString("encoding")
	if encoding == "" {
		encoding = float32Encoding
	}
	return conf{encoding: encoding, index: r.GetString("index"), collection: r.GetString("collection"), field: r.GetString("field"), dims: r.GetInt("dims"), metric: m,
		embedFrom: r.GetString("embed_from"), embedURL: r.GetString("embed_url"), embedModel: r.GetString("embed_model"), keyE: r.GetString("embed_key_env")}
}

func confs(app core.App, collection string) ([]conf, error) {
	var args []dbx.Expression
	if collection != "" {
		args = append(args, dbx.HashExp{"collection": collection})
	}
	recs, err := app.FindAllRecords(ConfigCollection, args...)
	if err != nil {
		return nil, err
	}
	out := make([]conf, 0, len(recs))
	for _, r := range recs {
		out = append(out, toConf(r))
	}
	return out, nil
}

func table(c conf) string {
	return "`" + tableName(c) + "`"
}

func tableName(c conf) string {
	return "_nbv_" + safeRe.ReplaceAllString(c.collection, "_") + "__" + safeRe.ReplaceAllString(c.field, "_")
}

func dropIndex(app core.App, c conf) error {
	if c.index == angularIndex || app.HasTable(pendingName(c)) {
		for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
			if _, err := app.DB().NewQuery("DROP TRIGGER IF EXISTS " + ident(pendingTrigger(c, op))).Execute(); err != nil {
				return err
			}
		}
		if _, err := app.DB().NewQuery("DROP TABLE IF EXISTS " + pendingTable(c)).Execute(); err != nil {
			return err
		}
	}
	_, err := app.DB().NewQuery("DROP TABLE IF EXISTS " + table(c)).Execute()
	return err
}

func ident(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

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
		if required {
			return nil, errors.New("vector is required")
		}
		return nil, nil
	}
	if dims > 0 && len(arr) != dims {
		return nil, fmt.Errorf("expected %d dimensions, got %d", dims, len(arr))
	}
	out := make([]float32, len(arr))
	for i, v := range arr {
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > math.MaxFloat32 {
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

func storeVector(app core.App, c conf, id, raw string) error {
	v, err := parse(raw, c.dims, false)
	if err != nil || len(v) == 0 {
		_, err := app.DB().NewQuery("DELETE FROM " + table(c) + " WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute()
		return err
	}
	var blob []byte
	var norm, scale, center float64
	cols, values, changes := "id,norm,vec", "{:i},{:n},{:v}", "norm=excluded.norm,vec=excluded.vec"
	if c.encoding == float32Encoding {
		blob, norm = encode(v)
	} else {
		blob, norm, scale, center = encodeCompact(v, c.encoding)
		cols += ",scale"
		values += ",{:s}"
		changes += ",scale=excluded.scale"
		if c.encoding == binaryEncoding {
			cols += ",center"
			values += ",{:c}"
			changes += ",center=excluded.center"
		}
	}
	sig := 0
	if c.index == angularIndex {
		sig, _ = angularSignature(v)
		cols += ",bucket"
		values += ",{:bucket}"
		changes += ",bucket=excluded.bucket"
	}
	_, err = app.DB().NewQuery("INSERT INTO " + table(c) + " (" + cols + ") VALUES (" + values + ") ON CONFLICT(id) DO UPDATE SET " + changes).
		Bind(dbx.Params{"i": id, "n": norm, "v": blob, "s": scale, "c": center, "bucket": sig}).Execute()
	return err
}

func syncOne(app core.App, c conf, id string) error {
	var raw string
	q := "SELECT COALESCE(CAST(" + ident(c.field) + " AS TEXT),'') FROM " + ident(c.collection) + " WHERE id={:id}"
	err := app.DB().NewQuery(q).Bind(dbx.Params{"id": id}).Row(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err = storeVector(app, c, id, raw); err != nil {
		return err
	}
	if c.index == angularIndex {
		_, err = app.DB().NewQuery("DELETE FROM " + pendingTable(c) + " WHERE id={:id}").Bind(dbx.Params{"id": id}).Execute()
		return err
	}
	return nil
}

func rebuild(app core.App, c conf, force bool) error {
	if c.index == angularIndex && (c.metric != "cosine" || c.dims < 32 || c.dims > 8192) {
		return errors.New("angular12 requires cosine vectors between 32 and 8192 dimensions")
	}
	col, err := app.FindCollectionByNameOrId(c.collection)
	if err != nil {
		return err
	}
	if col.IsView() || col.Name != c.collection || col.Fields.GetByName(c.field) == nil {
		return errors.New("vector field must name an existing collection field")
	}
	if !force && app.HasTable(tableName(c)) {
		var installed string
		if err := app.DB().NewQuery(`SELECT coalesce(group_concat(name,','),'') FROM
			(SELECT name FROM pragma_table_info({:t}) WHERE name IN ('scale','center','bucket') ORDER BY name)`).Bind(dbx.Params{"t": tableName(c)}).Row(&installed); err != nil {
			return err
		}
		var expected []string
		if c.index == angularIndex {
			expected = append(expected, "bucket")
		}
		if c.encoding == binaryEncoding {
			expected = append(expected, "center")
		}
		if c.encoding != float32Encoding {
			expected = append(expected, "scale")
		}
		if installed == strings.Join(expected, ",") {
			if c.index != angularIndex {
				return nil
			}
			ready, err := activePending(app, c)
			if err != nil {
				return err
			}
			if ready {
				return drainPending(app, c)
			}
		}
	}
	if err := dropIndex(app, c); err != nil {
		return err
	}
	schema := " (id TEXT PRIMARY KEY, norm REAL NOT NULL, vec BLOB NOT NULL"
	if c.encoding != float32Encoding {
		schema += ", scale REAL NOT NULL"
	}
	if c.encoding == binaryEncoding {
		schema += ", center REAL NOT NULL"
	}
	if c.index == angularIndex {
		schema += ", bucket INTEGER NOT NULL"
	}
	if _, err := app.DB().NewQuery("CREATE TABLE " + table(c) + schema + ")").Execute(); err != nil {
		return err
	}
	if c.index == angularIndex {
		if _, err := app.DB().NewQuery("CREATE INDEX " + ident(tableName(c)+"_angular") + " ON " + table(c) + "(bucket)").Execute(); err != nil {
			return err
		}
	}
	last := ""
	for {
		var rows []struct {
			ID  string `db:"id"`
			Raw string `db:"raw"`
		}
		q := "SELECT id,COALESCE(CAST(" + ident(c.field) + " AS TEXT),'') AS raw FROM " + ident(col.Name) + " WHERE id>{:last} ORDER BY id LIMIT 256"
		if err := app.DB().NewQuery(q).Bind(dbx.Params{"last": last}).All(&rows); err != nil {
			return err
		}
		if len(rows) == 0 {
			if c.index == angularIndex {
				return installPending(app, c)
			}
			return nil
		}
		for _, r := range rows {
			if err := storeVector(app, c, r.ID, r.Raw); err != nil {
				return err
			}
			last = r.ID
		}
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
	protected, err := fieldcrypt.ProtectedFields(p.app, c.collection)
	if err != nil || protected[c.embedFrom] {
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
func (h minHeap) Less(i, j int) bool { return better(h[j], h[i]) }
func (h minHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *minHeap) Push(x any)        { *h = append(*h, x.(hit)) }
func (h *minHeap) Pop() any          { o := *h; n := len(o); x := o[n-1]; *h = o[:n-1]; return x }

func scoreHit(id, metric string, dot, norm, qn float64) (hit, bool) {
	h := hit{id: id}
	switch metric {
	case "dot":
		h.score = dot
	case "l2":
		h.dist = math.Sqrt(max(0, qn*qn+norm*norm-2*dot))
		h.score = -h.dist
	default:
		if norm == 0 || qn == 0 {
			return h, false
		}
		h.score = dot / (norm * qn)
	}
	return h, true
}

func better(a, b hit) bool { return a.score > b.score || (a.score == b.score && a.id < b.id) }

func (p *plugin) top(c conf, q []float32, k int) ([]hit, error) {
	return p.topContext(context.Background(), c, q, k)
}

func (p *plugin) topContext(ctx context.Context, c conf, q []float32, k int) ([]hit, error) {
	if k <= 0 || k > 500 || len(q) != c.dims || (c.index == angularIndex && (len(q) < 32 || len(q) > 8192)) {
		return nil, errors.New("invalid vector or limit")
	}
	var qn, qsum float64
	for _, x := range q {
		v := float64(x)
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return nil, errors.New("invalid vector number")
		}
		qn += v * v
		qsum += v
	}
	qn = math.Sqrt(qn)
	columns := "id,norm,vec"
	size := k
	var lut [][256]float64
	compact := c.encoding != "" && c.encoding != float32Encoding
	if compact {
		columns += ",scale"
		size = max(32, k*4)
		if c.encoding == binaryEncoding {
			size = max(96, k*12)
			columns += ",center"
			lut = binaryLookup(q)
		}
	}
	statement := "SELECT " + columns + " FROM " + table(c)
	if c.index == angularIndex {
		keys := make([]string, 0, angularProbeCount)
		for _, n := range angularProbes(q) {
			keys = append(keys, strconv.Itoa(n))
		}
		statement += " WHERE bucket IN (" + strings.Join(keys, ",") + ") AND NOT EXISTS(SELECT 1 FROM " + pendingTable(c) + ")"
	}
	rows, err := p.app.DB().NewQuery(statement).WithContext(ctx).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	h := make(minHeap, 0, size)
	for rows.Next() {
		var id string
		var norm, scale, center float64
		var blob sql.RawBytes
		if c.encoding == binaryEncoding {
			err = rows.Scan(&id, &norm, &blob, &scale, &center)
		} else if compact {
			err = rows.Scan(&id, &norm, &blob, &scale)
		} else {
			err = rows.Scan(&id, &norm, &blob)
		}
		if err != nil {
			return nil, err
		}
		if len(blob) != compactSize(c.encoding, len(q)) {
			return nil, errors.New("vector index encoding does not match the configured dimensions")
		}
		var dot float64
		if compact {
			dot = compactDot(q, blob, c.encoding, lut)*scale + center*qsum
		} else {
			for i := range q {
				dot += float64(q[i]) * float64(math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:])))
			}
		}
		item, ok := scoreHit(id, c.metric, dot, norm, qn)
		if !ok {
			continue
		}
		if h.Len() < size {
			heap.Push(&h, item)
		} else if better(item, h[0]) {
			h[0] = item
			heap.Fix(&h, 0)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	out := []hit(h)
	if compact && len(out) > 0 {
		out, err = p.rerank(ctx, c, q, qn, out)
		if err != nil {
			return nil, err
		}
	}
	if c.index == angularIndex && len(out) < k {
		return p.scanSource(ctx, c, q, qn, k, "", nil)
	}
	sort.Slice(out, func(i, j int) bool { return better(out[i], out[j]) })
	return out[:min(k, len(out))], nil
}

func (p *plugin) rerank(ctx context.Context, c conf, q []float32, qn float64, candidates []hit) ([]hit, error) {
	ids := make([]string, len(candidates))
	for i, h := range candidates {
		ids[i] = h.id
	}
	data, _ := json.Marshal(ids)
	return p.scanSource(ctx, c, q, qn, 0, string(data), candidates[:0])
}

// scanSource computes exact scores either on the compact shortlist or on
// all original vectors when a caller opts out of approximate selection.
func (p *plugin) scanSource(ctx context.Context, c conf, q []float32, qn float64, k int, ids string, out []hit) ([]hit, error) {
	query := "SELECT id,COALESCE(CAST(" + ident(c.field) + " AS TEXT),'') FROM " + ident(c.collection)
	values := dbx.Params{}
	if ids != "" {
		query += " WHERE id IN (SELECT value FROM json_each({:ids}))"
		values["ids"] = ids
	}
	rows, err := p.app.DB().NewQuery(query).WithContext(ctx).Bind(values).Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var top minHeap
	if k > 0 {
		top = make(minHeap, 0, k)
	}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		v, err := parse(raw, len(q), false)
		if err != nil || len(v) != len(q) {
			continue
		}
		var dot, norm float64
		for i, x := range v {
			dot += float64(x) * float64(q[i])
			norm += float64(x) * float64(x)
		}
		if h, ok := scoreHit(id, c.metric, dot, math.Sqrt(norm), qn); ok {
			if k == 0 {
				out = append(out, h)
			} else if len(top) < k {
				heap.Push(&top, h)
			} else if better(h, top[0]) {
				top[0] = h
				heap.Fix(&top, 0)
			}
		}
	}
	if k > 0 {
		out = []hit(top)
		sort.Slice(out, func(i, j int) bool { return better(out[i], out[j]) })
	}
	return out, rows.Err()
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
		Exact    bool            `json:"exact"`
	}
	if err := e.BindBody(&in); err != nil {
		return e.BadRequestError("Invalid body.", err)
	}
	var c *conf
	cs, err := confs(e.App, col.Name)
	if err != nil {
		return e.InternalServerError("Vector settings unavailable.", err)
	}
	for _, x := range cs {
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
	candidates := limit
	if !e.HasSuperuserAuth() && col.ListRule != nil && *col.ListRule != "" {
		candidates *= 5
	}
	hits, err := p.rankHits(e.Request.Context(), *c, q, candidates, in.Exact)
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
	return e.JSON(http.StatusOK, map[string]any{"metric": c.metric, "field": c.field, "encoding": c.encoding, "index": c.index, "approximate": (c.encoding != float32Encoding || c.index == angularIndex) && !in.Exact, "total": len(items), "items": items})
}

var instances sync.Map // core.App -> *plugin

// Rank returns up to n record ids of the collection ordered by similarity to
// the query vector, or to the embedding of text when vec is nil. field may be
// empty to use the first registered vector field. It does not apply access
// rules, the caller must.
func Rank(app core.App, collection, field string, vec []float32, text string, n int) ([]string, error) {
	ids, _, err := RankContext(context.Background(), app, collection, field, vec, text, n, false)
	return ids, err
}

type RankInfo struct {
	Index       string `json:"index,omitempty"`
	Encoding    string `json:"encoding"`
	Approximate bool   `json:"approximate"`
}

// RankContext is the internal vector leg of hybrid search. The caller still
// applies collection access rules before returning records.
func RankContext(ctx context.Context, app core.App, collection, field string, vec []float32, text string, n int, exact bool) ([]string, RankInfo, error) {
	v, ok := instances.Load(app)
	if !ok {
		return nil, RankInfo{}, errors.New("vector plugin is not registered")
	}
	p := v.(*plugin)
	var c *conf
	cs, err := confs(app, collection)
	if err != nil {
		return nil, RankInfo{}, err
	}
	for _, x := range cs {
		if field == "" || x.field == field {
			x := x
			c = &x
			break
		}
	}
	if c == nil {
		return nil, RankInfo{}, errors.New("no vector field is registered for this collection")
	}
	q := vec
	if q == nil {
		if c.embedURL == "" {
			return nil, RankInfo{}, errors.New("this field has no embed_url, send a vector instead")
		}
		var err error
		if q, err = c.embed(text); err != nil {
			return nil, RankInfo{}, fmt.Errorf("embedding failed: %w", err)
		}
	}
	if len(q) != c.dims {
		return nil, RankInfo{}, fmt.Errorf("vector has %d dimensions, expected %d", len(q), c.dims)
	}
	info := RankInfo{Index: c.index, Encoding: c.encoding, Approximate: !exact && (c.encoding != float32Encoding || c.index == angularIndex)}
	hits, err := p.rankHits(ctx, *c, q, n, exact)
	if err != nil {
		return nil, RankInfo{}, err
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		ids[i] = h.id
	}
	return ids, info, nil
}

func (p *plugin) rankHits(ctx context.Context, c conf, q []float32, n int, exact bool) ([]hit, error) {
	if n < 1 || n > 500 || len(q) != c.dims {
		return nil, errors.New("invalid vector or limit")
	}
	if exact {
		if c.encoding != float32Encoding || c.index == angularIndex {
			var norm float64
			for _, x := range q {
				v := float64(x)
				if math.IsNaN(v) || math.IsInf(v, 0) {
					return nil, errors.New("invalid vector number")
				}
				norm += v * v
			}
			return p.scanSource(ctx, c, q, math.Sqrt(norm), n, "", nil)
		}
	}
	return p.topContext(ctx, c, q, n)
}
