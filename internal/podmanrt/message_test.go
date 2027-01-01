package podmanrt

import (
	"cmp"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// paneRunner scripts the three commands a delivery runs: podman ps, the
// readiness wait and the delivery exec. It tells them apart by argv, and
// records, per container id, how many deliveries overlap.
type paneRunner struct {
	ps      string
	ready   func(id string) (proc.Result, error) // nil: "ready"
	deliver func(id string) (proc.Result, error) // nil: exit 0
	// question is what a look at the screen says; "": none.
	question string
	hold     time.Duration // how long a delivery exec takes

	mu         sync.Mutex
	calls      []proc.Call
	inFlight   map[string]int
	maxOverlap map[string]int
	together   int // most deliveries running at once, all containers
	running    int
}

func newPaneRunner(ps string) *paneRunner {
	return &paneRunner{ps: ps, inFlight: map[string]int{}, maxOverlap: map[string]int{}}
}

func (p *paneRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return p.RunStdin(ctx, nil, env, name, args...)
}
func (p *paneRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return p.RunStdin(ctx, nil, env, name, args...)
}

func (p *paneRunner) RunStdin(ctx context.Context, stdin io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	p.mu.Lock()
	p.calls = append(p.calls, proc.Call{Name: name, Args: args, Stdin: string(in)})
	p.mu.Unlock()
	switch {
	case slices.Contains(args, "ps"):
		return proc.Result{Stdout: p.ps}, nil
	case slices.Contains(args, "lever-deliver"):
		id := args[slices.Index(args, "--user")+2]
		p.mu.Lock()
		p.inFlight[id]++
		p.maxOverlap[id] = max(p.maxOverlap[id], p.inFlight[id])
		p.running++
		p.together = max(p.together, p.running)
		p.mu.Unlock()
		select {
		case <-time.After(p.hold):
		case <-ctx.Done():
		}
		p.mu.Lock()
		p.inFlight[id]--
		p.running--
		p.mu.Unlock()
		if p.deliver != nil {
			return p.deliver(id)
		}
		return proc.Result{}, nil
	case slices.Contains(args, "lever-question"):
		return proc.Result{Stdout: cmp.Or(p.question, "none\n")}, nil
	case slices.Contains(args, "exec"):
		id := args[slices.Index(args, "--user")+2]
		if p.ready != nil {
			return p.ready(id)
		}
		return proc.Result{Stdout: "ready\n"}, nil
	}
	return proc.Result{Code: 1}, errors.New("unscripted")
}

func (p *paneRunner) count(pred func(proc.Call) bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		if pred(c) {
			n++
		}
	}
	return n
}

func isDeliver(c proc.Call) bool { return slices.Contains(c.Args, "lever-deliver") }
func isExec(c proc.Call) bool    { return slices.Contains(c.Args, "exec") }

func msgRuntime(t *testing.T, pr *paneRunner, recs ...Record) *Runtime {
	t.Helper()
	c := testConfig(t)
	c.Runner = pr
	c.LockDir, c.InstructionsDir = t.TempDir(), t.TempDir()
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if err := r.c.Store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func runningPS(recs ...Record) string {
	var rows []string
	for i, rec := range recs {
		rows = append(rows, psElem(cid(byte('a'+i)), "proj--"+rec.Name, "running", "Up", lbl(rec)))
	}
	return psJSON(rows...)
}

func shortReady(t *testing.T) {
	t.Helper()
	w, res, pace := readyWindowMax, readyReserve, readyPace
	readyWindowMax, readyReserve, readyPace = 300*time.Millisecond, 100*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { readyWindowMax, readyReserve, readyPace = w, res, pace })
}

