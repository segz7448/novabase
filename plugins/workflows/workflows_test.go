package workflows

import (
	"strings"
	"testing"
)

func TestDefinitionValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps []step
		valid bool
	}{
		{"valid", []step{{Name: "lookup", Kind: "function", Target: "fetch"}, {Name: "timer", Kind: "wait", Seconds: 15}, {Name: "review", Kind: "approval"}, {Name: "publish", Kind: "queue", Target: "jobs.report"}}, true},
		{"duplicate", []step{{Name: "review", Kind: "approval"}, {Name: "review", Kind: "approval"}}, false},
		{"timer", []step{{Name: "x", Kind: "wait", Seconds: 30*24*3600 + 1}}, false},
		{"reserved", []step{{Name: "x", Kind: "queue", Target: "__nb_internal.system"}}, false},
		{"target", []step{{Name: "x", Kind: "function", Target: "../y"}}, false},
		{"attempts", []step{{Name: "x", Kind: "function", Target: "y", Attempts: 9}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := definition{Name: "test", Steps: tc.steps}
			if d.validate() != tc.valid {
				t.Fatalf("validation mismatch: %+v", d)
			}
			if tc.valid && d.Steps[0].Attempts != 3 {
				t.Fatal("default retry budget missing")
			}
		})
	}
	if validOutput(`{"invalid":`) || validOutput(`"`+strings.Repeat("x", maxOutput)+`"`) || !validOutput(`null`) {
		t.Fatal("output guard mismatch")
	}
}
