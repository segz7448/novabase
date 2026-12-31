package sqlitereplica

import (
	"database/sql"
	"net/url"
	"strings"
	"testing"
)

func TestURIPathWindowsDrive(t *testing.T) {
	for in, want := range map[string]string{"C:/data/data.db": "/C:/data/data.db", "/srv/data.db": "/srv/data.db"} {
		if got := URIPath(in); got != want {
			t.Fatalf("URIPath(%q) = %q, want %q", in, got, want)
		}
	}
	// SQLite must not read the drive letter as a URI authority.
	uri := (&url.URL{Scheme: "file", Path: URIPath("C:/missing/data.db"), RawQuery: "mode=ro"}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Ping(); err != nil && strings.Contains(err.Error(), "authority") {
		t.Fatalf("drive letter parsed as authority: %v", err)
	}
}