func TestMessageDelivers(t *testing.T) {
	rec := testRecord("worker")
	pr := newPaneRunner(runningPS(rec))
	r := msgRuntime(t, pr, rec)
	body := "hello\nworld $(id)"
	if err := r.Message(context.Background(), agentrt.MsgOpts{To: "agent:worker", Body: body, Interrupt: true}); err != nil {
		t.Fatal(err)
	}
	var d proc.Call
	for _, c := range pr.calls {
		if isDeliver(c) {
			d = c
		}
	}
	n := len(d.Args)
	if d.Stdin != body || d.Args[n-1] != "1" || !slices.Contains(d.Args, cid('a')) {
		t.Fatalf("delivery %q stdin %q", d.Args, d.Stdin)
	}
	if !regexp.MustCompile(`^lever-msg-[0-9a-f]{16}-[0-9]+$`).MatchString(d.Args[n-2]) {
		t.Fatalf("buffer %q", d.Args[n-2])
	}
	// The readiness wait and the paste both target the full container id.
	for _, c := range pr.calls {
		if isExec(c) && !slices.Contains(c.Args, cid('a')) {
			t.Fatalf("exec not by id: %q", c.Args)
		}
	}
}

func TestMessageNotRunning(t *testing.T) {
	stopped := testRecord("worker")
	stopped.Desired = DesiredSuspended
	pr := newPaneRunner(runningPS(stopped))
	r := msgRuntime(t, pr, stopped)
	err := r.Message(context.Background(), agentrt.MsgOpts{To: "agent:worker", Body: "x"})
	if !errors.Is(err, agentrt.ErrNotRunning) || len(pr.calls) != 0 {
		t.Fatalf("suspended record: %v, %d calls", err, len(pr.calls))
	}
	err = r.Message(context.Background(), agentrt.MsgOpts{To: "agent:nobody", Body: "x"})
	if !errors.Is(err, agentrt.ErrNotRunning) || len(pr.calls) != 0 {
		t.Fatalf("no record: %v, %d calls", err, len(pr.calls))
	}

	// Desired running, but the container is exited, missing, or another
	// record's: only podman ps runs, no exec.
	rec := testRecord("worker")
	other := rec
	other.ID = "99999999999999999999999999999999"
	for name, ps := range map[string]string{
		"exited":       psJSON(psElem(cid('a'), "proj--worker", "exited", "Exited (0)", lbl(rec))),
		"none":         psJSON(),
		"other record": runningPS(other),
	} {
		pr := newPaneRunner(ps)
		r := msgRuntime(t, pr, rec)
		err := r.Message(context.Background(), agentrt.MsgOpts{To: "worker", Body: "x"})
		if !errors.Is(err, agentrt.ErrNotRunning) || pr.count(isExec) != 0 {
			t.Fatalf("%s: %v, %d execs", name, err, pr.count(isExec))
		}
	}

	// The container went away between ps and the readiness wait.
	pr = newPaneRunner(runningPS(rec))
	pr.ready = func(string) (proc.Result, error) {
		return proc.Result{Code: 125, Stderr: "Error: no such container"}, errors.New("exit status 125")
	}
	r = msgRuntime(t, pr, rec)
	if err := r.Message(context.Background(), agentrt.MsgOpts{To: "worker", Body: "x"}); !errors.Is(err, agentrt.ErrNotRunning) || pr.count(isDeliver) != 0 {
		t.Fatalf("gone container: %v", err)
	}
}

