// Package feeds builds ranked, per-user feeds from your own collections.
//
// A feed is a record in _nb_feeds (superuser managed) with a JSON "config":
//
//	{
//	  "sources":  [{"collection":"posts","filter":"published = true","limit":200}],
//	  "filters":  {"exclude_seen":true,"max_age_hours":168,"exclude_owner_field":"author",
//	               "mute_author_field":"author","mute_text_fields":["title","body"]},
//	  "scorers":  {"recency":{"field":"created","half_life_hours":24,"weight":1},
//	               "engagement":{"weights":{"like":3,"share":5,"view":0.1},"weight":1},
//	               "field":{"name":"boost","weight":0.5}},
//	  "diversity":{"author_field":"author","max_per_author":2},
//	  "mark_seen":true
//	}
//
// Pipeline: candidates from every source, filters (seen, age, own items, muted
// authors, muted words), scorers added together, diversity cap, top N.
//
//	GET  /api/novabase/feeds/{name}/items?limit=20     signed-in user (superusers may add &user=ID)
//	POST /api/novabase/feeds/{name}/events             {"item":"posts:ID","type":"like"}
//	GET  /api/novabase/feed/mutes                      the caller's mutes
//	POST /api/novabase/feed/mutes                      {"kind":"author|term","value":"..."}
//	DELETE /api/novabase/feed/mutes/{id}
//
// Items are named "collection:id". Scores come back with a per-scorer
// breakdown so a feed can be tuned. Engagement counts every event type
// weighted per item, across all users.
package feeds

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const (
	FeedsCollection  = "_nb_feeds"
	SeenCollection   = "_nb_feed_seen"
	EventsCollection = "_nb_feed_events"
	MutesCollection  = "_nb_feed_mutes"
)

type Config struct {
	Sources []struct {
		Collection string `json:"collection"`
		Filter     string `json:"filter"`
		Limit      int    `json:"limit"`
	} `json:"sources"`
	Filters struct {
		ExcludeSeen       bool     `json:"exclude_seen"`
		MaxAgeHours       float64  `json:"max_age_hours"`
		ExcludeOwnerField string   `json:"exclude_owner_field"`
		MuteAuthorField   string   `json:"mute_author_field"`
		MuteTextFields    []string `json:"mute_text_fields"`
	} `json:"filters"`
	Scorers struct {
		Recency *struct {
			Field         string  `json:"field"`
			HalfLifeHours float64 `json:"half_life_hours"`
			Weight        float64 `json:"weight"`
		} `json:"recency"`
		Engagement *struct {
			Weights map[string]float64 `json:"weights"`
			Weight  float64            `json:"weight"`
		} `json:"engagement"`
		Field *struct {
			Name   string  `json:"name"`
			Weight float64 `json:"weight"`
		} `json:"field"`
	} `json:"scorers"`
	Diversity struct {
		AuthorField  string `json:"author_field"`
		MaxPerAuthor int    `json:"max_per_author"`
	} `json:"diversity"`
	MarkSeen bool `json:"mark_seen"`
}

type plugin struct{ app core.App }

// MustRegister registers the plugin.
func MustRegister(app core.App) {
	p := &plugin{app: app}
	app.OnServe().BindFunc(func(e *core.ServeEvent) error {
		if err := p.ensure(); err != nil {
			return err
		}
		e.Router.GET("/api/novabase/feeds/{name}/items", p.items)
		e.Router.POST("/api/novabase/feeds/{name}/events", p.event)
		e.Router.GET("/api/novabase/feed/mutes", p.listMutes)
		e.Router.POST("/api/novabase/feed/mutes", p.addMute)
		e.Router.DELETE("/api/novabase/feed/mutes/{id}", p.delMute)
		return e.Next()
	})
}

func (p *plugin) ensure() error {
	mk := func(name string, fields ...core.Field) error {
		if _, err := p.app.FindCollectionByNameOrId(name); err == nil {
			return nil
		}
		c := core.NewBaseCollection(name)
		c.System = true
		c.Fields.Add(fields...)
		c.Fields.Add(&core.AutodateField{Name: "created", OnCreate: true})
		switch name {
		case FeedsCollection:
			c.AddIndex("idx_nb_feeds_name", true, "name", "")
		case SeenCollection:
			c.AddIndex("idx_nb_feed_seen_u", true, "feed, user, item", "")
		case EventsCollection:
			c.AddIndex("idx_nb_feed_events_item", false, "item", "")
		case MutesCollection:
			c.AddIndex("idx_nb_feed_mutes_u", false, "user", "")
		}
		return p.app.Save(c)
	}
	if err := mk(FeedsCollection, &core.TextField{Name: "name", Required: true}, &core.JSONField{Name: "config", MaxSize: 200000}); err != nil {
		return err
	}
	if err := mk(SeenCollection, &core.TextField{Name: "feed"}, &core.TextField{Name: "user"}, &core.TextField{Name: "item"}); err != nil {
		return err
	}
	if err := mk(EventsCollection, &core.TextField{Name: "feed"}, &core.TextField{Name: "user"}, &core.TextField{Name: "item"}, &core.TextField{Name: "type"}); err != nil {
		return err
	}
	return mk(MutesCollection, &core.TextField{Name: "user"}, &core.TextField{Name: "kind"}, &core.TextField{Name: "value"})
}

