package push

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/segz7448/novabase"
	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/plugins/inbox"
)

func TestConcurrentDedupePerDevice(t *testing.T) {
	f := setup(t)
	web := newTestSub(t)
	srv := newPushServer(t, web)
	subscribe(t, f, srv, web)
	second := newTestSub(t)
	code, payload := do(t, f, "POST", Base+"/subscriptions", f.userToken, map[string]any{"endpoint": srv.srv.URL + "/second", "keys": map[string]string{"p256dh": second.pubB64, "auth": second.authB64}})
	if code != 200 {
		t.Fatalf("second install %d %v", code, payload)
	}
	in := SendInput{Collection: "users", Recipient: f.user.Id, Title: "two devices"}
	var wg sync.WaitGroup
	results := make(chan Summary, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := Send(f.app, in, "shared-key")
			if err != nil {
				t.Error(err)
			}
			results <- out
		}()
	}
	wg.Wait()
	close(results)
	var job string
	created := 0
	for out := range results {
		if job != "" && out.ID != job {
			t.Fatalf("multiple jobs: %q %q", job, out.ID)
		}
		job = out.ID
		if !out.Replayed {
			created++
		}
		if out.Pending != 2 || out.Deliveries[0].Subscription == out.Deliveries[1].Subscription {
			t.Fatalf("want 2 distinct devices: %+v", out)
		}
	}
	if created != 1 {
		t.Fatalf("created %d jobs", created)
	}
	in.Title = "changed"
	if _, err := Send(f.app, in, "shared-key"); !errors.Is(err, errConflict) {
		t.Fatalf("changed content %v", err)
	}
	first, err := nextClaim(f.app, time.Now().UnixMilli())
	if err != nil || first.ID == "" {
		t.Fatalf("first claim %v", err)
	}
	next, err := nextClaim(f.app, time.Now().UnixMilli())
	if err != nil || next.ID == first.ID || next.ID == "" {
		t.Fatalf("second claim %v", err)
	}
}

func TestInboxCommitAndLeaseRecoverAcrossBoot(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	notice := inbox.PublishInput{Collection: "users", Recipient: f.user.Id, Kind: "test", Title: "notice"}
	err := f.app.RunInTransaction(func(tx core.App) error {
		if _, _, err := inbox.Publish(tx, notice, "rolled-back"); err != nil {
			return err
		}
		return fmt.Errorf("rollback")
	})
	if err == nil {
		t.Fatal("expected rollback")
	}
	if found, err := workOne(context.Background(), f.app); err != nil || found {
		t.Fatalf("rolled back inbox caused dispatch")
	}
	if _, dup, err := inbox.Publish(f.app, notice, "stable"); err != nil || dup {
		t.Fatalf("inbox publish %v %v", dup, err)
	}
	if _, dup, err := inbox.Publish(f.app, notice, "stable"); err != nil || !dup {
		t.Fatalf("inbox replay %v %v", dup, err)
	}
	ts := time.Now().UnixMilli()
	first, err := nextClaim(f.app, ts)
	if err != nil || first.ID == "" {
		t.Fatalf("claim %+v %v", first, err)
	}
	// The provider accepted the first attempt, then the process died before
	// recording the response. Replay keeps the delivery ID and records ambiguity.
	if res := transmit(context.Background(), f.app, first); res.Status != StatusAccepted {
		t.Fatalf("first send: %+v", res)
	}
	path := f.app.DataDir()
	if err = f.app.ResetBootstrapState(); err != nil {
		t.Fatal(err)
	}
	restarted := novabase.NewWithConfig(novabase.Config{DefaultDataDir: path, HideStartBanner: true})
	inbox.Register(restarted)
	Register(restarted)
	if err = restarted.Bootstrap(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.ResetBootstrapState() })
	restarted.Store().Set("novabase.push.http", srv.srv.Client())
	next, err := nextClaim(restarted, ts+45001)
	if err != nil || next.ID != first.ID || next.Generation != 2 || !next.Ambiguous {
		t.Fatalf("expired lease not recovered: %+v %v", next, err)
	}
	if err := completeClaim(restarted, first, DeliveryResult{Status: StatusFailed}, ts+45002); err != nil {
		t.Fatal(err)
	} // stale completion must not commit
	if res := transmit(context.Background(), restarted, next); res.Status != StatusAccepted {
		t.Fatalf("recovered send: %+v", res)
	} else if err := completeClaim(restarted, next, res, ts+45003); err != nil {
		t.Fatal(err)
	}
	got := srv.received()
	if len(got) != 2 || got[0]["deliveryId"] != first.ID || got[1]["deliveryId"] != first.ID {
		t.Fatalf("delivery ID changed: %v", got)
	}
	var states []string
	if err := restarted.DB().NewQuery(`SELECT status FROM ` + attemptTable + ` WHERE delivery={:id} ORDER BY generation`).Bind(dbx.Params{"id": first.ID}).Column(&states); err != nil || fmt.Sprint(states) != "[unknown accepted]" {
		t.Fatalf("attempts %v %v", states, err)
	}
}

