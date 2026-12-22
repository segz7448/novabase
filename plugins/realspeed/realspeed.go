// Package realspeed collects only aggregate browser performance histograms.
// Nothing shipped by NovaBase enables collection until a superuser opts in
// for a named stream and an operator loads the first-party browser module.
package realspeed

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

const (
	Base       = "/api/novabase/real-speed"
	keepDays   = 30
	maxStreams = 32
)

var slug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)

type metricSpec struct {
	slug    string
	good    int
	buckets []int
}

// Bucket boundaries include each metric's "good" threshold. CLS is encoded
// as thousandths; all other values are milliseconds. We never store samples.
var metrics = []metricSpec{
	{"ttfb", 800, []int{0, 50, 100, 200, 300, 400, 600, 800, 1000, 1200, 1800, 3000, 5000, 10000, 30000, 120000}},
	{"lcp", 2500, []int{0, 100, 200, 400, 800, 1200, 1600, 2000, 2500, 3000, 4000, 5000, 7000, 10000, 30000, 120000}},
	{"inp", 200, []int{0, 16, 32, 48, 64, 100, 150, 200, 250, 350, 500, 750, 1000, 2000, 5000, 120000}},
	{"cls", 100, []int{0, 5, 10, 25, 50, 75, 100, 125, 175, 250, 400, 600, 1000, 2000, 5000, 20000}},
}

type stream struct {
	Name    string `db:"name" json:"name"`
	Enabled bool   `db:"enabled" json:"enabled"`
}

func Register(app core.App) {
	app.OnBootstrap().BindFunc(func(e *core.BootstrapEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		_, err := app.DB().NewQuery(`CREATE TABLE IF NOT EXISTS _nb_realspeed_streams (
			name TEXT PRIMARY KEY, enabled INTEGER NOT NULL);
			CREATE TABLE IF NOT EXISTS _nb_realspeed_histograms (
			stream TEXT NOT NULL, day INTEGER NOT NULL, metric TEXT NOT NULL, bucket INTEGER NOT NULL, n INTEGER NOT NULL,
			PRIMARY KEY(stream,day,metric,bucket)) WITHOUT ROWID;
			CREATE INDEX IF NOT EXISTS _nb_realspeed_by_day ON _nb_realspeed_histograms(day);`).Execute()
		return err
	})
	limiter := &budget{tokens: 120}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		// The normal activity log can contain request IPs and user-agent.
		// Exclude this collector only; never weaken IP firewall or other hooks.
		e.Router.POST(Base+"/collect", collectHTTP(limiter)).Unbind(apis.DefaultActivityLoggerMiddlewareId, "novabaseRequestTrace")
		admin := apis.RequireSuperuserAuth()
		e.Router.GET(Base+"/streams", listHTTP).Bind(admin)
		e.Router.PUT(Base+"/streams", putHTTP).Bind(admin, apis.BodyLimit(1024))
		e.Router.DELETE(Base+"/streams/{name}", deleteHTTP).Bind(admin)
		e.Router.GET(Base+"/summary", summaryHTTP).Bind(admin)
		return e.Next()
	})
	app.Store().Set("realspeed.quiet.retention", core.QuietDataCron(app, false, "novabase-real-speed-retention", "17 * * * *", `SELECT EXISTS(SELECT 1 FROM _nb_realspeed_histograms)`, func() {
		if err := prune(app, time.Now()); err != nil {
			app.Logger().Warn("Could not trim real-user speed aggregates", "error", err)
		}
	}))
}

func readJSON(r io.Reader, target any) bool {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	return d.Decode(target) == nil && d.Decode(new(any)) == io.EOF
}