func TestMessageNotReady(t *testing.T) {
	shortReady(t)
	rec := testRecord("worker")
	for name, ready := range map[string]func(string) (proc.Result, error){
		"pending":     func(string) (proc.Result, error) { return proc.Result{Stdout: "pending\n"}, nil },
		"pane gone":   func(string) (proc.Result, error) { return proc.Result{Stdout: "gone\n"}, nil },
		"no hook":     func(string) (proc.Result, error) { return proc.Result{Stdout: "nohook\n"}, nil },
		"probe fails": func(string) (proc.Result, error) { return proc.Result{Code: 4}, errors.New("exit status 4") },
		"junk":        func(string) (proc.Result, error) { return proc.Result{Stdout: "READY!"}, nil },
	} {
		pr := newPaneRunner(runningPS(rec))
		pr.ready = ready
		r := msgRuntime(t, pr, rec)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := r.Message(ctx, agentrt.MsgOpts{To: "worker", Body: "x"})
		cancel()
		if !errors.Is(err, agentrt.ErrNotReady) || pr.count(isDeliver) != 0 {
			t.Fatalf("%s: %v, %d deliveries", name, err, pr.count(isDeliver))
		}
	}

	// A container too slow to answer is told from a claude that is not ready.
	slow := newPaneRunner(runningPS(rec))
	slow.ready = func(string) (proc.Result, error) { return proc.Result{Code: 124}, errors.New("exit status 124") }
	sctx, scancel := context.WithTimeout(context.Background(), time.Second)
	defer scancel()
	err := msgRuntime(t, slow, rec).Message(sctx, agentrt.MsgOpts{To: "worker", Body: "x"})
	if !errors.Is(err, ErrNoAnswer) || !errors.Is(err, agentrt.ErrNotReady) || strings.Contains(err.Error(), "claude") {
		t.Fatalf("a slow container: %v", err)
	}

	// A question that comes before the start hook is named.
	asks := newPaneRunner(runningPS(rec))
	asks.ready = func(string) (proc.Result, error) { return proc.Result{Stdout: "pending\n"}, nil }
	asks.question = "question\n"
	actx, acancel := context.WithTimeout(context.Background(), time.Second)
	defer acancel()
	if err := msgRuntime(t, asks, rec).Message(actx, agentrt.MsgOpts{To: "worker", Body: "x"}); !errors.Is(err, agentrt.ErrQuestion) || asks.count(isDeliver) != 0 {
		t.Fatalf("a question before the hook: %v", err)
	}

	// Ready on the third wait: delivered.
	pr := newPaneRunner(runningPS(rec))
	var mu sync.Mutex
	n := 0
	pr.ready = func(string) (proc.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if n++; n < 3 {
			return proc.Result{Stdout: "pending\n"}, nil
		}
		return proc.Result{Stdout: "ready\n"}, nil
	}
	r := msgRuntime(t, pr, rec)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := r.Message(ctx, agentrt.MsgOpts{To: "worker", Body: "x"}); err != nil || n != 3 {
		t.Fatalf("%v after %d waits", err, n)
	}
}

func TestMessageDeliveryErrors(t *testing.T) {
	rec := testRecord("worker")
	for _, c := range []struct {
		code int
		want error
	}{
		{10, agentrt.ErrNotDelivered},
		{11, agentrt.ErrNotDelivered},
		{13, agentrt.ErrNotDelivered},
		{14, agentrt.ErrQuestion},
		{12, agentrt.ErrDeliveryUnknown},
		{1, agentrt.ErrDeliveryUnknown},
		{124, agentrt.ErrDeliveryUnknown},
	} {
		pr := newPaneRunner(runningPS(rec))
		pr.deliver = func(string) (proc.Result, error) {
			return proc.Result{Code: c.code, Stderr: "secret pane text"}, errors.New("exit status")
		}
		r := msgRuntime(t, pr, rec)
		err := r.Message(context.Background(), agentrt.MsgOpts{To: "worker", Body: "x"})
		if !errors.Is(err, c.want) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("exit %d: %v", c.code, err)
		}
		// Never retried, whatever the outcome.
		if pr.count(isDeliver) != 1 {
			t.Fatalf("exit %d: %d deliveries", c.code, pr.count(isDeliver))
		}
	}
}

