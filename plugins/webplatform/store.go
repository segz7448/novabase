// Package webplatform adds SQLite-backed frontend releases and their web rules.
package webplatform

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/core"
)

const maxZip = 16 << 20
const maxRelease = 24 << 20
const maxAsset = 4 << 20
const maxFiles = 1024
const maxSites = 16
const maxVersions = 12
const maxStored = 512 << 20

var siteSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,47}$`)
var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
var segment = regexp.MustCompile(`^[a-zA-Z0-9_@.~-][a-zA-Z0-9_@.~-]{0,119}$`)
var errLimit = errors.New("storage limit reached; delete unused releases or sites")
var errActive = errors.New("cannot remove the active release; switch the site first")

type CacheRule struct {
	Path    string `json:"path"`
	Subtree bool   `json:"subtree"`
	TTL     int    `json:"ttl"`
}
type RedirectRule struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Code      int    `json:"code"`
	KeepQuery bool   `json:"keepQuery"`
}
type ImagePreset struct {
	Name    string `json:"name"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Fit     string `json:"fit"`
	Format  string `json:"format"`
	Quality int    `json:"quality"`
}
type Settings struct {
	NotFoundPage string         `json:"notFoundPage"`
	SPA          bool           `json:"spa"`
	Cache        []CacheRule    `json:"cache"`
	Redirects    []RedirectRule `json:"redirects"`
	Images       []ImagePreset  `json:"images"`
}
type site struct {
	Name     string   `db:"name" json:"name"`
	Active   string   `db:"active" json:"active"`
	Config   string   `db:"config" json:"-"`
	Settings Settings `db:"-" json:"settings"`
	SiteURL  string   `db:"-" json:"siteUrl,omitempty"`
}
type release struct {
	ID      string `db:"id" json:"id"`
	Label   string `db:"label" json:"label"`
	Created int64  `db:"created" json:"created"`
	Count   int    `db:"count" json:"fileCount"`
	Size    int64  `db:"size" json:"size"`
}
type asset struct {
	Data        []byte
	Digest      string
	ContentType string
}

