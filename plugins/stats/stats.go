// Package stats serves the numbers behind the NovaBase dashboard.
//
//	GET /api/novabase/stats?hours=24     superuser only
//
// It returns hourly request buckets (count, errors, average and p95 latency)
// from the request logs, the database and WAL size on disk, and the row count
// of every non-system collection. Everything is read from local SQLite.
package stats

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
)

type bucket struct {
	Time     string  `json:"time"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	AvgMs    float64 `json:"avgMs"`
	P95Ms    float64 `json:"p95Ms"`
}

// MustRegister registers the plugin.
func MustRegister(app core.App) {
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		e.Router.GET("/api/novabase/stats", func(re *core.RequestEvent) error { return handle(app, re) }).Bind(apis.RequireSuperuserAuth())
		e.Router.GET("/api/novabase/features", func(re *core.RequestEvent) error { return handleFeatures(app, re) }).Bind(apis.RequireSuperuserAuth())
		return e.Next()
	})
}

func fileSize(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return st.Size()
}

func handle(app core.App, e *core.RequestEvent) error {
	hours, _ := strconv.Atoi(e.Request.URL.Query().Get("hours"))
	if hours < 1 {
		hours = 24
	}
	if hours > 24*30 {
		hours = 24 * 30
	}
	now := time.Now().UTC()
	start := now.Add(-time.Duration(hours) * time.Hour).Truncate(time.Hour)

	type row struct {
		Created string  `db:"created"`
		Status  float64 `db:"status"`
		Exec    float64 `db:"exec"`
	}
	var rows []row
	err := app.AuxDB().NewQuery(`
		SELECT created, COALESCE(json_extract(data,'$.status'),0) AS status, COALESCE(json_extract(data,'$.execTime'),0) AS exec
		FROM _logs
		WHERE created >= {:from} AND json_extract(data,'$.type')='request'
		LIMIT 500000`).Bind(dbx.Params{"from": start.Format("2006-01-02 15:04:05.000Z")}).All(&rows)
	if err != nil {
		return e.InternalServerError("", err)
	}

	byHour := map[string][]row{}
	for _, r := range rows {
		t, err := time.Parse("2006-01-02 15:04:05.000Z", r.Created)
		if err != nil {
			continue
		}
		k := t.UTC().Truncate(time.Hour).Format(time.RFC3339)
		byHour[k] = append(byHour[k], r)
	}
	buckets := make([]bucket, 0, hours+1)
	var total, errs int
	for t := start; !t.After(now); t = t.Add(time.Hour) {
		k := t.Format(time.RFC3339)
		b := bucket{Time: k}
		rs := byHour[k]
		if len(rs) > 0 {
			lat := make([]float64, 0, len(rs))
			var sum float64
			for _, r := range rs {
				b.Requests++
				if r.Status >= 500 {
					b.Errors++
				}
				lat = append(lat, r.Exec)
				sum += r.Exec
			}
			sort.Float64s(lat)
			b.AvgMs = round1(sum / float64(len(lat)))
			b.P95Ms = round1(lat[int(float64(len(lat)-1)*0.95)])
		}
		total += b.Requests
		errs += b.Errors
		buckets = append(buckets, b)
	}

	dir := app.DataDir()
	db := map[string]int64{
		"data":    fileSize(filepath.Join(dir, "data.db")),
		"dataWal": fileSize(filepath.Join(dir, "data.db-wal")),
		"logs":    fileSize(filepath.Join(dir, "auxiliary.db")),
		"logsWal": fileSize(filepath.Join(dir, "auxiliary.db-wal")),
	}

	type cnt struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Rows int64  `json:"rows"`
	}
	cols, err := app.FindAllCollections()
	if err != nil {
		return e.InternalServerError("", err)
	}
	counts := []cnt{}
	var totalRows int64
	for _, c := range cols {
		if c.IsView() {
			continue
		}
		var n int64
		if err := app.DB().NewQuery("SELECT COUNT(*) FROM {{" + c.Name + "}}").Row(&n); err != nil {
			continue
		}
		counts = append(counts, cnt{c.Name, c.Type, n})
		if len(c.Name) == 0 || c.Name[0] != '_' {
			totalRows += n
		}
	}
	sort.Slice(counts, func(i, j int) bool { return counts[i].Rows > counts[j].Rows })

	errRate := 0.0
	if total > 0 {
		errRate = round1(float64(errs) * 100 / float64(total))
	}
	return e.JSON(http.StatusOK, map[string]any{
		"hours":       hours,
		"buckets":     buckets,
		"totals":      map[string]any{"requests": total, "errors": errs, "errorRatePct": errRate, "rows": totalRows},
		"db":          db,
		"collections": counts,
	})
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }
