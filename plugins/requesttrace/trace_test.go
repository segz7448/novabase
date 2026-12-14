package requesttrace

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/segz7448/novabase/core"
	"github.com/segz7448/novabase/tools/router"
)

func TestSamplingLinksOnlyTrustedContext(t *testing.T) {
	const sampled = uint64(1) << 32
	r := &recorder{probability: sampled, jobs: make(chan span, 4)}
	req := httptest.NewRequest("POST", "/api/demo/private-token?password=secret", strings.NewReader("private"))
	req.Header.Set(Header, strings.Repeat("a", 32))
	req.Pattern = "POST /api/demo/{id}"
	w := httptest.NewRecorder()
	ev := &core.RequestEvent{Event: router.Event{Request: req, Response: w}}
	if err := r.middleware(ev); err != nil {
		t.Fatal(err)
	}
	root := <-r.jobs
	if root.Trace == strings.Repeat("a", 32) || root.Trace != w.Header().Get(Header) || root.Name != "POST /api/demo/{id}" || root.Status != 200 {
		t.Fatalf("invalid root: %+v", root)
	}
	ctx, done := Start(ev.Request.Context(), "queue", 2)
	_, childDone := Start(ctx, "queue-webhook", 2)
	childDone(503)
	childDone(204)
	done(500)
	child, parent := <-r.jobs, <-r.jobs
	if child.Trace != root.Trace || parent.Parent != root.ID || child.Parent != parent.ID || child.Status != 503 || len(r.jobs) != 0 {
		t.Fatal("broken span ancestry or duplicate completion")
	}
	if token := TokenFrom(Attach(context.Background(), ev.App, Token{Trace: "untrusted", Span: root.ID})); token.Trace != "" {
		t.Fatal("attached invalid persisted token")
	}
}

func TestBoundedBufferAndZeroSample(t *testing.T) {
	r := &recorder{jobs: make(chan span, 1)}
	req := httptest.NewRequest("GET", "/api/health", nil)
	w := httptest.NewRecorder()
	ev := &core.RequestEvent{Event: router.Event{Request: req, Response: w}}
	if err := r.middleware(ev); err != nil {
		t.Fatal(err)
	}
	if w.Header().Get(Header) != "" || len(r.jobs) != 0 {
		t.Fatal("zero sample rate recorded a request")
	}
	r.record(span{})
	r.record(span{})
	if len(r.jobs) != 1 || r.drops.Load() != 1 {
		t.Fatal("buffer did not enforce its limit")
	}
}