func (p *plugin) feed(name string) (*Config, *core.Record, error) {
	r, err := p.app.FindFirstRecordByData(FeedsCollection, "name", name)
	if err != nil {
		return nil, nil, err
	}
	var c Config
	if err := r.UnmarshalJSONField("config", &c); err != nil {
		return nil, nil, err
	}
	return &c, r, nil
}

func (p *plugin) caller(e *core.RequestEvent) (string, error) {
	if e.HasSuperuserAuth() {
		if u := e.Request.URL.Query().Get("user"); u != "" {
			return u, nil
		}
		return "superuser:" + e.Auth.Id, nil
	}
	if e.Auth == nil {
		return "", e.UnauthorizedError("Sign in first.", nil)
	}
	return e.Auth.Id, nil
}

type scored struct {
	Item      string             `json:"item"`
	Score     float64            `json:"score"`
	Breakdown map[string]float64 `json:"breakdown"`
	Record    map[string]any     `json:"record"`
	author    string
}

func (p *plugin) items(e *core.RequestEvent) error {
	user, err := p.caller(e)
	if err != nil {
		return err
	}
	cfg, feed, err := p.feed(e.Request.PathValue("name"))
	if err != nil {
		return e.NotFoundError("Feed not found.", nil)
	}
	limit := 20
	if v := e.Request.URL.Query().Get("limit"); v != "" {
		if n, err := parseInt(v); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	seen := map[string]bool{}
	if cfg.Filters.ExcludeSeen {
		rs, _ := p.app.FindRecordsByFilter(SeenCollection, "feed = {:f} && user = {:u}", "", 0, 0, dbx.Params{"f": feed.Id, "u": user})
		for _, r := range rs {
			seen[r.GetString("item")] = true
		}
	}
	mutedAuthors, mutedTerms := map[string]bool{}, []string{}
	ms, _ := p.app.FindRecordsByFilter(MutesCollection, "user = {:u}", "", 0, 0, dbx.Params{"u": user})
	for _, m := range ms {
		if m.GetString("kind") == "author" {
			mutedAuthors[m.GetString("value")] = true
		} else {
			mutedTerms = append(mutedTerms, strings.ToLower(m.GetString("value")))
		}
	}

	now := time.Now()
	var cands []*scored
	counts := map[string]int{"candidates": 0, "seen": 0, "too_old": 0, "own": 0, "muted_author": 0, "muted_term": 0, "diversity": 0}
	for _, s := range cfg.Sources {
		if strings.HasPrefix(s.Collection, "_") {
			continue // internal collections are never feed sources
		}
		n := s.Limit
		if n <= 0 || n > 1000 {
			n = 200
		}
		filter := s.Filter
		sortBy := "-id"
		if col, cerr := p.app.FindCachedCollectionByNameOrId(s.Collection); cerr == nil && col.Fields.GetByName("created") != nil {
			sortBy = "-created"
		}
		rs, err := p.app.FindRecordsByFilter(s.Collection, filter, sortBy, n, 0)
		if err != nil {
			return e.BadRequestError("Source "+s.Collection+": "+err.Error(), nil)
		}
		for _, r := range rs {
			counts["candidates"]++
			id := s.Collection + ":" + r.Id
			if seen[id] {
				counts["seen"]++
				continue
			}
			created := r.GetDateTime("created").Time()
			if cfg.Filters.MaxAgeHours > 0 && now.Sub(created).Hours() > cfg.Filters.MaxAgeHours {
				counts["too_old"]++
				continue
			}
			if f := cfg.Filters.ExcludeOwnerField; f != "" && r.GetString(f) == user {
				counts["own"]++
				continue
			}
			author := ""
			if f := cfg.Filters.MuteAuthorField; f != "" {
				author = r.GetString(f)
				if mutedAuthors[author] {
					counts["muted_author"]++
					continue
				}
			}
			if len(mutedTerms) > 0 {
				var text strings.Builder
				for _, f := range cfg.Filters.MuteTextFields {
					text.WriteString(strings.ToLower(r.GetString(f)) + " ")
				}
				hit := false
				for _, t := range mutedTerms {
					if t != "" && strings.Contains(text.String(), t) {
						hit = true
						break
					}
				}
				if hit {
					counts["muted_term"]++
					continue
				}
			}
			if f := cfg.Diversity.AuthorField; f != "" && author == "" {
				author = r.GetString(f)
			}
			rec := r.PublicExport()
			cands = append(cands, &scored{Item: id, Breakdown: map[string]float64{}, Record: rec, author: author})
			_ = created
		}
	}

	// score
	engage := map[string]float64{}
	if sc := cfg.Scorers.Engagement; sc != nil && len(cands) > 0 {
		evs, _ := p.app.FindRecordsByFilter(EventsCollection, "feed = {:f}", "", 0, 0, dbx.Params{"f": feed.Id})
		for _, ev := range evs {
			engage[ev.GetString("item")] += sc.Weights[ev.GetString("type")]
		}
	}
	for _, c := range cands {
		if sc := cfg.Scorers.Recency; sc != nil {
			f := sc.Field
			if f == "" {
				f = "created"
			}
			hl := sc.HalfLifeHours
			if hl <= 0 {
				hl = 24
			}
			w := sc.Weight
			if w == 0 {
				w = 1
			}
			t, _ := time.Parse("2006-01-02 15:04:05.000Z", asString(c.Record[f]))
			age := now.Sub(t).Hours()
			if age < 0 {
				age = 0
			}
			c.Breakdown["recency"] = w * math.Pow(0.5, age/hl)
		}
		if sc := cfg.Scorers.Engagement; sc != nil {
			w := sc.Weight
			if w == 0 {
				w = 1
			}
			c.Breakdown["engagement"] = w * math.Log1p(math.Max(0, engage[c.Item]))
		}
		if sc := cfg.Scorers.Field; sc != nil {
			c.Breakdown["field"] = sc.Weight * toFloat(c.Record[sc.Name])
		}
		for _, v := range c.Breakdown {
			c.Score += v
		}
		c.Score = math.Round(c.Score*10000) / 10000
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Score > cands[j].Score })

	out := make([]*scored, 0, limit)
	perAuthor := map[string]int{}
	for _, c := range cands {
		if m := cfg.Diversity.MaxPerAuthor; m > 0 && c.author != "" {
			if perAuthor[c.author] >= m {
				counts["diversity"]++
				continue
			}
			perAuthor[c.author]++
		}
		out = append(out, c)
		if len(out) >= limit {
			break
		}
	}

	if cfg.MarkSeen && !strings.HasPrefix(user, "superuser:") {
		col, _ := p.app.FindCachedCollectionByNameOrId(SeenCollection)
		for _, c := range out {
			r := core.NewRecord(col)
			r.Set("feed", feed.Id)
			r.Set("user", user)
			r.Set("item", c.Item)
			_ = p.app.Save(r) // duplicate is rejected by the unique index, which is fine
		}
	}
	return e.JSON(200, map[string]any{"feed": feed.GetString("name"), "items": out, "dropped": counts})
}

