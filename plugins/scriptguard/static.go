package scriptguard

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase/apis"
	"github.com/segz7448/novabase/core"
	"golang.org/x/net/html"
)

const denyCSP = "script-src 'none'; script-src-attr 'none'; base-uri 'none'; object-src 'none'; worker-src 'none'; frame-src 'none'"
const scriptLimit = 256

// Static wraps the same filesystem and SPA fallback semantics as apis.Static.
// Use a stable app slug for every release of the same hosted application.
func Static(fsys fs.FS, indexFallback bool, appID string) func(*core.RequestEvent) error {
	fallback := apis.Static(fsys, indexFallback)
	return func(e *core.RequestEvent) error {
		p, cfg := active(e, appID)
		if cfg == nil {
			return fallback(e)
		}
		return apis.Static(&guardedFS{FS: fsys, e: e, p: p, app: appID, cfg: cfg}, indexFallback)(e)
	}
}

func active(e *core.RequestEvent, appID string) (*service, *policy) {
	p, ok := e.App.Store().Get(storeKey).(*service)
	if !ok || !appName.MatchString(appID) {
		return nil, nil
	}
	policies := p.current.Load()
	if policies == nil {
		return nil, nil
	}
	cfg := (*policies)[appID]
	if cfg == nil || cfg.Mode == "off" {
		return nil, nil
	}
	return p, cfg
}

// Apply handles the final HTML bytes for a hosted app and adds Script Guard
// headers. When protected is true, serve the returned bytes with zero modtime
// and do not apply caching, ETag or conditional response handling afterward.
// Call even for HEAD, before ServeContent or any 304 decision. asset is the
// stable release-relative HTML asset path, including when serving an SPA fallback.
// Do not call for non-HTML files or redirects.
func Apply(e *core.RequestEvent, appID, asset string, raw []byte) (body []byte, protected bool) {
	p, cfg := active(e, appID)
	if cfg == nil {
		return raw, false
	}
	return p.apply(e, appID, asset, raw, cfg)
}

func protectResponse(e *core.RequestEvent) {
	h := e.Response.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Del("ETag")
	for _, key := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match", "If-Unmodified-Since", "If-Match"} {
		e.Request.Header.Del(key)
	}
}

func inventoryPage(page string) string {
	if !safeSource("/" + page) {
		return "page-" + hexHash([]byte(page))[:24]
	}
	return page
}

func (p *service) apply(e *core.RequestEvent, appID, asset string, raw []byte, cfg *policy) ([]byte, bool) {
	enforce := cfg.Mode == "enforce"
	if enforce {
		protectResponse(e)
	}
	page := inventoryPage(asset)
	if len(raw) > maxHTML {
		if enforce {
			e.Response.Header().Add("Content-Security-Policy", denyCSP)
		}
		p.observe(e.App, appID, page, inventory{ScanError: "html_limit_or_unreadable"})
		return raw, enforce
	}
	var nonce string
	if enforce {
		var salt [24]byte
		if _, err := rand.Read(salt[:]); err == nil {
			nonce = base64.RawStdEncoding.EncodeToString(salt[:])
		}
	}
	transformed, findings := scan(raw, e.Request.URL.Path, cfg, nonce)
	if enforce {
		csp := denyCSP
		if findings.ScanError == "" && nonce != "" {
			csp = "script-src 'nonce-" + nonce + "'; script-src-attr 'none'; base-uri 'none'; object-src 'none'; worker-src 'none'; frame-src 'none'"
		}
		e.Response.Header().Add("Content-Security-Policy", csp)
	}
	p.observe(e.App, appID, page, findings)
	if !enforce || findings.ScanError != "" || nonce == "" {
		return raw, enforce
	}
	return transformed, true
}

type guardedFS struct {
	fs.FS
	e   *core.RequestEvent
	p   *service
	app string
	cfg *policy
}

// Do not mistake the initial stat/fallback probe in apis.Static for a serve.
func (g *guardedFS) Stat(name string) (fs.FileInfo, error) { return fs.Stat(g.FS, name) }

