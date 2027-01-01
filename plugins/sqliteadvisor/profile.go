package sqliteadvisor

import (
	"slices"
	"strings"
	"time"
)

const maxShapes = 256
const maxShapeText = 600

type profiled struct {
	SQL         string  `json:"sql"`
	Count       uint64  `json:"count"`
	TotalMillis float64 `json:"totalMillis"`
	P50Micros   float64 `json:"p50Micros"`
	P95Micros   float64 `json:"p95Micros"`
}

// normalize removes everything that could carry a value: string, number and
// blob literals, double quoted text (SQLite may read it as a string) and
// comments. Lists of placeholders collapse so that "IN (?,?,?)" is one shape.
func normalize(query string) string {
	var b strings.Builder
	space := false
	put := func(s string) {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteString(s)
	}
	word := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
	for i := 0; i < len(query) && b.Len() < maxShapeText; i++ {
		c := query[i]
		switch {
		case c == '\'' || c == '"':
			for i++; i < len(query); i++ {
				if query[i] == c {
					if i+1 < len(query) && query[i+1] == c {
						i++
						continue
					}
					break
				}
			}
			put("?")
		case c == '`' || c == '[':
			end := byte('`')
			if c == '[' {
				end = ']'
			}
			j := i + 1
			for j < len(query) && query[j] != end {
				j++
			}
			j = min(j+1, len(query))
			put(query[i:j])
			i = j - 1
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			for i < len(query) && query[i] != '\n' {
				i++
			}
			space = true
		case c == '/' && i+1 < len(query) && query[i+1] == '*':
			if end := strings.Index(query[i+2:], "*/"); end < 0 {
				i = len(query)
			} else {
				i += end + 3
			}
			space = true
		case c <= ' ':
			space = true
		case c >= '0' && c <= '9':
			for i+1 < len(query) && (word(query[i+1]) || query[i+1] == '.') {
				i++
			}
			put("?")
		case word(c):
			j := i + 1
			for j < len(query) && word(query[j]) {
				j++
			}
			// x'..' is a blob literal, not a name
			if j == i+1 && (c == 'x' || c == 'X') && j < len(query) && query[j] == '\'' {
				continue
			}
			put(query[i:j])
			i = j - 1
		default:
			put(query[i : i+1])
		}
	}
	out := b.String()
	for _, pair := range [][2]string{{"?, ?", "?"}, {"?,?", "?"}} {
		for strings.Contains(out, pair[0]) {
			out = strings.ReplaceAll(out, pair[0], pair[1])
		}
	}
	return strings.ToValidUTF8(out, "")
}

func (a *Advisor) profile(elapsed time.Duration, template string) {
	if len(template) > 64<<10 {
		template = template[:64<<10]
	}
	shape := normalize(template)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.shapes == nil {
		a.shapes, a.shapeTotal = map[string]*samples{}, map[string]time.Duration{}
	}
	s := a.shapes[shape]
	if s == nil {
		if len(a.shapes) >= maxShapes {
			a.shapesSkipped++
			return
		}
		s = new(samples)
		a.shapes[shape] = s
	}
	s.window[s.n%sampleSize] = elapsed
	s.n++
	a.shapeTotal[shape] += elapsed
}

func percentile(s *samples, p int) time.Duration {
	n := int(min(s.n, sampleSize))
	window := append([]time.Duration(nil), s.window[:n]...)
	slices.Sort(window)
	return window[(n*p+99)/100-1]
}

// readProfile fills the shapes that took the most time in total.
func (a *Advisor) readProfile(r *report) {
	r.ProfileEnabled, r.Profile = a.Profile, []profiled{}
	a.mu.Lock()
	defer a.mu.Unlock()
	r.ProfileDropped = a.shapesSkipped
	micros := func(d time.Duration) float64 { return float64(d) / float64(time.Microsecond) }
	for shape, s := range a.shapes {
		r.Profile = append(r.Profile, profiled{SQL: shape, Count: s.n, TotalMillis: micros(a.shapeTotal[shape]) / 1000,
			P50Micros: micros(percentile(s, 50)), P95Micros: micros(percentile(s, 95))})
	}
	slices.SortFunc(r.Profile, func(x, y profiled) int {
		if x.TotalMillis != y.TotalMillis {
			if x.TotalMillis > y.TotalMillis {
				return -1
			}
			return 1
		}
		return strings.Compare(x.SQL, y.SQL)
	})
	r.Profile = r.Profile[:min(len(r.Profile), maxReport)]
}
