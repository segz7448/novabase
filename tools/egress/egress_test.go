package egress

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDiagnosticsOnlyRetainOrigin(t *testing.T) {
	Record("GET", "https://fixture:synthetic-value@safe.example.test/fixture-path?fixture=synthetic-value", 0, errors.New("fixture failure contains synthetic-value"), time.Millisecond)
	items := Recent()
	var got *Call
	for i := range items {
		if items[i].Host == "safe.example.test" {
			got = &items[i]
			break
		}
	}
	if got == nil || got.URL != "https://safe.example.test" || strings.Contains(got.Error, "synthetic-value") {
		t.Fatal("unexpected fixture diagnostics", got)
	}
}