func ensure(app core.App) error {
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS _nb_web_site (name TEXT PRIMARY KEY, active TEXT NOT NULL DEFAULT '', config TEXT NOT NULL DEFAULT '{}') WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS _nb_web_release (site TEXT NOT NULL REFERENCES _nb_web_site(name) ON DELETE CASCADE, id TEXT NOT NULL, label TEXT NOT NULL, created INTEGER NOT NULL, count INTEGER NOT NULL, size INTEGER NOT NULL, PRIMARY KEY(site,id)) WITHOUT ROWID`,
		`CREATE TABLE IF NOT EXISTS _nb_web_asset (site TEXT NOT NULL, id TEXT NOT NULL, filename TEXT NOT NULL, digest TEXT NOT NULL, bytes BLOB NOT NULL, PRIMARY KEY(site,id,filename), FOREIGN KEY(site,id) REFERENCES _nb_web_release(site,id) ON DELETE CASCADE) WITHOUT ROWID`,
	} {
		if _, err := app.DB().NewQuery(statement).Execute(); err != nil {
			return err
		}
	}
	return nil
}

func validPath(s string) bool {
	if s == "" || len(s) > 500 || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return false
	}
	if s == "/" {
		return true
	}
	for _, part := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(s, "/"), "/"), "/") {
		if !segment.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func sensitivePath(filename string) bool {
	for _, part := range strings.Split(strings.ToLower(filename), "/") {
		if part == ".git" || part == ".well-known" || part == ".env" || strings.HasPrefix(part, ".env.") || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".sqlite") || strings.HasSuffix(part, ".key") {
			return true
		}
	}
	return false
}

func validate(settings Settings) error {
	if p := settings.NotFoundPage; p != "" && (!validPath(p) || (!strings.HasSuffix(strings.ToLower(p), ".html") && !strings.HasSuffix(strings.ToLower(p), ".htm")) || sensitivePath(strings.TrimPrefix(p, "/"))) {
		return errors.New("the 404 page must be a local .html file in the release")
	}
	if len(settings.Cache) > 64 || len(settings.Redirects) > 128 || len(settings.Images) > 32 {
		return errors.New("too many rules or image presets")
	}
	cache := map[string]bool{}
	for _, r := range settings.Cache {
		key := fmt.Sprintf("%s:%t", r.Path, r.Subtree)
		if !validPath(r.Path) || r.TTL < 0 || r.TTL > 86400 || cache[key] {
			return fmt.Errorf("invalid or duplicate cache rule: %s", r.Path)
		}
		cache[key] = true
	}
	targets := map[string]string{}
	for _, r := range settings.Redirects {
		if !validPath(r.From) || !validPath(r.To) || targets[r.From] != "" || (r.Code != 301 && r.Code != 302 && r.Code != 307 && r.Code != 308) {
			return fmt.Errorf("invalid or duplicate redirect: %s", r.From)
		}
		targets[r.From] = r.To
	}
	for origin := range targets {
		seen := map[string]bool{}
		for node := origin; targets[node] != ""; node = targets[node] {
			if seen[node] {
				return fmt.Errorf("redirect loop starting at %s", origin)
			}
			seen[node] = true
		}
	}
	names := map[string]bool{}
	for _, r := range settings.Images {
		if !slug.MatchString(r.Name) || names[r.Name] || r.Width < 1 || r.Height < 1 || r.Width > 2048 || r.Height > 2048 || (r.Fit != "contain" && r.Fit != "cover") || (r.Format != "webp" && r.Format != "jpeg" && r.Format != "png" && r.Format != "auto") || r.Quality < 1 || r.Quality > 100 {
			return fmt.Errorf("invalid or duplicate image preset: %s", r.Name)
		}
		names[r.Name] = true
	}
	return nil
}

func loadSite(app core.App, name string) (site, error) {
	s := site{}
	err := app.DB().NewQuery(`SELECT name, active, config FROM _nb_web_site WHERE name={:name}`).Bind(dbx.Params{"name": name}).One(&s)
	if err == nil {
		err = json.Unmarshal([]byte(s.Config), &s.Settings)
	}
	return s, err
}

func unpack(raw []byte) (map[string]asset, string, int64, error) {
	if len(raw) == 0 || len(raw) > maxZip {
		return nil, "", 0, errors.New("ZIP must be from 1 byte to 16 MiB")
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, "", 0, errors.New("invalid ZIP archive")
	}
	if len(z.File) > maxFiles {
		return nil, "", 0, errors.New("ZIP contains too many entries")
	}
	out := map[string]asset{}
	var sum int64
	for _, f := range z.File {
		if !validPath("/" + f.Name) {
			return nil, "", 0, errors.New("ZIP contains an unsafe path")
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 > maxAsset {
			return nil, "", 0, errors.New("ZIP contains an unsupported entry or a file larger than 4 MiB")
		}
		if _, found := out[strings.ToLower(f.Name)]; found {
			return nil, "", 0, errors.New("ZIP contains a case-insensitive duplicate filename")
		}
		if strings.HasSuffix(f.Name, "/") || sensitivePath(f.Name) {
			return nil, "", 0, errors.New("ZIP contains a reserved path")
		}
		r, err := f.Open()
		if err != nil {
			return nil, "", 0, err
		}
		b, err := io.ReadAll(io.LimitReader(r, maxAsset+1))
		_ = r.Close()
		if err != nil || len(b) > maxAsset || uint64(len(b)) != f.UncompressedSize64 {
			return nil, "", 0, errors.New("invalid or oversized ZIP entry")
		}
		sum += int64(len(b))
		if sum > maxRelease {
			return nil, "", 0, errors.New("expanded ZIP exceeds 24 MiB")
		}
		hash := sha256.Sum256(b)
		out[strings.ToLower(f.Name)] = asset{Data: b, Digest: hex.EncodeToString(hash[:])}
	}
	if _, ok := out["index.html"]; !ok {
		return nil, "", 0, errors.New("index.html must be at the root of the ZIP")
	}
	id := sha256.Sum256(raw)
	return out, hex.EncodeToString(id[:]), sum, nil
}

func staging(app core.App, name, label string, raw []byte) (release, error) {
	entries, digest, size, err := unpack(raw)
	if err != nil {
		return release{}, err
	}
	r := release{ID: digest, Label: label, Count: len(entries), Size: size, Created: time.Now().Unix()}
	err = app.RunInTransaction(func(tx core.App) error {
		if _, err := loadSite(tx, name); err != nil {
			return err
		}
		p := dbx.Params{"site": name, "id": digest, "label": label, "created": r.Created, "count": r.Count, "size": size}
		if err := tx.DB().NewQuery(`SELECT id,label,created,count,size FROM _nb_web_release WHERE site={:site} AND id={:id}`).Bind(p).One(&r); err == nil {
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var count int
		var used int64
		if err := tx.DB().NewQuery(`SELECT (SELECT count(*) FROM _nb_web_release WHERE site={:site}), COALESCE(sum(size),0) FROM _nb_web_release`).Bind(p).Row(&count, &used); err != nil {
			return err
		}
		if count >= maxVersions || used+size > maxStored {
			return errLimit
		}
		if _, err := tx.DB().NewQuery(`INSERT INTO _nb_web_release(site,id,label,created,count,size) VALUES({:site},{:id},{:label},{:created},{:count},{:size})`).Bind(p).Execute(); err != nil {
			return err
		}
		for filename, a := range entries {
			if _, err := tx.DB().NewQuery(`INSERT INTO _nb_web_asset(site,id,filename,digest,bytes) VALUES({:site},{:id},{:filename},{:digest},{:bytes})`).Bind(dbx.Params{"site": name, "id": digest, "filename": filename, "digest": a.Digest, "bytes": a.Data}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	return r, err
}

// RulePreview describes the matched redirect or configured cached asset TTL.
// Per-request bypass, missing assets and script policy still apply when serving.
type RulePreview struct {
	RedirectCode int    `json:"redirectCode"`
	RedirectTo   string `json:"redirectTo"`
	CacheTTL     int    `json:"cacheTTL"`
}

// EvaluatePath previews the live site's stored rules without serving an asset
// or touching the cache. It may also preview a staged/unpublished site's rules.
func EvaluatePath(app core.App, name, target string, query url.Values) (RulePreview, error) {
	if !siteSlug.MatchString(name) || !validPath(target) {
		return RulePreview{}, errors.New("invalid site or site-relative path")
	}
	s, err := loadSite(app, name)
	if err != nil {
		return RulePreview{}, err
	}
	return evaluate(s.Settings, target, query), nil
}

func evaluate(settings Settings, target string, query url.Values) RulePreview {
	code, to := redirect(settings, target, query)
	if code != 0 {
		return RulePreview{RedirectCode: code, RedirectTo: to}
	}
	return RulePreview{CacheTTL: ttl(settings, target)}
}

func redirect(settings Settings, target string, query url.Values) (int, string) {
	for _, rule := range settings.Redirects {
		if rule.From != target {
			continue
		}
		to := rule.To
		if rule.KeepQuery && len(query) > 0 {
			to += "?" + query.Encode()
		}
		return rule.Code, to
	}
	return 0, ""
}

func ttl(settings Settings, p string) int {
	best, result := -1, 0
	for _, r := range settings.Cache {
		n := len(r.Path) * 2
		if !r.Subtree {
			n++
		}
		if n <= best {
			continue
		}
		if r.Path == p || r.Subtree && strings.HasPrefix(p, strings.TrimSuffix(r.Path, "/")+"/") {
			best, result = n, r.TTL
		}
	}
	return result
}

func acceptableHost(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !slug.MatchString(label) || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return true
}

func cacheScope(r *http.Request) bool {
	return r.URL.RawQuery == "" && r.Header.Get("Cookie") == "" && r.Header.Get("Authorization") == "" && r.Header.Get("X-Api-Key") == ""
}