func listHTTP(e *core.RequestEvent) error {
	rows := []stream{}
	if err := e.App.DB().NewQuery(`SELECT name,enabled FROM _nb_realspeed_streams ORDER BY name`).All(&rows); err != nil {
		return e.InternalServerError("Could not list real-user speed streams.", nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": rows})
}

func putHTTP(e *core.RequestEvent) error {
	var in stream
	if !readJSON(e.Request.Body, &in) || !slug.MatchString(in.Name) {
		return e.BadRequestError("Use 1–40 lowercase letters, digits or hyphens, starting with a letter.", nil)
	}
	res, err := e.App.DB().NewQuery(`INSERT INTO _nb_realspeed_streams(name,enabled) SELECT {:name},{:enabled}
		WHERE EXISTS(SELECT 1 FROM _nb_realspeed_streams WHERE name={:name}) OR
		(SELECT count(*) FROM _nb_realspeed_streams)<{:max}
		ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`).Bind(dbx.Params{"name": in.Name, "enabled": in.Enabled, "max": maxStreams}).Execute()
	if err != nil {
		return e.InternalServerError("Could not update the stream.", nil)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return e.BadRequestError("At most 32 streams are supported.", nil)
	}
	return e.JSON(http.StatusOK, in)
}

func deleteHTTP(e *core.RequestEvent) error {
	p := dbx.Params{"stream": e.Request.PathValue("name")}
	err := e.App.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM _nb_realspeed_streams WHERE name={:stream}`).Bind(p).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`DELETE FROM _nb_realspeed_histograms WHERE stream={:stream}`).Bind(p).Execute()
		return err
	})
	if err != nil {
		return e.InternalServerError("Could not delete the stream.", nil)
	}
	return e.NoContent(http.StatusNoContent)
}

type budget struct {
	mu     sync.Mutex
	last   time.Time
	tokens float64
}

func (b *budget) take(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.last.IsZero() {
		b.tokens = min(120, b.tokens+max(0, now.Sub(b.last).Seconds())*60)
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func isSameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" ||
			u.RawQuery != "" || u.Fragment != "" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
		// When a TLS connection is visible require the HTTPS origin. Direct
		// HTTP may be behind a same-host TLS-terminating reverse proxy.
		if r.TLS != nil && u.Scheme != "https" {
			return false
		}
	}
	return true
}

type sample struct {
	Stream string `json:"stream"`
	TTFB   *int   `json:"ttfb"`
	LCP    *int   `json:"lcp"`
	INP    *int   `json:"inp"`
	CLS    *int   `json:"cls"`
}

func collectHTTP(limiter *budget) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		r := e.Request
		e.Response.Header().Set("Cache-Control", "no-store")
		if !isSameOrigin(r) {
			return e.NoContent(http.StatusForbidden)
		}
		content, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || content != "application/json" || r.URL.RawQuery != "" {
			return e.NoContent(http.StatusBadRequest)
		}
		if r.Header.Get("DNT") == "1" || r.Header.Get("Sec-GPC") == "1" {
			return e.NoContent(http.StatusNoContent)
		}
		if r.ContentLength > 512 {
			return e.NoContent(http.StatusRequestEntityTooLarge)
		}
		now := time.Now()
		if !limiter.take(now) {
			return e.NoContent(http.StatusTooManyRequests)
		}
		var in sample
		if !readJSON(http.MaxBytesReader(e.Response, r.Body, 512), &in) || !slug.MatchString(in.Stream) {
			return e.NoContent(http.StatusBadRequest)
		}
		p := dbx.Params{"stream": in.Stream, "day": dayOf(now)}
		var args []string
		for i, value := range []*int{in.TTFB, in.LCP, in.INP, in.CLS} {
			if value == nil {
				continue
			}
			spec := metrics[i]
			idx, _ := slices.BinarySearch(spec.buckets, *value)
			if *value < 0 || idx == len(spec.buckets) {
				return e.NoContent(http.StatusBadRequest)
			}
			n := strconv.Itoa(i)
			p["metric"+n] = spec.slug
			p["bucket"+n] = spec.buckets[idx]
			args = append(args, "({:metric"+n+"},{:bucket"+n+"})")
		}
		if len(args) == 0 {
			return e.NoContent(http.StatusBadRequest)
		}
		_, err = e.App.DB().NewQuery(`WITH incoming(metric,bucket) AS (VALUES ` + strings.Join(args, ",") + `)
			INSERT INTO _nb_realspeed_histograms(stream,day,metric,bucket,n)
			SELECT streams.name,{:day},incoming.metric,incoming.bucket,1 FROM _nb_realspeed_streams streams
			CROSS JOIN incoming WHERE streams.name={:stream} AND streams.enabled=1
			ON CONFLICT(stream,day,metric,bucket) DO UPDATE SET n=MIN(n+1,1000000000)`).Bind(p).Execute()
		if err != nil {
			return e.NoContent(http.StatusServiceUnavailable)
		}
		if wake, ok := e.App.Store().Get("realspeed.quiet.retention").(func()); ok {
			wake()
		}
		return e.NoContent(http.StatusNoContent)
	}
}

func dayOf(t time.Time) int64 { return t.Unix() / 86400 }

func prune(app core.App, now time.Time) error {
	_, err := app.DB().NewQuery(`DELETE FROM _nb_realspeed_histograms WHERE day<{:oldest}`).Bind(dbx.Params{"oldest": dayOf(now) - keepDays + 1}).Execute()
	return err
}

type histogram struct {
	Day    int64  `db:"day"`
	Metric string `db:"metric"`
	Bucket int    `db:"bucket"`
	Count  int64  `db:"n"`
}

type summary struct {
	Metric  string   `json:"metric"`
	Samples int64    `json:"samples"`
	P75     *int     `json:"p75"`
	GoodPct *float64 `json:"goodPct"`
}

func summarize(spec metricSpec, bins map[int]int64) summary {
	out := summary{Metric: spec.slug}
	var good int64
	for upper, n := range bins {
		out.Samples += n
		if upper <= spec.good {
			good += n
		}
	}
	if out.Samples == 0 {
		return out
	}
	goodPct := float64(good) * 100 / float64(out.Samples)
	out.GoodPct = &goodPct
	rank := (3*out.Samples + 3) / 4
	var cum int64
	for _, upper := range spec.buckets {
		cum += bins[upper]
		if cum >= rank {
			out.P75 = &upper
			break
		}
	}
	return out
}

func summaryHTTP(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	name := q.Get("stream")
	days := 7
	if q.Has("days") {
		days, _ = strconv.Atoi(q.Get("days"))
	}
	if (name != "" && !slug.MatchString(name)) || days < 1 || days > keepDays {
		return e.BadRequestError("Choose a stream and a range from 1 to 30 days.", nil)
	}
	end := dayOf(time.Now())
	start := end - int64(days) + 1
	p := dbx.Params{"start": start, "end": end}
	filter := ""
	if name != "" {
		filter = " AND stream={:stream}"
		p["stream"] = name
	}
	var rows []histogram
	if err := e.App.DB().NewQuery(`SELECT day,metric,bucket,SUM(n) AS n FROM _nb_realspeed_histograms
		WHERE day BETWEEN {:start} AND {:end}` + filter + ` GROUP BY day,metric,bucket`).Bind(p).All(&rows); err != nil {
		return e.InternalServerError("Could not read real-user speed data.", nil)
	}
	total := map[string]map[int]int64{}
	byDay := map[int64]map[string]map[int]int64{}
	add := func(dst map[string]map[int]int64, m histogram) {
		if dst[m.Metric] == nil {
			dst[m.Metric] = map[int]int64{}
		}
		dst[m.Metric][m.Bucket] += m.Count
	}
	for _, m := range rows {
		add(total, m)
		if byDay[m.Day] == nil {
			byDay[m.Day] = map[string]map[int]int64{}
		}
		add(byDay[m.Day], m)
	}
	summaries := make([]summary, 0, len(metrics))
	for _, spec := range metrics {
		summaries = append(summaries, summarize(spec, total[spec.slug]))
	}
	type point struct {
		Day     string    `json:"day"`
		Metrics []summary `json:"metrics"`
	}
	trend := make([]point, 0, days)
	for d := start; d <= end; d++ {
		x := point{Day: time.Unix(d*86400, 0).UTC().Format(time.DateOnly)}
		for _, spec := range metrics {
			x.Metrics = append(x.Metrics, summarize(spec, byDay[d][spec.slug]))
		}
		trend = append(trend, x)
	}
	// Preserve the fixed display order in both rollups.
	return e.JSON(http.StatusOK, map[string]any{"metrics": summaries, "trend": trend})
}
