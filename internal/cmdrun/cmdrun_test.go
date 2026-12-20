package cmdrun

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

func TestJudge(t *testing.T) {
	code := func(n int) *int { return &n }
	for name, tc := range map[string]struct {
		code     int
		oom      bool
		ran      time.Duration
		ending   string
		result   string
		by       string
		wantCode *int
	}{
		"zero":                           {0, false, time.Minute, "", Passed, EndedExit, code(0)},
		"one":                            {1, false, time.Minute, "", Failed, EndedExit, code(1)},
		"not found":                      {127, false, time.Second, "", Failed, EndedExit, code(127)},
		"killed":                         {137, false, time.Minute, "", Failed, EndedSignal, code(137)},
		"segfault":                       {139, false, time.Minute, "", Failed, EndedSignal, code(139)},
		"a child killed for memory":      {0, true, time.Minute, "", Failed, EndedOOM, nil},
		"killed for memory":              {137, true, time.Minute, "", Failed, EndedOOM, code(137)},
		"podman's timeout":               {-1, false, 10*time.Minute - 3*time.Second, "", Failed, EndedDeadline, nil},
		"podman's timeout as a byte":     {255, false, 10 * time.Minute, "", Failed, EndedDeadline, nil},
		"no status, long before it":      {-1, false, time.Minute, "", Unknown, EndedLost, nil},
		"255 of its own":                 {255, false, time.Minute, "", Failed, EndedExit, code(255)},
		"zero while being stopped":       {0, false, time.Minute, EndedStopped, Failed, EndedStopped, nil},
		"zero while at its deadline":     {0, false, time.Minute, EndedDeadline, Failed, EndedDeadline, nil},
		"finished before it was started": {0, false, -time.Second, "", Unknown, EndedLost, nil},
	} {
		got := Judge(Seen{ExitCode: tc.code, OOMKilled: tc.oom, StartedAt: start, FinishedAt: start.Add(tc.ran), Timeout: 10 * time.Minute, Ending: tc.ending, Attached: code(tc.code)}, start)
		if got.Result != tc.result || got.EndedBy != tc.by || (got.ExitCode == nil) != (tc.wantCode == nil) || got.ExitCode != nil && *got.ExitCode != *tc.wantCode {
			t.Errorf("%s: %+v", name, got)
		}
		if err := got.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, s := range map[string]Seen{
		"never started":   {FinishedAt: start},
		"no finish time":  {StartedAt: start},
		"nothing at all":  {},
		"Go's zero times": {StartedAt: time.Time{}, FinishedAt: time.Time{}},
	} {
		if got := Judge(s, start); got.Result != Unknown || got.ExitCode != nil || !got.FinishedAt.Equal(start) {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// A pass needs the attach's own record of status 0 beside podman's: with
// none, or another, the run is unknown; a container stopped from outside
// Lever is stopped whatever its status.
func TestJudgeNeedsTheAttachsStatus(t *testing.T) {
	code := func(n int) *int { return &n }
	seen := func(exit int, attached *int) Seen {
		return Seen{ExitCode: exit, StartedAt: start, FinishedAt: start.Add(time.Minute), Timeout: 10 * time.Minute, Attached: attached}
	}
	for name, tc := range map[string]struct {
		s          Seen
		result, by string
	}{
		"both zero":             {seen(0, code(0)), Passed, EndedExit},
		"no attach status":      {seen(0, nil), Unknown, EndedLost},
		"no status, a failure":  {seen(2, nil), Unknown, EndedLost},
		"the attach saw 1":      {seen(0, code(1)), Unknown, EndedLost},
		"the attach saw 0 of 2": {seen(2, code(0)), Failed, EndedExit},
		"stopped from outside":  {Seen{ExitCode: 0, StartedAt: start, FinishedAt: start.Add(time.Minute), Attached: code(0), StoppedByUser: true}, Failed, EndedStopped},
		"Lever's stop, no file": {Seen{ExitCode: 143, StartedAt: start, FinishedAt: start.Add(time.Minute), Ending: EndedStopped}, Failed, EndedStopped},
	} {
		got := Judge(tc.s, start)
		if got.Result != tc.result || got.EndedBy != tc.by {
			t.Errorf("%s: %+v", name, got)
		}
		if err := got.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A memory limit is only for a run the memory limit killed.
func TestCheckLimitBytes(t *testing.T) {
	r := Result{Result: Failed, EndedBy: EndedOOM, ExitCode: func() *int { c := 137; return &c }(), FinishedAt: start, LimitBytes: 8 << 30}
	if err := r.Check(); err != nil {
		t.Fatalf("oom with its limit: %v", err)
	}
	r.EndedBy = EndedExit
	if r.Check() == nil {
		t.Fatal("a limit on a run that exited was accepted")
	}
	r.EndedBy, r.LimitBytes = EndedOOM, -1
	if r.Check() == nil {
		t.Fatal("a negative limit was accepted")
	}
}

func TestCheckRefusesAForgedPass(t *testing.T) {
	zero, one := 0, 1
	for name, r := range map[string]Result{
		"passed, no code":        {Result: Passed, EndedBy: EndedExit, FinishedAt: start},
		"passed, code 1":         {Result: Passed, ExitCode: &one, EndedBy: EndedExit, FinishedAt: start},
		"passed at its deadline": {Result: Passed, EndedBy: EndedDeadline, FinishedAt: start},
		"passed but lost":        {Result: Passed, EndedBy: EndedLost, FinishedAt: start},
		"code 0 at its deadline": {Result: Failed, ExitCode: &zero, EndedBy: EndedDeadline, FinishedAt: start},
		"code 0, out of memory":  {Result: Failed, ExitCode: &zero, EndedBy: EndedOOM, FinishedAt: start},
		"failed with 0":          {Result: Failed, ExitCode: &zero, EndedBy: EndedExit, FinishedAt: start},
		"no finish":              {Result: Passed, ExitCode: &zero, EndedBy: EndedExit},
		"no reason":              {Result: Passed, ExitCode: &zero, FinishedAt: start},
	} {
		if r.Check() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestJoinOutput(t *testing.T) {
	head := bytes.Repeat([]byte("h"), OutputKeep)
	if got := JoinOutput([]byte("a\n"), nil); string(got) != "a\n" {
		t.Errorf("%q", got)
	}
	whole := JoinOutput(head, bytes.Repeat([]byte("t"), OutputKeep))
	if len(whole) != 2*OutputKeep || bytes.Contains(whole, []byte(OutputCut)) {
		t.Errorf("an output that fits was cut: %d bytes", len(whole))
	}
	cut := JoinOutput(head, append([]byte("X"), bytes.Repeat([]byte("t"), OutputKeep)...))
	if len(cut) != 2*OutputKeep+len(OutputCut) || bytes.Contains(cut, []byte("X")) || !bytes.HasPrefix(cut[OutputKeep:], []byte(OutputCut)) {
		t.Errorf("cut output: %d bytes", len(cut))
	}
}

func TestCheckCommand(t *testing.T) {
	for _, ok := range [][]string{{"make", "test"}, {"sh", "-c", "set -e\n\tmake test"}, {"x", ""}, {"/bin/prüf"}} {
		if err := CheckCommand(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range [][]string{nil, {""}, {"a\nb"}, {"a", "\x00"}, {"a", "\x1b[m"}, {"a", "\r"}, make([]string, MaxArgs+1), {"a", strings.Repeat("x", MaxBytes)}} {
		if CheckCommand(bad) == nil {
			t.Errorf("%.40q was accepted", bad)
		}
	}
}