func (g *guardedFS) Open(name string) (fs.File, error) {
	f, err := g.FS.Open(name)
	if err != nil {
		return f, err
	}
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return f, nil
	}
	mimeByName := mime.TypeByExtension(path.Ext(info.Name()))
	htmlFile := strings.HasPrefix(mimeByName, "text/html")
	// ServeContent sniffs extensionless/unknown files. Match that behavior for
	// protected static apps so an HTML document cannot sidestep the policy by name.
	seek, canSeek := f.(io.ReadSeeker)
	if !htmlFile && mimeByName == "" && canSeek {
		var sample [512]byte
		n, _ := io.ReadFull(seek, sample[:])
		if _, err = seek.Seek(0, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, err
		}
		htmlFile = strings.HasPrefix(http.DetectContentType(sample[:n]), "text/html")
	}
	if !htmlFile {
		return f, nil
	}
	var raw []byte
	if canSeek && info.Size() <= maxHTML {
		raw, err = io.ReadAll(io.LimitReader(seek, maxHTML+1))
	}
	if !canSeek || info.Size() > maxHTML || len(raw) > maxHTML || err != nil {
		if g.cfg.Mode == "enforce" {
			protectResponse(g.e)
			g.e.Response.Header().Add("Content-Security-Policy", denyCSP)
		}
		g.p.observe(g.e.App, g.app, inventoryPage(name), inventory{ScanError: "html_limit_or_unreadable"})
		if canSeek {
			if _, err := seek.Seek(0, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, err
			}
		}
		return f, nil
	}
	transformed, protected := g.p.apply(g.e, g.app, name, raw, g.cfg)
	if !protected {
		if _, err := seek.Seek(0, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, err
		}
		return f, nil
	}

	_ = f.Close()
	return &contentFile{Reader: bytes.NewReader(transformed), info: contentInfo{FileInfo: info, size: int64(len(transformed))}}, nil
}

type contentInfo struct {
	fs.FileInfo
	size int64
}

func (i contentInfo) Size() int64        { return i.size }
func (i contentInfo) ModTime() time.Time { return time.Time{} }

type contentFile struct {
	*bytes.Reader
	info fs.FileInfo
}

func (f *contentFile) Stat() (fs.FileInfo, error) { return f.info, nil }
func (f *contentFile) Close() error               { return nil }

type observedScript struct {
	Kind     string `json:"kind"`
	Source   string `json:"source,omitempty"`
	Digest   string `json:"digest,omitempty"`
	Approved bool   `json:"approved"`
	Count    int    `json:"count"`
}

type inventory struct {
	Scripts        []observedScript `json:"scripts"`
	InlineHandlers int              `json:"inlineHandlers"`
	ScriptCount    int              `json:"scriptCount"`
	ScanError      string           `json:"scanError,omitempty"`
}

