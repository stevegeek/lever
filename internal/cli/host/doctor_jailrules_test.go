package host

import (
	"context"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

func TestCheckJailRules(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		ok   bool
	}{{"in place", 0, true}, {"not in place", 3, false}} {
		f := proc.NewFakeRunner()
		f.Script("timeout", proc.Result{Code: tc.code})
		r := checkJailRules(context.Background(), f)
		if len(f.Calls) != 1 || f.Calls[0].Name != "timeout" {
			t.Fatalf("calls %+v", f.Calls)
		}
		if r.ok != tc.ok {
			t.Errorf("%s: %+v", tc.name, r)
		}
		if !tc.ok && !strings.Contains(r.fix, "lever start") {
			t.Errorf("%s: the fix does not name lever start: %+v", tc.name, r)
		}
	}
}
