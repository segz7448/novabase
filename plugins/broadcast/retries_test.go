package broadcast

import (
	"errors"
	"testing"
	"time"

	"github.com/segz7448/novabase/core"
)

func TestRetryPersistenceScopeAndExpiry(t *testing.T) {
	app, _ := setup(t)
	now := time.Now().Truncate(time.Second)
	save := func(scope, digest, candidate string, at time.Time) (string, error) {
		var id string
		err := app.RunInTransaction(func(tx core.App) error {
			var err error
			id, err = registerRetry(tx, "channel", scope, "same-key", digest, candidate, at)
			return err
		})
		return id, err
	}
	check := func(scope, digest, candidate string, at time.Time, expected string, wantErr error) {
		t.Helper()
		id, err := save(scope, digest, candidate, at)
		if id != expected || !errors.Is(err, wantErr) {
			t.Fatalf("id=%q, err=%v; want id=%q err=%v", id, err, expected, wantErr)
		}
	}
	check("user-a", "payload", "first", now, "first", nil)
	check("user-b", "payload", "second", now, "second", nil)
	check("user-a", "payload", "ignored", now.Add(time.Hour), "first", nil)
	check("user-a", "other", "ignored", now.Add(time.Hour), "", errRetryMismatch)
	check("user-a", "other", "third", now.Add(retryTTL), "third", nil)
	if err := pruneRetries(app, now.Add(retryTTL)); err != nil {
		t.Fatal(err)
	}
	check("user-a", "other", "ignored", now.Add(retryTTL), "third", nil)
	check("user-b", "other", "fourth", now.Add(retryTTL), "fourth", nil)
}
