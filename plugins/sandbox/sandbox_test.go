package sandbox

import (
	"context"
	"strings"
	"testing"
)

func run(t *testing.T, req Request) *Result {
	t.Helper()
	if err := Available(); err != nil {
		t.Skip(err)
	}
	r, err := Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSandbox(t *testing.T) {
	r := run(t, Request{Argv: []string{"sh", "-c", "echo hi; id -u; ls /home /etc 2>&1 | head -3; ls /work"}, Files: map[string]string{"a.txt": "x"}})
	if r.ExitCode != 0 || !strings.HasPrefix(r.Stdout, "hi") || !strings.Contains(r.Stdout, "a.txt") {
		t.Fatalf("basic: %+v", r)
	}
	r = run(t, Request{Argv: []string{"sh", "-c", "sleep 5"}, Timeout: 1})
	if !r.TimedOut {
		t.Fatalf("timeout: %+v", r)
	}
	r = run(t, Request{Argv: []string{"sh", "-c", "touch /usr/x"}})
	if r.ExitCode == 0 {
		t.Fatal("wrote to /usr")
	}
}
