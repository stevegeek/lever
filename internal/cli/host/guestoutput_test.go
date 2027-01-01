package host

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// cappedFake answers like proc.FakeRunner but honours the context's output
// cap the way proc.RealRunner does, and records each cap it saw.
type cappedFake struct {
	*proc.FakeRunner
	caps []int
}

func newCappedFake() *cappedFake { return &cappedFake{FakeRunner: proc.NewFakeRunner()} }

func (f *cappedFake) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	n, _ := proc.OutputLimit(ctx)
	f.caps = append(f.caps, n)
	res, err := f.FakeRunner.Run(ctx, env, name, args...)
	if n > 0 && (len(res.Stdout) > n || len(res.Stderr) > n) {
		return proc.Result{Stdout: res.Stdout[:min(n, len(res.Stdout))], Stderr: res.Stderr[:min(n, len(res.Stderr))], Code: -1},
			fmt.Errorf("%s: %w", name, proc.ErrOutputLimit)
	}
	return res, err
}

func (f *cappedFake) onlySmallCaps(t *testing.T) {
	t.Helper()
	for i, n := range f.caps {
		if n != smallGuestOutputLimit {
			t.Fatalf("call %d (%s) ran with cap %d, want %d", i, f.Calls[i].Argv(), n, smallGuestOutputLimit)
		}
	}
}

// doctor's guest clock read past its cap is a clock not checked.
func TestCheckGuestClockIsCapped(t *testing.T) {
	f := newCappedFake()
	f.Script("date -u +%s", proc.Result{Stdout: "1\n" + strings.Repeat(" ", smallGuestOutputLimit)})
	r := checkGuestClock(context.Background(), f, time.Now)
	if !strings.Contains(r.detail, "not checked") {
		t.Fatalf("flood: %+v", r)
	}
	f.onlySmallCaps(t)
}
