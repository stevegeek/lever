package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

var listNow = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func testRuntime(t *testing.T, fr *proc.FakeRunner) *Runtime {
	t.Helper()
	c := testConfig(t)
	c.Runner = fr
	c.LockDir, c.InstructionsDir = t.TempDir(), t.TempDir()
	c.Now = func() time.Time { return listNow }
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func cid(c byte) string { return strings.Repeat(string(c), 64) }

func psJSON(rows ...string) string { return "[" + strings.Join(rows, ",") + "]" }

func psElem(id, name, state, status string, labels map[string]string) string {
	var l []string
	for k, v := range labels {
		l = append(l, fmt.Sprintf("%q:%q", k, v))
	}
	return fmt.Sprintf(`{"Id":%q,"Names":[%q],"State":%q,"Status":%q,"ExitCode":0,"Labels":{%s},"Mounts":["/x"]}`,
		id, name, state, status, strings.Join(l, ","))
}

func lbl(rec Record) map[string]string {
	return map[string]string{LabelInstance: testInstance, LabelAgent: rec.Name, LabelRecord: rec.ID, LabelStart: rec.StartID}
}

func TestListTwoAgentsAndForeign(t *testing.T) {
	fr := proc.NewFakeRunner()
	r := testRuntime(t, fr)
	a, b, c := testRecord("alpha"), testRecord("beta"), testRecord("gamma")
	b.ID = "11111111111111111111111111111111"
	c.ID = "22222222222222222222222222222222"
	a.Activity, a.ActivityAt = agentrt.ActivityWorking, listNow.Add(-time.Minute)
	b.Activity, b.ActivityAt = agentrt.ActivityIdle, listNow.Add(-time.Minute)
	b.StartedAt = listNow.Add(-time.Hour)
	c.Desired = DesiredSuspended
	for _, rec := range []Record{a, b, c} {
		if err := r.c.Store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	foreign := lbl(c)
	delete(foreign, LabelInstance)
	fr.Script("timeout", proc.Result{Stdout: psJSON(
		psElem(cid('a'), "proj--alpha", "running", "Up 6 seconds", lbl(a)),
		psElem(cid('b'), "proj--beta", "exited", "Exited (1) 4 minutes ago", lbl(b)),
		// Without the instance label: not Lever's, even with a matching name
		// and record label.
		psElem(cid('c'), "proj--gamma", "running", "Up 1 hour", foreign),
		// No record: not an agent.
		psElem(cid('d'), "proj--delta", "running", "Up 1 hour", map[string]string{LabelInstance: testInstance}),
	)})
	got, err := r.List(context.Background(), "ignored")
	if err != nil {
		t.Fatal(err)
	}
	want := []agentrt.Agent{
		{Slug: "alpha", Phase: agentrt.PhaseRunning, Activity: agentrt.ActivityWorking, ContainerStatus: "Up 6 seconds",
			Image: a.Image, ContainerID: cid('a'), LastActivityEvent: a.ActivityAt},
		{Slug: "beta", Phase: agentrt.PhaseError, ContainerStatus: "Exited (1) 4 minutes ago", Image: b.Image,
			LastActivityEvent: b.ActivityAt, StartedAt: b.StartedAt},
		{Slug: "gamma", Phase: agentrt.PhaseSuspended, Image: c.Image},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("List:\n got %+v\nwant %+v", got, want)
	}
	if len(fr.Calls) != 1 {
		t.Fatalf("calls = %d, want one podman ps", len(fr.Calls))
	}
	call := fr.Calls[0]
	if call.Name != "timeout" || !slices.Equal(call.Args[2:], append([]string{"podman"}, psArgv(testInstance)...)) {
		t.Fatalf("call = %q", call.Argv())
	}
}

func TestListStalledAfterStallAfter(t *testing.T) {
	fr := proc.NewFakeRunner()
	r := testRuntime(t, fr)
	rec := testRecord("alpha")
	rec.Activity, rec.ActivityAt = agentrt.ActivityWorking, listNow.Add(-16*time.Minute)
	if err := r.c.Store.Put(rec); err != nil {
		t.Fatal(err)
	}
	fr.Script("timeout", proc.Result{Stdout: psJSON(psElem(cid('a'), "proj--alpha", "running", "Up 1 hour", lbl(rec)))})
	list := func() string {
		got, err := r.List(context.Background(), "")
		if err != nil || len(got) != 1 {
			t.Fatalf("List = %+v, %v", got, err)
		}
		return got[0].Activity
	}
	if a := list(); a != agentrt.ActivityStalled {
		t.Fatalf("activity = %q, want stalled", a)
	}
	r.Touch("alpha", listNow.Add(-time.Minute))
	if a := list(); a != agentrt.ActivityWorking {
		t.Fatalf("after a heartbeat: %q", a)
	}
	r.Touch("alpha", listNow.Add(-time.Hour)) // older: ignored
	if a := list(); a != agentrt.ActivityWorking {
		t.Fatalf("after an older heartbeat: %q", a)
	}
}

func TestListFailures(t *testing.T) {
	rec := testRecord("alpha")
	for name, tc := range map[string]struct {
		res  proc.Result
		err  error
		want error
	}{
		"output over the cap":  {res: proc.Result{Stdout: "[" + strings.Repeat(" ", psOutputLimit) + "]"}},
		"runner output limit":  {res: proc.Result{Code: -1}, err: proc.ErrOutputLimit, want: proc.ErrOutputLimit},
		"guest timeout":        {res: proc.Result{Code: 124}, err: errors.New("exit status 124"), want: jail.ErrProbeTimedOut},
		"podman fails":         {res: proc.Result{Code: 125}, err: errors.New("exit status 125")},
		"not json":             {res: proc.Result{Stdout: "Error: boom"}},
		"short container id":   {res: proc.Result{Stdout: psJSON(psElem("abc", "proj--alpha", "running", "Up", lbl(rec)))}},
		"id looks like a flag": {res: proc.Result{Stdout: psJSON(psElem("--rm", "proj--alpha", "running", "Up", lbl(rec)))}},
		"uppercase hex id":     {res: proc.Result{Stdout: psJSON(psElem(strings.Repeat("A", 64), "proj--alpha", "running", "Up", lbl(rec)))}},
	} {
		t.Run(name, func(t *testing.T) {
			fr := &errRunner{FakeRunner: proc.NewFakeRunner(), res: tc.res, err: tc.err}
			r := testRuntime(t, fr.FakeRunner)
			r.c.Runner = fr
			if err := r.c.Store.Put(rec); err != nil {
				t.Fatal(err)
			}
			_, err := r.List(context.Background(), "")
			if err == nil {
				t.Fatal("List succeeded")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestListEmptyAndBadRecords(t *testing.T) {
	fr := proc.NewFakeRunner()
	r := testRuntime(t, fr)
	for _, out := range []string{"", "null", "[]", "\n"} {
		fr.Script("timeout", proc.Result{Stdout: out})
		got, err := r.List(context.Background(), "")
		if err != nil || len(got) != 0 {
			t.Fatalf("ps %q: %+v, %v", out, got, err)
		}
	}
	if err := writeRaw(r.c.Store, "{broken"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.List(context.Background(), ""); err == nil {
		t.Fatal("List read a broken records file")
	}
}

// The context List gives the runner carries the output cap and a deadline
// within the ps timeout.
func TestListBoundsTheCall(t *testing.T) {
	cr := &ctxRunner{FakeRunner: proc.NewFakeRunner()}
	cr.Script("timeout", proc.Result{Stdout: "[]"})
	r := testRuntime(t, cr.FakeRunner)
	r.c.Runner = cr
	if _, err := r.List(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if n, ok := proc.OutputLimit(cr.ctx); !ok || n != psOutputLimit {
		t.Fatalf("output limit = %d, %v", n, ok)
	}
	d, ok := cr.ctx.Deadline()
	if !ok || time.Until(d) > psTimeout {
		t.Fatalf("deadline = %v, %v", d, ok)
	}
}

type errRunner struct {
	*proc.FakeRunner
	res proc.Result
	err error
}

func (e *errRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	_, _ = e.FakeRunner.Run(ctx, env, name, args...)
	return e.res, e.err
}

type ctxRunner struct {
	*proc.FakeRunner
	ctx context.Context
}

func (c *ctxRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	c.ctx = ctx
	return c.FakeRunner.Run(ctx, env, name, args...)
}