func (p *plugin) event(e *core.RequestEvent) error {
	user, err := p.caller(e)
	if err != nil {
		return err
	}
	_, feed, err := p.feed(e.Request.PathValue("name"))
	if err != nil {
		return e.NotFoundError("Feed not found.", nil)
	}
	var in struct{ Item, Type string }
	var raw map[string]string
	if e.BindBody(&raw) != nil || raw["item"] == "" || raw["type"] == "" || !strings.Contains(raw["item"], ":") {
		return e.BadRequestError(`Body needs item ("collection:id") and type.`, nil)
	}
	in.Item, in.Type = raw["item"], raw["type"]
	col, _ := p.app.FindCachedCollectionByNameOrId(EventsCollection)
	r := core.NewRecord(col)
	r.Set("feed", feed.Id)
	r.Set("user", user)
	r.Set("item", in.Item)
	r.Set("type", in.Type)
	if err := p.app.Save(r); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(200, map[string]any{"ok": true})
}

func (p *plugin) listMutes(e *core.RequestEvent) error {
	user, err := p.caller(e)
	if err != nil {
		return err
	}
	rs, _ := p.app.FindRecordsByFilter(MutesCollection, "user = {:u}", "created", 0, 0, dbx.Params{"u": user})
	items := []map[string]any{}
	for _, r := range rs {
		items = append(items, map[string]any{"id": r.Id, "kind": r.GetString("kind"), "value": r.GetString("value")})
	}
	return e.JSON(200, map[string]any{"items": items})
}

func (p *plugin) addMute(e *core.RequestEvent) error {
	user, err := p.caller(e)
	if err != nil {
		return err
	}
	var in map[string]string
	if e.BindBody(&in) != nil || (in["kind"] != "author" && in["kind"] != "term") || strings.TrimSpace(in["value"]) == "" {
		return e.BadRequestError(`Body needs kind ("author" or "term") and value.`, nil)
	}
	col, _ := p.app.FindCachedCollectionByNameOrId(MutesCollection)
	r := core.NewRecord(col)
	r.Set("user", user)
	r.Set("kind", in["kind"])
	r.Set("value", strings.TrimSpace(in["value"]))
	if err := p.app.Save(r); err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(200, map[string]any{"id": r.Id})
}

func (p *plugin) delMute(e *core.RequestEvent) error {
	user, err := p.caller(e)
	if err != nil {
		return err
	}
	r, err := p.app.FindRecordById(MutesCollection, e.Request.PathValue("id"))
	if err != nil || r.GetString("user") != user {
		return e.NotFoundError("Mute not found.", nil)
	}
	if err := p.app.Delete(r); err != nil {
		return e.InternalServerError("", err)
	}
	return e.NoContent(204)
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), `"`)
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func parseInt(s string) (int, error) { return strconv.Atoi(s) }
