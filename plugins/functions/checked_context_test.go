package functions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dop251/goja"
)

func TestFunctionExecutionContextDoesNotInterruptNextRun(t *testing.T) {
	p := &plugin{}
	p.vms.New = func() any { return goja.New() }
	compile := func(src string) *fn {
		t.Helper()
		prog, err := goja.Compile("fixture", src, false)
		if err != nil {
			t.Fatal(err)
		}
		return &fn{prog: prog, timeout: 5 * time.Second}
	}
	loop := compile(`(function(ctx) { for (;;) {} })`)
	ok := compile(`(function(ctx) { return 7; })`)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := p.run(loop, ctx, nil); err == nil || (!errors.Is(err, context.DeadlineExceeded) && !strings.Contains(err.Error(), "execution canceled or timed out")) {
		t.Fatalf("caller deadline did not interrupt execution: %v", err)
	}
	if result, err := p.run(ok, context.Background(), nil); err != nil || result != int64(7) {
		t.Fatalf("next VM execution was interrupted: %#v, %v", result, err)
	}
}
