package passkeys

import (
	"github.com/segz7448/novabase/core"
	"testing"
)

func TestOriginAndCollectionConfiguration(t *testing.T) {
	for _, x := range []struct {
		origin, names string
		ok            bool
	}{
		{"", "", true}, {"http://localhost:8090", "users", true}, {"https://auth.example.test", "users,authors", true},
		{"http://auth.example.test", "users", false}, {"https://auth.example.test/", "users", false},
		{"https://auth.example.test?", "users", false}, {"https://127.0.0.1", "users", false},
		{"https://auth.example.test", "_superusers", false}, {"https://auth.example.test", "users,users", false},
		{"https://auth.example.test", "", false},
	} {
		app := core.NewBaseApp(core.BaseAppConfig{DataDir: t.TempDir()})
		if err := Register(app, x.origin, x.names); (err == nil) != x.ok {
			t.Errorf("origin %s names %s: %v", x.origin, x.names, err)
		}
	}
}