func scan(raw []byte, requestPath string, cfg *policy, nonce string) ([]byte, inventory) {
	out := inventory{Scripts: []observedScript{}}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		out.ScanError = "html_parse"
		return nil, out
	}
	found := map[observedScript]int{}
	stack := []*html.Node{doc}
	for len(stack) > 0 {
		node := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for n := node.LastChild; n != nil; n = n.PrevSibling {
			stack = append(stack, n)
		}
		if node.Type != html.ElementNode {
			continue
		}
		for _, attr := range node.Attr {
			if strings.HasPrefix(strings.ToLower(attr.Key), "on") {
				out.InlineHandlers++
			}
		}
		if node.Data != "script" {
			continue
		}
		out.ScriptCount++
		if out.ScriptCount > scriptLimit {
			out.ScanError = "script_count_limit"
			return nil, out
		}
		src, integrity, typ := "", "", ""
		hadSrc, hadIntegrity, hadType := false, false, false
		invalidNamespace := node.Namespace != ""
		attrs := make([]html.Attribute, 0, len(node.Attr)+3)
		for _, a := range node.Attr {
			if a.Namespace != "" {
				if a.Key == "href" || a.Key == "src" {
					invalidNamespace = true
				}
				attrs = append(attrs, a)
				continue
			}
			switch a.Key {
			case "src":
				if !hadSrc {
					src, hadSrc = a.Val, true
					attrs = append(attrs, a)
				}
			case "integrity":
				if !hadIntegrity {
					integrity, hadIntegrity = a.Val, true
				}
			case "type":
				if !hadType {
					typ, hadType = a.Val, true
					attrs = append(attrs, a)
				}
			case "nonce", "crossorigin": // replace only on explicitly approved scripts
			default:
				attrs = append(attrs, a)
			}
		}
		script := observedScript{Kind: "inline"}
		pinned := ""
		if hadSrc || invalidNamespace {
			script.Kind = "external"
			script.Source = resolveSource(src, requestPath)
			if script.Source != "" && !invalidNamespace {
				pinned = cfg.sources[script.Source]
				script.Approved = pinned != ""
				if hadIntegrity && digest(integrity) {
					script.Digest = integrity
				}
				if pinned != "" && hadIntegrity && integrity != pinned {
					script.Approved = false
				}
				if clean, _, hasQuery := strings.Cut(script.Source, "?"); hasQuery {
					// Unknown asset queries can contain tokens. Keep only the
					// path for display and do not offer one-click approval.
					script.Source = clean
					script.Digest = "url-sha256-" + hexHash([]byte(src))
				}
			} else {
				script.Digest = "url-sha256-" + hexHash([]byte(src))
			}
		} else {
			var text strings.Builder
			for n := node.FirstChild; n != nil; n = n.NextSibling {
				if n.Type == html.TextNode {
					text.WriteString(n.Data)
				}
			}
			digest := sha256.Sum256([]byte(text.String()))
			script.Digest = "sha256-" + base64.StdEncoding.EncodeToString(digest[:])
			script.Approved = cfg.inline[script.Digest]
		}
		t := strings.ToLower(strings.TrimSpace(typ))
		if t == "application/json" || t == "application/ld+json" {
			script.Kind = "data"
			script.Approved = true
		}
		if i, ok := found[script]; ok {
			out.Scripts[i].Count++
		} else {
			found[script] = len(out.Scripts)
			script.Count = 1
			out.Scripts = append(out.Scripts, script)
		}
		if nonce != "" {
			if script.Approved && script.Kind != "data" {
				attrs = append(attrs, html.Attribute{Key: "nonce", Val: nonce})
				if pinned != "" {
					attrs = append(attrs, html.Attribute{Key: "integrity", Val: pinned}, html.Attribute{Key: "crossorigin", Val: "anonymous"})
				}
			}
			node.Attr = attrs
		}
	}
	if nonce == "" {
		return nil, out
	}
	var encoded bytes.Buffer
	if err := html.Render(&encoded, doc); err != nil {
		out.ScanError = "html_render"
		return nil, out
	}
	return encoded.Bytes(), out
}

func resolveSource(src, requestPath string) string {
	if safeSource(src) {
		return src
	}
	if src == "" || strings.ContainsAny(src, " #@%\\\t\r\n:") || strings.HasPrefix(src, "/") {
		return ""
	}
	if !safeSource("/"+src) || !safeSource(requestPath) && requestPath != "/" {
		return ""
	}
	relative, err := url.Parse(src)
	if err != nil || relative.Host != "" || relative.Scheme != "" {
		return ""
	}
	base := url.URL{Path: requestPath}
	resolved := base.ResolveReference(relative).RequestURI()
	if safeSource(resolved) {
		return resolved
	}
	return ""
}

func hexHash(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

func (p *service) observe(app core.App, appID, page string, findings inventory) {
	data, err := json.Marshal(findings)
	if err != nil {
		return
	}
	signature := hexHash(data)
	key := appID + "\x00" + page
	p.cacheMu.Lock()
	prev := p.cache[key]
	p.cacheMu.Unlock()
	if prev == signature {
		return
	}
	err = app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`INSERT INTO _nb_script_inventory (app,page,signature,details,seen)
   SELECT {:app},{:page},{:sig},{:details},unixepoch() WHERE EXISTS (SELECT 1 FROM _nb_script_guard WHERE app={:app})
   ON CONFLICT(app,page) DO UPDATE SET signature=excluded.signature,details=excluded.details,seen=excluded.seen
   WHERE signature<>excluded.signature`).Bind(dbx.Params{"app": appID, "page": page, "sig": signature, "details": string(data)}).Execute(); err != nil {
			return err
		}
		_, err := tx.DB().NewQuery(`DELETE FROM _nb_script_inventory WHERE app={:app} AND page IN (
   SELECT page FROM _nb_script_inventory WHERE app={:app} ORDER BY seen DESC,page DESC LIMIT -1 OFFSET 25)`).Bind(dbx.Params{"app": appID}).Execute()
		return err
	})
	if err != nil {
		return
	}
	p.cacheMu.Lock()
	if len(p.cache) >= 1024 {
		clear(p.cache)
	}
	p.cache[key] = signature
	p.cacheMu.Unlock()
}
