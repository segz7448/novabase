package pgwire

import (
	"strconv"
	"strings"
)

// statement is one SQL statement with the facts the server needs about it.
type statement struct {
	text    string
	keyword string // first keyword, upper case
	params  int    // highest $n used
}

// split cuts a query string at top level semicolons. Quotes and comments are
// skipped the way SQLite reads them, so a statement cannot hide behind them.
func split(query string) []statement {
	var out []statement
	var cur statement
	start := 0
	flush := func(end int) {
		if cur.keyword != "" {
			cur.text = strings.TrimSpace(query[start:end])
			out = append(out, cur)
		}
		cur = statement{}
		start = end + 1
	}
	for i := 0; i < len(query); i++ {
		ch := query[i]
		switch {
		case ch == '\'' || ch == '"' || ch == '`' || ch == '[':
			closing := ch
			if ch == '[' {
				closing = ']'
			}
			if cur.keyword == "" {
				cur.keyword = "?"
			}
			for i++; i < len(query) && query[i] != closing; i++ {
			}
		case ch == '-' && i+1 < len(query) && query[i+1] == '-':
			for i < len(query) && query[i] != '\n' {
				i++
			}
		case ch == '/' && i+1 < len(query) && query[i+1] == '*':
			end := strings.Index(query[i+2:], "*/")
			if end < 0 {
				i = len(query)
			} else {
				i += end + 3
			}
		case ch == ';':
			flush(i)
		case ch == '$':
			j := i + 1
			for j < len(query) && query[j] >= '0' && query[j] <= '9' {
				j++
			}
			if n, err := strconv.Atoi(query[i+1 : j]); err == nil && n > cur.params {
				cur.params = n
			}
			i = j - 1
		case isLetter(ch):
			j := i + 1
			for j < len(query) && (isLetter(query[j]) || query[j] == '_' || query[j] >= '0' && query[j] <= '9') {
				j++
			}
			if cur.keyword == "" {
				cur.keyword = strings.ToUpper(query[i:j])
			}
			i = j - 1
		case ch > ' ' && ch != '(' && cur.keyword == "":
			cur.keyword = "?"
		}
	}
	if start < len(query) {
		flush(len(query))
	}
	return out
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
