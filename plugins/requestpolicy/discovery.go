package requestpolicy

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/segz7448/novabase/core"
)

const discoveryLimit = 2048

var (
	apiMethods     = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT", "SEARCH"}
	templateParam  = regexp.MustCompile(`^\{[A-Za-z_][A-Za-z0-9_.-]*(\.\.\.)?\}$`)
	safeCollection = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	placeholder    = regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_.-]*\}`)
)

type operation struct{ method, path string }

type observation struct {
	Method    string    `json:"method"`
	Path      string    `json:"path"`
	Count     uint64    `json:"count"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
}

type discovery struct {
	contract  map[operation]struct{}
	mu        sync.Mutex
	gaps      map[operation]observation
	saturated bool
}

type discoveryReport struct {
	Enabled            bool          `json:"enabled"`
	ContractOperations int           `json:"contractOperations"`
	Capacity           int           `json:"capacity"`
	Saturated          bool          `json:"saturated"`
	Missing            []observation `json:"missing"`
}

func validTemplate(p string) bool {
	if !validPath(p) || strings.ContainsAny(p, "*%") {
		return false
	}
	for segment := range strings.SplitSeq(p, "/") {
		if strings.ContainsAny(segment, "{}") && !templateParam.MatchString(segment) {
			return false
		}
	}
	return true
}

func pathShape(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if strings.HasSuffix(part, "...}") && templateParam.MatchString(part) {
			parts[i] = "{...}"
		} else if placeholder.MatchString(part) {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}

func newDiscovery(raw []byte) (*discovery, error) {
	if raw == nil {
		return nil, nil
	}
	var document struct {
		Version string                                `json:"openapi"`
		Paths   map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &document); err != nil || !strings.HasPrefix(document.Version, "3.") || document.Paths == nil {
		return nil, errors.New("discovery requires an OpenAPI 3 JSON document with a paths object")
	}
	d := &discovery{contract: map[operation]struct{}{}, gaps: map[operation]observation{}}
	for p, item := range document.Paths {
		if strings.HasPrefix(p, "x-") {
			continue
		}
		if !validTemplate(p) || item == nil {
			return nil, errors.New("invalid OpenAPI path entry")
		}
		if _, remote := item["$ref"]; remote {
			return nil, errors.New("expand OpenAPI path references before loading discovery")
		}
		shape := pathShape(p)
		for method, rawOp := range item {
			method = strings.ToUpper(method)
			if !slices.Contains(apiMethods, method) {
				continue
			}
			if len(rawOp) == 0 || rawOp[0] != '{' {
				return nil, errors.New("invalid OpenAPI operation")
			}
			d.contract[operation{method, shape}] = struct{}{}
		}
	}
	return d, nil
}

func (d *discovery) report() discoveryReport {
	out := discoveryReport{Enabled: d != nil, Capacity: discoveryLimit, Missing: []observation{}}
	if d == nil {
		return out
	}
	out.ContractOperations = len(d.contract)
	d.mu.Lock()
	out.Saturated = d.saturated
	for _, entry := range d.gaps {
		out.Missing = append(out.Missing, entry)
	}
	d.mu.Unlock()
	slices.SortFunc(out.Missing, func(a, b observation) int {
		if cmp := b.LastSeen.Compare(a.LastSeen); cmp != 0 {
			return cmp
		}
		if cmp := strings.Compare(a.Path, b.Path); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Method, b.Method)
	})
	return out
}

func (d *discovery) observe(method, p string, now time.Time) {
	if d == nil || !slices.Contains(apiMethods, method) || !validTemplate(p) || !strings.HasPrefix(p, "/api/") || p == "/api/" || p == Base || strings.HasPrefix(p, Base+"/") {
		return
	}
	op := operation{method, pathShape(p)}
	if _, ok := d.contract[op]; ok {
		return
	}
	now = now.UTC()
	d.mu.Lock()
	defer d.mu.Unlock()
	entry, seen := d.gaps[op]
	if !seen {
		if len(d.gaps) >= discoveryLimit {
			d.saturated = true
			return
		}
		entry = observation{Method: method, Path: p, FirstSeen: now}
	}
	entry.Count++
	entry.LastSeen = now
	d.gaps[op] = entry
}

// requestOperation never hands raw URLs, path parameters, query, request IDs,
// bodies, source addresses, cookies or headers to the discovery catalog.
func requestOperation(app core.App, r *http.Request) (string, string) {
	method, pattern := r.Method, r.Pattern
	if explicit, rest, ok := strings.Cut(pattern, " "); ok {
		method, pattern = explicit, rest
	}
	if _, rest, ok := strings.Cut(pattern, "/"); ok {
		pattern = "/" + rest
	}
	if strings.HasSuffix(pattern, "{$}") {
		pattern = strings.TrimSuffix(pattern, "{$}")
	}
	const coll = "/api/collections/{collection}/"
	if tail, ok := strings.CutPrefix(pattern, coll); ok {
		// Collection names are configuration metadata, not path captures. Use the
		// known collection's canonical name so a schema-derived OpenAPI file works.
		c, err := app.FindCachedCollectionByNameOrId(r.PathValue("collection"))
		if err != nil || c == nil || !safeCollection.MatchString(c.Name) {
			return "", ""
		}
		pattern = "/api/collections/" + c.Name + "/" + tail
	}
	return method, pattern
}