func TestTTLZeroAndRestorePause(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	subscribe(t, f, srv, sub)
	zero := 0
	in := SendInput{Collection: "users", Recipient: f.user.Id, Title: "immediate", TTL: &zero}
	out, err := Send(f.app, in, "immediate")
	if err != nil {
		t.Fatal(err)
	}
	srv.status = 503
	drainOne(t, f.app)
	if srv.headers[0].Get("TTL") != "0" {
		t.Fatalf("TTL was not zero: %v", srv.headers)
	}
	out = Summary{ID: out.ID}
	if err := summarize(f.app, &out); err != nil || out.Failed != 1 || out.Pending != 0 {
		t.Fatalf("immediate push retried: %+v %v", out, err)
	}
	another, err := Send(f.app, in, "not-on-restart")
	if err != nil {
		t.Fatal(err)
	}
	if err := initOutbox(f.app); err != nil {
		t.Fatal(err)
	} // same schema and bootstrap recovery code
	another = Summary{ID: another.ID}
	if err := summarize(f.app, &another); err != nil || another.Expired != 1 {
		t.Fatalf("ephemeral job survived boot: %+v %v", another, err)
	}
	if err := os.WriteFile(filepath.Join(f.app.DataDir(), restorePauseFile), nil, 0600); err != nil {
		t.Fatal(err)
	}
	in.TTL = nil
	if _, err := Send(f.app, in, "paused"); err != nil {
		t.Fatal(err)
	}
	if found, err := workOne(context.Background(), f.app); err != nil || found {
		t.Fatalf("restore pause was ignored")
	}
	if code, _ := do(t, f, "POST", Base+"/test", f.adminToken, map[string]string{"subscription": out.Deliveries[0].Subscription}); code != http.StatusServiceUnavailable {
		t.Fatalf("test bypassed pause: %d", code)
	}
	if err := os.Remove(filepath.Join(f.app.DataDir(), restorePauseFile)); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.status = 0
	srv.mu.Unlock()
	drainOne(t, f.app)
	if ttl := srv.headers[1].Get("TTL"); ttl != "86400" && ttl != "86399" {
		t.Fatalf("missing ttl default: %v", srv.headers)
	}
}

func TestVapidBindingAndUnifiedPushContract(t *testing.T) {
	f := setup(t)
	sub := newTestSub(t)
	srv := newPushServer(t, sub)
	_, key := do(t, f, "GET", Base+"/vapid-key", "", nil)
	old := key["publicKey"].(string)
	if code, _ := do(t, f, "POST", Base+"/subscriptions", f.userToken, map[string]any{"provider": "unifiedpush", "endpoint": srv.srv.URL, "applicationServerKey": old, "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}}); code != 400 {
		t.Fatalf("unapproved distributor %d", code)
	}
	t.Setenv("NB_PUSH_UNIFIED_ORIGINS", "https://127.0.0.1") // the fake client below is the only transport allowing fixture loopback
	f.app.Store().Set("novabase.push.http", srv.srv.Client())
	body := map[string]any{"provider": "unifiedpush", "endpoint": srv.srv.URL, "applicationServerKey": old, "keys": map[string]string{"p256dh": sub.pubB64, "auth": sub.authB64}}
	code, out := do(t, f, "POST", Base+"/subscriptions", f.userToken, body)
	if code != 200 {
		t.Fatalf("subscribe: %d %v", code, out)
	}
	_, rotated := do(t, f, "POST", Base+"/vapid/rotate", f.adminToken, map[string]any{})
	if rotated["publicKey"] == old || rotated["publicKey"] == nil {
		t.Fatalf("did not rotate: %v", rotated)
	}
	if _, err := Send(f.app, SendInput{Collection: "users", Recipient: f.user.Id, Title: "encrypted pilot"}, "u-p"); err != nil {
		t.Fatal(err)
	}
	drainOne(t, f.app)
	if len(srv.headers) != 1 || !strings.Contains(srv.headers[0].Get("Authorization"), ",k="+old) {
		t.Fatalf("rotated send not bound to original VAPID key")
	}
}

func TestPushEgressRejectsNonPublic(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.10.0.33", "169.254.169.254", "192.168.1.20", "100.97.0.8", "::1", "::ffff:192.168.1.1", "fd12::1", "64:ff9b::a9fe:a9fe", "2002:7f00:0001::"} {
		if publicIP(net.ParseIP(s)) {
			t.Errorf("accepted non-public address %s", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "2606:4700:4700::1111"} {
		if !publicIP(net.ParseIP(s)) {
			t.Errorf("public address rejected %s", s)
		}
	}
}