func TestMessageRefusedBeforeAnyCall(t *testing.T) {
	rec := testRecord("worker")
	pr := newPaneRunner(runningPS(rec))
	r := msgRuntime(t, pr, rec)
	for name, o := range map[string]agentrt.MsgOpts{
		"user":       {To: "user:alice", Body: "x"},
		"bad name":   {To: "agent:../x", Body: "x"},
		"flag name":  {To: "-rf", Body: "x"},
		"empty body": {To: "worker", Body: ""},
		"too large":  {To: "worker", Body: strings.Repeat("x", maxMessageBody+1)},
	} {
		if err := r.Message(context.Background(), o); !errors.Is(err, agentrt.ErrNotDelivered) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if len(pr.calls) != 0 {
		t.Fatalf("%d calls", len(pr.calls))
	}
}

func TestMessageSerialPerAgentParallelAcross(t *testing.T) {
	a, b := testRecord("alpha"), testRecord("beta")
	b.ID = "11111111111111111111111111111111"
	pr := newPaneRunner(runningPS(a, b))
	pr.hold = 50 * time.Millisecond
	r := msgRuntime(t, pr, a, b)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 4; i++ {
		for _, to := range []string{"alpha", "beta"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs <- r.Message(context.Background(), agentrt.MsgOpts{To: "agent:" + to, Body: "m"})
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if pr.maxOverlap[cid('a')] != 1 || pr.maxOverlap[cid('b')] != 1 {
		t.Fatalf("deliveries to one agent overlapped: %v", pr.maxOverlap)
	}
	if pr.together < 2 {
		t.Fatalf("deliveries to two agents never ran together (%d)", pr.together)
	}
	if pr.count(isDeliver) != 8 {
		t.Fatalf("%d deliveries", pr.count(isDeliver))
	}
}

func TestMessageLockWaitHonoursDeadline(t *testing.T) {
	unlock, err := paneLock(context.Background(), "proj--worker")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	rec := testRecord("worker")
	pr := newPaneRunner(runningPS(rec))
	r := msgRuntime(t, pr, rec)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.Message(ctx, agentrt.MsgOpts{To: "worker", Body: "x"}); !errors.Is(err, agentrt.ErrNotDelivered) || len(pr.calls) != 0 {
		t.Fatalf("%v, %d calls", err, len(pr.calls))
	}
}

func TestBufferNamesUnique(t *testing.T) {
	re := regexp.MustCompile(`^lever-msg-[0-9a-f]{16}-[0-9]+$`)
	seen := make(map[string]bool, 10000)
	for i := 0; i < 10000; i++ {
		n := nextBufferName()
		if seen[n] || !re.MatchString(n) {
			t.Fatalf("buffer name %q (call %d)", n, i)
		}
		seen[n] = true
	}
}

// LiveContainer finds the agent's running container by its labels, as
// Message does: a container that only carries its name, another record's,
// or none is not running.
func TestLiveContainer(t *testing.T) {
	rec := testRecord("worker")
	r := msgRuntime(t, newPaneRunner(runningPS(rec)), rec)
	if id, err := r.LiveContainer(context.Background(), "worker"); err != nil || id != cid('a') {
		t.Fatalf("LiveContainer = %q, %v", id, err)
	}
	other := rec
	other.ID = "99999999999999999999999999999999"
	foreign := map[string]string{LabelInstance: "0123456789abcdef0123456789abcdef", LabelAgent: rec.Name, LabelRecord: rec.ID}
	for name, ps := range map[string]string{
		"another record": runningPS(other),
		"foreign":        psJSON(psElem(cid('b'), "proj--worker", "running", "Up", foreign)),
		"exited":         psJSON(psElem(cid('a'), "proj--worker", "exited", "Exited (0)", lbl(rec))),
		"none":           psJSON(),
	} {
		r := msgRuntime(t, newPaneRunner(ps), rec)
		if id, err := r.LiveContainer(context.Background(), "worker"); !errors.Is(err, agentrt.ErrNotRunning) || !errors.Is(err, jail.ErrNotRunning) || id != "" {
			t.Errorf("%s: %q, %v", name, id, err)
		}
	}
	if _, err := r.LiveContainer(context.Background(), "nobody"); !errors.Is(err, jail.ErrNotRunning) {
		t.Fatalf("no record: %v", err)
	}
}

// MinDeliverWait is enough for the readiness wait: a caller that
// gives a delivery that long gets at least one window to ask in, after the
// reserve for the paste. (Callers' own tests check they give no less.)
func TestMinDeliverWaitCoversTheReadinessWait(t *testing.T) {
	if MinDeliverWait < readyReserve+readyWindowMax {
		t.Fatalf("MinDeliverWait %v < reserve %v + window %v: a delivery on that deadline never asks", MinDeliverWait, readyReserve, readyWindowMax)
	}
}
