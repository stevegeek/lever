package podmanrt

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

const testToken = "sk-ant-oat01-TESTSECRET"

// fakeContainer is one container in the fake guest.
type fakeContainer struct {
	id, name, state string
	exitCode        int
	labels          map[string]string
	// A command run's end, as podman's state shows it.
	oom, byUser       bool
	started, finished time.Time
}

// fakeGuest is a scripted guest: it keeps containers, answers podman and the
// jail's fixed scripts, records every call as the inner argv (the guest
// timeout stripped), and fails the step fail names.
type fakeGuest struct {
	t          *testing.T
	mu         sync.Mutex
	calls      []call
	containers map[string]*fakeContainer
	next       byte
	fail       map[string]int // step -> exit status
	stderr     map[string]string
	// keepAfterStop leaves a stopped container in place (a removal podman
	// claimed but did not do).
	keepAfterRm bool
	// resolveTo answers the in-tree resolve of a tree-relative path with
	// another real path (a symbolic link on the way).
	resolveTo map[string]string
	// resolveFail fails the in-tree resolve of a tree-relative path with
	// an exit status (22: it cannot be entered, as for a missing one).
	resolveFail map[string]int
	// pids are the answers to the reads of a container's pid, the last one
	// repeated; unset: 4242.
	pids []string
	// rules4 and rules6, when set, are the read-back of a container's rules
	// in place of what was installed.
	rules4, rules6 string
	installed      map[string]string
	// A command run's guest: the boot id and pid 1's start time, its
	// interfaces as net/dev lists them, the output directories made, their
	// head and tail, and the status each run's attach recorded at its end
	// (by run; none until it ends).
	boot, pid1 string
	netdev     string
	outputs    map[string]bool
	head, tail string
	attached   map[string]string
	// slowAttach: a stop leaves no attach status yet.
	slowAttach bool
}

type call struct {
	step  string
	argv  []string
	stdin string
	env   map[string]string
}

func newFakeGuest(t *testing.T) *fakeGuest {
	return &fakeGuest{t: t, containers: map[string]*fakeContainer{}, next: 'a', fail: map[string]int{}, stderr: map[string]string{}}
}

func (g *fakeGuest) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return g.RunStdin(ctx, nil, env, name, args...)
}

func (g *fakeGuest) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return g.RunStdin(ctx, nil, env, name, args...)
}

func (g *fakeGuest) RunStdin(_ context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	argv := append([]string{name}, args...)
	if name == "timeout" {
		argv = args[2:]
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	step := stepOf(argv)
	g.calls = append(g.calls, call{step: step, argv: argv, stdin: string(in), env: env})
	if code, ok := g.fail[step]; ok {
		return proc.Result{Code: code, Stderr: g.stderr[step]}, fmt.Errorf("exit status %d", code)
	}
	if fam, ok := strings.CutPrefix(step, "seal"); ok {
		if g.installed == nil {
			g.installed = map[string]string{}
		}
		g.installed[fam] = string(in)
	}
	return g.answer(step, argv)
}

// listed is the restore input in as `iptables -S` prints it.
func listed(in string) string {
	var out []string
	for _, l := range strings.Split(in, "\n") {
		if p, ok := strings.CutPrefix(l, ":"); ok {
			l = "-P " + strings.TrimSuffix(p, " [0:0]")
		}
		if strings.HasPrefix(l, "-") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// stepOf names a call by what it does.
func stepOf(argv []string) string {
	if argv[0] == "podman" && argv[1] == "unshare" && argv[2] == "cat" {
		return "netdev"
	}

	if argv[0] == "podman" && argv[1] == "inspect" && slices.Contains(argv, "{{.State.Status}}") {
		return "status"
	}
	if argv[0] == "podman" && argv[1] == "unshare" {
		fam := "4"
		if strings.Contains(argv[7], "ip6tables") {
			fam = "6"
		}
		if strings.HasSuffix(argv[7], "-restore") {
			return "seal" + fam
		}
		return "readback" + fam
	}
	if argv[0] == "podman" {
		if argv[1] == "rm" && slices.Contains(argv, "--force") {
			return "rm-force"
		}
		return argv[1]
	}
	if argv[0] == "bash" && slices.Contains(argv, "lever-session") {
		return "conversation"
	}
	if argv[0] == "sh" && len(argv) > 2 {
		s := argv[2]
		switch {
		case strings.Contains(s, "podman start --attach"):
			return "start-attached"
		case strings.Contains(s, "{{json .State}}"):
			return "observe"
		case strings.Contains(s, "bootkey"):
			return "boot"
		case strings.Contains(s, "wc -c"):
			return "read-output"
		case strings.Contains(s, "start.json"):
			return "stage-start"
		case strings.Contains(s, "lever/env") && strings.Contains(s, "cat >"):
			return "stage-env"
		case strings.Contains(s, "lever/env"):
			return "remove-env"
		case strings.Contains(s, "podman unshare"):
			return "remove-home"
		case strings.Contains(s, `/home" || exit 1`):
			return "ensure-home"
		case strings.Contains(s, `case "$w"`):
			return "resolve"
		case strings.Contains(s, `[ -c "./$b" ]`):
			return "check-char"
		case strings.Contains(s, "lever/tickets") && strings.Contains(s, "rm -rf"):
			return "remove-ticket"
		}
	}
	return strings.Join(argv, " ")
}

func (g *fakeGuest) answer(step string, argv []string) (proc.Result, error) {
	switch step {
	case "ps":
		name := strings.TrimSuffix(strings.TrimPrefix(argv[5], "name=^"), "$")
		name = strings.ReplaceAll(name, `\`, "")
		var rows []string
		if c := g.containers[name]; c != nil {
			b, _ := json.Marshal(map[string]any{"Id": c.id, "Names": []string{c.name}, "State": c.state, "Status": c.state, "ExitCode": c.exitCode, "Labels": c.labels})
			rows = append(rows, string(b))
		}
		return proc.Result{Stdout: "[" + strings.Join(rows, ",") + "]"}, nil
	case "image":
		// podman image inspect --format {{.Id}} IMAGE: every image is loaded
		// but one whose name holds "missing".
		if strings.Contains(argv[len(argv)-1], "missing") {
			return proc.Result{Code: 125, Stderr: "Error: no such image"}, errors.New("exit status 125")
		}
		return proc.Result{Stdout: "sha256:" + strings.Repeat("ab", 32) + "\n"}, nil
	case "create":
		c := &fakeContainer{id: strings.Repeat(string(g.next), 64), state: "created", labels: map[string]string{}}
		g.next++
		for i, a := range argv {
			switch a {
			case "--name":
				c.name = argv[i+1]
			case "--label":
				k, v, _ := strings.Cut(argv[i+1], "=")
				c.labels[k] = v
			}
		}
		g.containers[c.name] = c
		return proc.Result{Stdout: c.id + "\n"}, nil
	case "init", "start":
		c := g.byID(argv[len(argv)-1])
		if c == nil {
			return proc.Result{Code: 125, Stderr: "Error: no container with name or id"}, errors.New("exit status 125")
		}
		if step == "init" {
			c.state = "initialized"
		} else {
			c.state = "running"
		}
		return proc.Result{}, nil
	case "conversation":
		return proc.Result{}, nil
	case "stop":
		if c := g.byID(argv[len(argv)-1]); c != nil {
			if c.state == "running" {
				c.exitCode, c.finished = 143, c.started.Add(time.Minute)
				if !g.slowAttach {
					g.attach(strings.TrimPrefix(c.name, "proj--"), "143")
				}
			}
			c.state = "exited"
		}
		return proc.Result{}, nil
	case "boot":
		return proc.Result{Stdout: g.bootLines()}, nil
	case "netdev":
		return proc.Result{Stdout: cmp.Or(g.netdev, netDevLo)}, nil
	case "status":
		c := g.byID(argv[len(argv)-1])
		if c == nil {
			return proc.Result{Code: 125, Stderr: "Error: no such container"}, errors.New("exit status 125")
		}
		return proc.Result{Stdout: c.state + "\n"}, nil
	case "start-attached":
		if g.outputs == nil {
			g.outputs = map[string]bool{}
		}
		if g.outputs[argv[5]] {
			return proc.Result{Code: 27}, errors.New("exit status 27")
		}
		g.outputs[argv[5]] = true
		c := g.byID(argv[6])
		if c == nil {
			return proc.Result{}, nil // the background start fails; the wait sees it
		}
		c.state, c.started = "running", listNow
		return proc.Result{}, nil
	case "observe":
		out := g.bootLines() + "status " + cmp.Or(g.attached[argv[5]], "-") + "\n"
		c := g.byID(argv[6])
		if c == nil {
			return proc.Result{Code: 125, Stdout: out, Stderr: "Error: no such container " + argv[6]}, errors.New("exit status 125")
		}
		b, _ := json.Marshal(map[string]any{"Status": c.state, "ExitCode": c.exitCode, "OOMKilled": c.oom, "StartedAt": c.started, "FinishedAt": c.finished, "StoppedByUser": c.byUser})
		return proc.Result{Stdout: out + string(b) + "\n"}, nil
	case "read-output":
		if !g.outputs[argv[5]] {
			return proc.Result{Code: 28}, errors.New("exit status 28")
		}
		if _, whole := g.attached[argv[5]]; !whole {
			return proc.Result{Stdout: fmt.Sprintf("%d -1\n", len(g.head)) + g.head}, nil
		}
		return proc.Result{Stdout: fmt.Sprintf("%d %d\n", len(g.head), len(g.tail)) + g.head + g.tail}, nil
	case "rm", "rm-force":
		c := g.byID(argv[len(argv)-1])
		if c == nil {
			return proc.Result{Code: 1, Stderr: "Error: no container with name or id"}, errors.New("exit status 1")
		}
		if step == "rm" && c.state == "running" {
			return proc.Result{Code: 2}, errors.New("exit status 2")
		}
		if !g.keepAfterRm {
			delete(g.containers, c.name)
		}
		return proc.Result{}, nil
	case "inspect":
		pid := "4242"
		if len(g.pids) > 0 {
			pid = g.pids[0]
			if len(g.pids) > 1 {
				g.pids = g.pids[1:]
			}
		}
		return proc.Result{Stdout: pid + "\n"}, nil
	case "seal4", "seal6":
		return proc.Result{}, nil
	case "readback4":
		return proc.Result{Stdout: cmp.Or(g.rules4, listed(g.installed["4"]))}, nil
	case "readback6":
		return proc.Result{Stdout: cmp.Or(g.rules6, listed(g.installed["6"]))}, nil
	case "resolve":
		if code, ok := g.resolveFail[argv[5]]; ok {
			return proc.Result{Code: code}, fmt.Errorf("exit status %d", code)
		}
		if to, ok := g.resolveTo[argv[5]]; ok {
			return proc.Result{Stdout: to}, nil
		}
		return proc.Result{Stdout: path.Join(argv[4], argv[5])}, nil
	case "ensure-home":
		return proc.Result{Stdout: argv[4] + "/" + argv[5] + "/home"}, nil
	case "stage-env":
		return proc.Result{Stdout: "/run/user/501/lever/env/" + argv[4] + ".env"}, nil
	case "remove-home":
		delete(g.outputs, argv[5])
		return proc.Result{}, nil
	case "stage-start", "remove-env", "remove-ticket", "check-char":
		return proc.Result{}, nil
	}
	g.t.Errorf("unexpected guest call %q", argv)
	return proc.Result{Code: 1}, errors.New("unexpected")
}

// netDevLo is /proc/<pid>/net/dev with the loopback alone.
const netDevLo = "Inter-|   Receive\n face |bytes\n    lo: 0 0 0 0\n"

func (g *fakeGuest) bootID() string {
	return cmp.Or(g.boot, "11111111-2222-3333-4444-555555555555") + ":" + cmp.Or(g.pid1, "100")
}

func (g *fakeGuest) bootLines() string {
	return cmp.Or(g.boot, "11111111-2222-3333-4444-555555555555") + "\n" + cmp.Or(g.pid1, "100") + "\n"
}

// attach records run's attach status, as the attach does at its end.
func (g *fakeGuest) attach(run, status string) {
	if g.attached == nil {
		g.attached = map[string]string{}
	}
	g.attached[run] = status
}

func (g *fakeGuest) byID(id string) *fakeContainer {
	for _, c := range g.containers {
		if c.id == id {
			return c
		}
	}
	return nil
}

func (g *fakeGuest) steps() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.calls))
	for i, c := range g.calls {
		out[i] = c.step
	}
	return out
}

func (g *fakeGuest) callsOf(step string) []call {
	var out []call
	for _, c := range g.calls {
		if c.step == step {
			out = append(out, c)
		}
	}
	return out
}

func (g *fakeGuest) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = nil
}

// put places a container in the fake guest.
func (g *fakeGuest) put(name, state string, labels map[string]string) *fakeContainer {
	c := &fakeContainer{id: strings.Repeat(string(g.next), 64), name: name, state: state, labels: labels}
	g.next++
	g.containers[name] = c
	return c
}

// mountStub replaces liveMounts for one test.
type mountStub struct {
	problems []jail.LiveMountProblem
	err      error
	calls    [][]jail.LiveMount
	refs     []string

	treeProblems []jail.LiveMountProblem
	treeErr      error
	treeCalls    []map[string]string
	treeRoots    []string

	// guest, when set, records the checked container's state at each
	// check in states.
	guest  *fakeGuest
	states []string
}

func stubMounts(t *testing.T) *mountStub {
	s := &mountStub{}
	old := liveMounts
	liveMounts = func(_ context.Context, _ proc.Runner, ref string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
		s.calls = append(s.calls, want)
		s.refs = append(s.refs, ref)
		if s.guest != nil {
			s.guest.mu.Lock()
			st := "gone"
			if c := s.guest.byID(ref); c != nil {
				st = c.state
			}
			s.guest.mu.Unlock()
			s.states = append(s.states, st)
		}
		return s.problems, s.err
	}
	oldTree := treeMounts
	treeMounts = func(_ context.Context, _ proc.Runner, ref, tree string, want map[string]string) ([]jail.LiveMountProblem, error) {
		s.treeCalls = append(s.treeCalls, want)
		s.treeRoots = append(s.treeRoots, tree)
		return s.treeProblems, s.treeErr
	}
	t.Cleanup(func() { liveMounts, treeMounts = old, oldTree })
	return s
}

func verbRuntime(t *testing.T) (*Runtime, *fakeGuest, *mountStub) {
	t.Helper()
	g := newFakeGuest(t)
	c := testConfig(t)
	c.Runner = g
	c.LockDir, c.InstructionsDir = t.TempDir(), t.TempDir()
	now := listNow
	c.Now = func() time.Time { return now }
	c.Credential = func() (string, error) { return testToken, nil }
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Store.Update(func(f *File) error { f.Migration = MigrationDone; return nil }); err != nil {
		t.Fatal(err)
	}
	m := stubMounts(t)
	m.guest = g
	return r, g, m
}

func startOpts(name string) agentrt.StartOpts {
	return agentrt.StartOpts{
		Worker: name, Task: "do the thing", Harness: "claude", Project: "proj",
		Image: "lever.local/agent:1", Model: "claude-x", APIKey: true,
		Instructions: "be good", WorkspaceSubdir: "workers/" + name,
		Volumes: []agentrt.VolumeMount{
			{Source: "/run/user/501/lever/tickets/" + name, Target: "/run/lever", ReadOnly: true},
			{Source: testTree + "/shared/docs", Target: "/shared/docs", ReadOnly: true},
		},
		Env:       map[string]string{agentrt.SkipPermissionsEnv: "1", "LEVER_BOOTSTRAP": "/run/lever/bootstrap.json"},
		Resources: agentrt.Resources{Memory: "2Gi", CPU: "1.5"},
	}
}

func lastStart(t *testing.T, g *fakeGuest) StartFile {
	t.Helper()
	cs := g.callsOf("stage-start")
	if len(cs) == 0 {
		t.Fatal("no start.json staged")
	}
	var sf StartFile
	if err := json.Unmarshal([]byte(cs[len(cs)-1].stdin), &sf); err != nil {
		t.Fatal(err)
	}
	return sf
}

func mustRecord(t *testing.T, r *Runtime, name string) Record {
	t.Helper()
	rec, ok, err := r.Record(name)
	if err != nil || !ok {
		t.Fatalf("record %q: %v, %v", name, ok, err)
	}
	return rec
}

func noRecord(t *testing.T, r *Runtime, name string) {
	t.Helper()
	if _, ok, err := r.Record(name); ok || err != nil {
		t.Fatalf("record %q: %v, %v; want none", name, ok, err)
	}
}

func TestStartAPIKey(t *testing.T) {
	r, g, m := verbRuntime(t)
	if err := r.Start(context.Background(), startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	want := []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "start"}
	if got := g.steps(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	rec := mustRecord(t, r, "worker")
	if rec.Desired != DesiredRunning || rec.NextStart != NextContinue || rec.Kind != KindWorker ||
		rec.LLMAuth != LLMAuthAPIKey || rec.MemoryBytes != 2<<30 || rec.CPUs != "1.5" || rec.Model != "claude-x" ||
		rec.Workspace != "workers/worker" || !hexIDRE.MatchString(rec.ID) || !hexIDRE.MatchString(rec.StartID) ||
		!rec.StartedAt.Equal(listNow) || rec.Env[agentrt.SkipPermissionsEnv] != "1" {
		t.Fatalf("record = %+v", rec)
	}
	if m, err := r.RecordModel("worker"); m != "claude-x" || err != nil {
		t.Fatalf("RecordModel = %q, %v", m, err)
	}
	if m, err := r.RecordModel("nobody"); m != "" || err != nil {
		t.Fatalf("RecordModel with no record = %q, %v", m, err)
	}
	sf := lastStart(t, g)
	if sf != (StartFile{V: 1, Mode: ModeFresh, Task: "do the thing", Model: "claude-x", Instructions: "be good"}) {
		t.Fatalf("start file = %+v", sf)
	}
	if cs := g.callsOf("stage-start"); cs[0].argv[4] != "worker" {
		t.Fatalf("stage argv = %q", cs[0].argv)
	}
	run := g.callsOf("create")[0].argv
	wantArgv, err := runArgv(r.c, rec, testTree+"/workers/worker", "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(run[1:], wantArgv) {
		t.Fatalf("run argv = %q\nwant %q", run[1:], wantArgv)
	}
	if fi, err := os.Stat(r.instructionsFile("worker")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("instructions file: %v", err)
	}
	// The mount check ran against the new container, with the planned
	// sources.
	if len(m.calls) != 1 || m.refs[0] != strings.Repeat("a", 64) {
		t.Fatalf("mount check calls %d refs %q", len(m.calls), m.refs)
	}
	// It ran on the initialized container, before podman start: nothing of
	// the agent's had run yet.
	if !slices.Equal(m.states, []string{"initialized"}) {
		t.Fatalf("container state at the mount check = %q", m.states)
	}
	wantMounts := []jail.LiveMount{
		{Target: "/workspace", Source: testTree + "/workers/worker"},
		{Target: "/home/lever", Source: "/home/lever/.lever/agents/proj/worker/home"},
		{Target: "/run/lever", Source: "/run/user/501/lever/tickets/worker", ReadOnly: true},
		{Target: "/shared/docs", Source: testTree + "/shared/docs", ReadOnly: true},
	}
	if !slices.Equal(m.calls[0], wantMounts) {
		t.Fatalf("planned mounts = %+v", m.calls[0])
	}
	// The sources in the tree are also checked against the tree's own
	// mount; the home and the start directory are not in it.
	wantTree := map[string]string{"/workspace": "workers/worker", "/shared/docs": "shared/docs"}
	if len(m.treeCalls) != 1 || m.treeRoots[0] != testTree || !maps.Equal(m.treeCalls[0], wantTree) {
		t.Fatalf("tree check = %v %+v", m.treeRoots, m.treeCalls)
	}
}

func TestStartSubscriptionEnvFile(t *testing.T) {
	r, g, _ := verbRuntime(t)
	o := startOpts("worker")
	o.APIKey = false
	if err := r.Start(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	want := []string{"ps", "resolve", "ensure-home", "stage-start", "stage-env", "create", "remove-env", "init", "start"}
	if got := g.steps(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	if st := g.callsOf("stage-env")[0].stdin; st != "CLAUDE_CODE_OAUTH_TOKEN="+testToken+"\n" {
		t.Fatalf("env stdin = %q", st)
	}
	run := g.callsOf("create")[0].argv
	if i := slices.Index(run, "--env-file"); i < 0 || run[i+1] != "/run/user/501/lever/env/worker.env" {
		t.Fatalf("run argv = %q", run)
	}
	assertNoToken(t, g)
	if rec := mustRecord(t, r, "worker"); rec.LLMAuth != LLMAuthSubscription || rec.Env[llmAuthEnv] != LLMAuthSubscription {
		t.Fatalf("record = %+v", rec)
	}
	raw, err := os.ReadFile(r.c.Store.path)
	if err != nil || strings.Contains(string(raw), testToken) {
		t.Fatalf("the token reached the records file (%v)", err)
	}
}

// assertNoToken scans every recorded argv and env for the token.
func assertNoToken(t *testing.T, g *fakeGuest) {
	t.Helper()
	for _, c := range g.calls {
		if strings.Contains(strings.Join(c.argv, " "), testToken) {
			t.Fatalf("the token is on an argv: %q", c.step)
		}
		for k, v := range c.env {
			if strings.Contains(k+v, testToken) {
				t.Fatalf("the token is in an env: %q", c.step)
			}
		}
		if c.step != "stage-env" && strings.Contains(c.stdin, testToken) {
			t.Fatalf("the token went to %q", c.step)
		}
	}
}

func TestStartFailurePoints(t *testing.T) {
	cases := []struct {
		name      string
		sub       bool
		fail      string
		mounts    *mountStub
		wantSteps []string
		wantErr   error
	}{
		{name: "resolve", fail: "resolve", wantSteps: []string{"ps", "resolve", "ps"}},
		{name: "home", fail: "ensure-home", wantSteps: []string{"ps", "resolve", "ensure-home", "ps"}},
		{name: "stage start", fail: "stage-start", wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "ps"}},
		{name: "stage env", sub: true, fail: "stage-env",
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "stage-env", "remove-env", "ps"}},
		{name: "create", sub: true, fail: "create",
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "stage-env", "create", "remove-env", "ps", "ps"}},
		{name: "env removal", sub: true, fail: "remove-env",
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "stage-env", "create", "remove-env", "ps", "rm-force", "ps"}},
		{name: "init", fail: "init",
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "rm-force", "ps"}},
		{name: "start", fail: "start",
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "start", "rm-force", "ps"}},
		{name: "mount problem", mounts: &mountStub{problems: []jail.LiveMountProblem{{Target: "/workspace", Reason: jail.LiveMountReplaced}}},
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "rm-force", "ps"}, wantErr: ErrMountMismatch},
		{name: "mount check error", mounts: &mountStub{err: errors.New("cannot read")},
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "rm-force", "ps"}, wantErr: ErrMountMismatch},
		{name: "tree mount elsewhere", mounts: &mountStub{treeProblems: []jail.LiveMountProblem{{Target: "/workspace", Reason: jail.LiveMountElsewhere}}},
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "rm-force", "ps"}, wantErr: ErrMountMismatch},
		{name: "tree check error", mounts: &mountStub{treeErr: errors.New("cannot read")},
			wantSteps: []string{"ps", "resolve", "ensure-home", "stage-start", "create", "init", "rm-force", "ps"}, wantErr: ErrMountMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, g, m := verbRuntime(t)
			if tc.mounts != nil {
				m.problems, m.err = tc.mounts.problems, tc.mounts.err
				m.treeProblems, m.treeErr = tc.mounts.treeProblems, tc.mounts.treeErr
			}
			g.fail[tc.fail] = 1
			o := startOpts("worker")
			o.APIKey = !tc.sub
			err := r.Start(context.Background(), o)
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("Start = %v", err)
			}
			if got := g.steps(); !slices.Equal(got, tc.wantSteps) {
				t.Fatalf("steps = %q, want %q", got, tc.wantSteps)
			}
			noRecord(t, r, "worker")
			if _, err := os.Stat(r.instructionsFile("worker")); !os.IsNotExist(err) {
				t.Fatalf("instructions file left: %v", err)
			}
			if len(g.containers) != 0 {
				t.Fatalf("a container was left: %+v", g.containers)
			}
			assertNoToken(t, g)
			if strings.Contains(err.Error(), testToken) {
				t.Fatal("the token is in the error")
			}
		})
	}
}

func TestStartRefusals(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	for name, mut := range map[string]func(*agentrt.StartOpts){
		"bad name":          func(o *agentrt.StartOpts) { o.Worker = "Bad" },
		"manager workspace": func(o *agentrt.StartOpts) { o.Workspace = "/lever" },
		"no image":          func(o *agentrt.StartOpts) { o.Image = "" },
		"flag image":        func(o *agentrt.StartOpts) { o.Image = "--privileged" },
		"no workspace":      func(o *agentrt.StartOpts) { o.WorkspaceSubdir = "" },
		"tree workspace":    func(o *agentrt.StartOpts) { o.WorkspaceSubdir = "." },
		"escaping ws":       func(o *agentrt.StartOpts) { o.WorkspaceSubdir = "../x" },
		"absolute ws":       func(o *agentrt.StartOpts) { o.WorkspaceSubdir = "/x" },
		"other env":         func(o *agentrt.StartOpts) { o.Env = map[string]string{"LD_PRELOAD": "/x"} },
		"bad skip":          func(o *agentrt.StartOpts) { o.Env = map[string]string{agentrt.SkipPermissionsEnv: "yes"} },
		"bad bootstrap":     func(o *agentrt.StartOpts) { o.Env = map[string]string{"LEVER_BOOTSTRAP": "/etc/x"} },
		"bad memory":        func(o *agentrt.StartOpts) { o.Resources.Memory = "2G" },
		"bad cpu":           func(o *agentrt.StartOpts) { o.Resources.CPU = "-1" },
		"mount over home": func(o *agentrt.StartOpts) {
			o.Volumes = []agentrt.VolumeMount{{Source: "/x", Target: "/home/lever/.ssh"}}
		},
		"comma mount":       func(o *agentrt.StartOpts) { o.Volumes = []agentrt.VolumeMount{{Source: "/x,ro", Target: "/y"}} },
		"newline model":     func(o *agentrt.StartOpts) { o.Model = "a\nb" },
		"flag model":        func(o *agentrt.StartOpts) { o.Model = "--dangerously-skip-permissions" },
		"huge instructions": func(o *agentrt.StartOpts) { o.Instructions = strings.Repeat("x", agentrt.MaxInstructionsBytes+1) },
	} {
		o := startOpts("worker")
		mut(&o)
		if err := r.Start(ctx, o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("a refused start reached the guest: %q", g.steps())
	}
	noRecord(t, r, "worker")

	// An existing record is ErrExists, before any guest call.
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	g.reset()
	if err := r.Start(ctx, startOpts("worker")); !errors.Is(err, ErrExists) || len(g.calls) != 0 {
		t.Fatalf("second Start = %v, calls %q", err, g.steps())
	}
}

func TestVerbsWaitForTheMigration(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Adopt(adoptRecord("old"), ""); err != nil {
		t.Fatal(err)
	}
	if err := r.c.Store.Update(func(f *File) error { f.Migration = MigrationPending; return nil }); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"Start":   r.Start(ctx, startOpts("worker")),
		"Resume":  r.Resume(ctx, "old", ""),
		"Stop":    r.Stop(ctx, "old", ""),
		"Suspend": r.Suspend(ctx, "old", ""),
	} {
		if !errors.Is(err, ErrMigrationPending) {
			t.Errorf("%s = %v", name, err)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("calls %q", g.steps())
	}
	// The migration's own write is not held.
	if err := r.Adopt(adoptRecord("other"), ""); err != nil {
		t.Fatal(err)
	}
}

// The gate is per agent: once a migration has read the hub, only the
// agents it has still to move wait, adopted or not. Adopt leaves an agent
// waiting (its hub record is still there); ReleaseMigrated, after the hub's
// delete, takes it off the list; done opens every agent.
func TestMigrationGateIsPerAgent(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.c.Store.Update(func(f *File) error { f.Migration = MigrationPending; return nil }); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.AgentMigrated(""); err != nil || ok {
		t.Fatalf("pending: a new agent migrated = %v, %v", ok, err)
	}
	if err := r.Adopt(adoptRecord("moved"), ""); err != nil {
		t.Fatal(err)
	}
	if err := r.BeginMigration([]string{"stuck", "moved", "old", "stuck"}); err != nil {
		t.Fatal(err)
	}
	f, err := r.c.Store.Load()
	if err != nil || f.Migration != MigrationPartial || fmt.Sprint(f.Unmoved) != "[moved old stuck]" {
		t.Fatalf("after begin: %+v, %v", f, err)
	}
	if err := r.Adopt(adoptRecord("old"), ""); err != nil {
		t.Fatal(err)
	}
	// Adopted, but the hub record is not confirmed gone: still waiting.
	if ok, err := r.AgentMigrated("old"); err != nil || ok {
		t.Fatalf("AgentMigrated(old) after Adopt = %v, %v; want waiting", ok, err)
	}
	if err := r.Resume(ctx, "old", ""); !errors.Is(err, ErrMigrationPending) {
		t.Fatalf("Resume(old) before the release = %v", err)
	}
	for _, n := range []string{"moved", "old"} {
		if err := r.ReleaseMigrated(n); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := r.Unmoved(); err != nil || fmt.Sprint(got) != "[stuck]" {
		t.Fatalf("Unmoved = %v, %v", got, err)
	}
	for agent, want := range map[string]bool{"": true, "moved": true, "old": true, "worker": true, "stuck": false} {
		if ok, err := r.AgentMigrated(agent); err != nil || ok != want {
			t.Errorf("AgentMigrated(%q) = %v, %v; want %v", agent, ok, err, want)
		}
	}
	err = r.Start(ctx, startOpts("stuck"))
	if !errors.Is(err, ErrMigrationPending) || !strings.Contains(err.Error(), `"stuck"`) {
		t.Fatalf("Start(stuck) = %v; want the gate naming the agent", err)
	}
	if len(g.calls) != 0 {
		t.Fatalf("a refused start ran podman: %q", g.steps())
	}
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatalf("Start(worker) with only stuck waiting: %v", err)
	}
	if err := r.Suspend(ctx, "old", ""); err != nil {
		t.Fatalf("Suspend(old), adopted: %v", err)
	}
	// A bad name is refused before anything is written.
	if err := r.BeginMigration([]string{"../x"}); err == nil {
		t.Fatal("BeginMigration took a bad name")
	}
	if err := r.SetMigrationDone(); err != nil {
		t.Fatal(err)
	}
	if ok, _ := r.AgentMigrated("stuck"); !ok {
		t.Fatal("done left stuck waiting")
	}
	// A done gate is never reopened.
	if err := r.BeginMigration([]string{"stuck"}); err != nil {
		t.Fatal(err)
	}
	if f, _ := r.c.Store.Load(); f.Migration != MigrationDone || len(f.Unmoved) != 0 {
		t.Fatalf("begin after done: %+v", f)
	}
	if got, err := r.Unmoved(); err != nil || len(got) != 0 {
		t.Fatalf("Unmoved after done = %v, %v", got, err)
	}
	if err := r.ReleaseMigrated("../x"); err == nil {
		t.Fatal("ReleaseMigrated took a bad name")
	}
}

func adoptRecord(name string) Record {
	rec := testRecord(name)
	rec.Desired, rec.NextStart, rec.StartID, rec.ID = DesiredSuspended, NextContinue, "", ""
	return rec
}

func TestResumeModes(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	first := mustRecord(t, r, "worker")

	// Suspend, then resume: continue, with an empty task.
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "worker"); rec.Desired != DesiredSuspended || rec.NextStart != NextContinue {
		t.Fatalf("after suspend: %+v", rec)
	}
	g.reset()
	if err := r.Resume(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf.Mode != ModeContinue || sf.Task != "" || sf.Instructions != "be good" {
		t.Fatalf("resume after suspend: %+v", sf)
	}
	rec := mustRecord(t, r, "worker")
	if rec.Desired != DesiredRunning || rec.NextStart != NextContinue || rec.StartID == first.StartID || rec.ID != first.ID {
		t.Fatalf("after resume: %+v", rec)
	}

	// Stop, then resume with a task: fresh, with the task.
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "worker"); rec.Desired != DesiredStopped || rec.NextStart != NextFresh {
		t.Fatalf("after stop: %+v", rec)
	}
	g.reset()
	if err := r.ResumeTask(ctx, "worker", "", "next task"); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf.Mode != ModeFresh || sf.Task != "next task" {
		t.Fatalf("resume after stop: %+v", sf)
	}
	if rec := mustRecord(t, r, "worker"); rec.NextStart != NextContinue {
		t.Fatalf("NextStart while running = %q", rec.NextStart)
	}

	// A crash: the container exited while the record says running. The
	// leftover is removed without --force and the session continues.
	c := g.containers["proj--worker"]
	c.state = "exited"
	g.reset()
	if err := r.Resume(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"ps", "ps", "rm", "resolve", "ensure-home", "stage-start", "create", "init", "start"}
	if got := g.steps(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	if rm := g.callsOf("rm")[0].argv; !slices.Equal(rm, []string{"podman", "rm", c.id}) {
		t.Fatalf("rm argv = %q", rm)
	}
	if sf := lastStart(t, g); sf.Mode != ModeContinue {
		t.Fatalf("resume after a crash: %+v", sf)
	}
}

// A resume after a stop with no task starts a fresh session with no task:
// the start's task is not kept and replayed,
// so such a session takes no first turn until a task or a message comes.
// A new worker session needs its task passed to ResumeTask.
func TestFreshResumeCarriesNoEarlierTask(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf.Task != "do the thing" {
		t.Fatalf("start: %+v", sf)
	}
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	g.reset()
	if err := r.Resume(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf != (StartFile{V: 1, Mode: ModeFresh, Model: "claude-x", Instructions: "be good"}) {
		t.Fatalf("resume after stop with no task: %+v; want fresh with no task", sf)
	}
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	g.reset()
	if err := r.ResumeTask(ctx, "worker", "", "the new session's task"); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf.Mode != ModeFresh || sf.Task != "the new session's task" {
		t.Fatalf("resume after stop with a task: %+v", sf)
	}
}

func TestResumeRunning(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	before := mustRecord(t, r, "worker")
	g.reset()
	if err := r.Resume(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.ResumeTask(ctx, "worker", "", "t"); !errors.Is(err, agentrt.ErrTaskNotApplied) {
		t.Fatalf("ResumeTask on a running agent = %v", err)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps", "ps"}) {
		t.Fatalf("steps = %q", got)
	}
	if after := mustRecord(t, r, "worker"); after.StartID != before.StartID {
		t.Fatal("a no-op resume changed the start id")
	}
	if err := r.Resume(ctx, "nobody", ""); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("Resume without a record = %v", err)
	}
}

func TestResumeFailureRestoresRecord(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	before := mustRecord(t, r, "worker")
	g.fail["create"] = 125
	g.stderr["create"] = "Error: something podman said"
	err := r.Resume(ctx, "worker", "")
	var pe *PodmanError
	if !errors.As(err, &pe) || pe.Code != 125 || !strings.Contains(pe.Tail, "something podman said") {
		t.Fatalf("Resume = %v", err)
	}
	if strings.Contains(err.Error(), "something podman said") {
		t.Fatal("podman's output is in the error text")
	}
	after := mustRecord(t, r, "worker")
	if !equalRecords(before, after) {
		t.Fatalf("record not restored:\n%+v\n%+v", before, after)
	}
}

func equalRecords(a, b Record) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

func TestLeftoverRule(t *testing.T) {
	ctx := context.Background()

	// A container Lever did not make: ErrNameTaken, never removed.
	r, g, _ := verbRuntime(t)
	g.put("proj--worker", "exited", map[string]string{"other": "x"})
	if err := r.Start(ctx, startOpts("worker")); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Start over a foreign container = %v", err)
	}
	if len(g.callsOf("rm"))+len(g.callsOf("rm-force")) != 0 || len(g.containers) != 1 {
		t.Fatal("a foreign container was removed")
	}
	noRecord(t, r, "worker")

	// One of ours from an earlier record, still running: refused.
	r, g, _ = verbRuntime(t)
	g.put("proj--worker", "running", map[string]string{LabelInstance: testInstance, LabelRecord: strings.Repeat("9", 32)})
	if err := r.Start(ctx, startOpts("worker")); err == nil || len(g.callsOf("create")) != 0 {
		t.Fatalf("Start over a running earlier container = %v", err)
	}

	// One of ours, stopped: removed without --force, then the start goes on.
	r, g, _ = verbRuntime(t)
	old := g.put("proj--worker", "created", map[string]string{LabelInstance: testInstance})
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if rm := g.callsOf("rm"); len(rm) != 1 || !slices.Equal(rm[0].argv, []string{"podman", "rm", old.id}) {
		t.Fatalf("rm calls = %+v", rm)
	}
}

func TestSuspendAndStop(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	id := g.containers["proj--worker"].id
	g.reset()
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps", "stop", "rm", "ps"}) {
		t.Fatalf("steps = %q", got)
	}
	if s := g.callsOf("stop")[0].argv; !slices.Equal(s, []string{"podman", "stop", "--time", "20", id}) {
		t.Fatalf("stop argv = %q", s)
	}
	if s := g.callsOf("rm")[0].argv; !slices.Equal(s, []string{"podman", "rm", id}) {
		t.Fatalf("rm argv = %q", s)
	}
	// No container: nothing to do but the record.
	g.reset()
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps"}) {
		t.Fatalf("steps = %q", got)
	}
	if rec := mustRecord(t, r, "worker"); rec.Desired != DesiredStopped || rec.NextStart != NextFresh {
		t.Fatalf("record = %+v", rec)
	}
	if err := r.Stop(ctx, "nobody", ""); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("Stop without a record = %v", err)
	}

	// A foreign container with the name is left alone.
	g.put("proj--worker", "running", map[string]string{})
	g.reset()
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps"}) {
		t.Fatalf("steps = %q", got)
	}
}

func TestSuspendFailureKeepsRecord(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	g.fail["stop"] = 125
	if err := r.Suspend(ctx, "worker", ""); err == nil {
		t.Fatal("Suspend succeeded")
	}
	if rec := mustRecord(t, r, "worker"); rec.Desired != DesiredSuspended {
		t.Fatalf("record = %+v", rec)
	}
	// A removal podman claimed but did not do is not a stop.
	delete(g.fail, "stop")
	g.keepAfterRm = true
	if err := r.Stop(ctx, "worker", ""); err == nil || !strings.Contains(err.Error(), "still there") {
		t.Fatalf("Stop = %v", err)
	}
}

func TestDelete(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	id := g.containers["proj--worker"].id
	// A damaged record cannot aim the removal: the home is computed.
	if _, err := r.c.Store.Change("worker", func(rec *Record) error { rec.Workspace = "elsewhere"; return nil }); err != nil {
		t.Fatal(err)
	}
	g.reset()
	if err := r.Delete(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	want := []string{"ps", "rm-force", "remove-home", "remove-ticket", "remove-env", "ps"}
	if got := g.steps(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q, want %q", got, want)
	}
	if a := g.callsOf("rm-force")[0].argv; !slices.Equal(a, []string{"podman", "rm", "--force", "--time", "10", id}) {
		t.Fatalf("rm argv = %q", a)
	}
	if a := g.callsOf("remove-home")[0].argv; a[4] != "/home/lever/.lever/agents/proj" || a[5] != "worker" {
		t.Fatalf("remove-home argv = %q", a)
	}
	noRecord(t, r, "worker")
	if _, err := os.Stat(r.instructionsFile("worker")); !os.IsNotExist(err) {
		t.Fatal("instructions left")
	}
	// Again, with nothing left: still fine.
	if err := r.Delete(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteUnconfirmedKeepsRecord(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	g.keepAfterRm = true
	if err := r.Delete(ctx, "worker", ""); !errors.Is(err, agentrt.ErrDeleteUnconfirmed) {
		t.Fatalf("Delete = %v", err)
	}
	mustRecord(t, r, "worker")

	g.keepAfterRm = false
	g.fail["remove-home"] = 1
	if err := r.Delete(ctx, "worker", ""); err == nil {
		t.Fatal("Delete with a failed home removal succeeded")
	}
	mustRecord(t, r, "worker")
}

func TestLocks(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	oldWait := lockWait
	lockWait = 100 * time.Millisecond
	t.Cleanup(func() { lockWait = oldWait })
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	unlock, err := r.lockAgent(ctx, "worker")
	if err != nil {
		t.Fatal(err)
	}
	g.reset()
	for name, err := range map[string]error{
		"Resume":  r.Resume(ctx, "worker", ""),
		"Suspend": r.Suspend(ctx, "worker", ""),
		"Delete":  r.Delete(ctx, "worker", ""),
		"Stop":    r.Stop(ctx, "worker", ""),
		"Start":   r.Start(ctx, startOpts("worker")),
	} {
		if !errors.Is(err, ErrBusy) {
			t.Errorf("%s under another's lock = %v", name, err)
		}
	}
	if len(g.calls) != 0 {
		t.Fatalf("a locked-out verb reached the guest: %q", g.steps())
	}
	// Another agent is not held.
	if err := r.Start(ctx, startOpts("other")); err != nil {
		t.Fatalf("another agent: %v", err)
	}
	unlock()
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	if _, err := r.lockAgent(ctx, "../x"); err == nil {
		t.Fatal("a bad name was locked")
	}
}

func TestAdopt(t *testing.T) {
	r, g, _ := verbRuntime(t)
	rec := adoptRecord("old")
	if err := r.Adopt(rec, "old instructions"); err != nil {
		t.Fatal(err)
	}
	got := mustRecord(t, r, "old")
	if !hexIDRE.MatchString(got.ID) || got.Desired != DesiredSuspended || got.Env[llmAuthEnv] != got.LLMAuth {
		t.Fatalf("adopted = %+v", got)
	}
	if s, _ := r.readInstructions("old"); s != "old instructions" {
		t.Fatalf("instructions = %q", s)
	}
	if err := r.Adopt(adoptRecord("old"), ""); !errors.Is(err, ErrExists) {
		t.Fatalf("second Adopt = %v", err)
	}
	running := adoptRecord("new")
	running.Desired = DesiredRunning
	if err := r.Adopt(running, ""); err == nil {
		t.Fatal("adopted a running record")
	}
	bad := adoptRecord("bad")
	bad.Mounts = []Mount{{Source: "/home/lever/.lever/agents/proj/other/home", Target: "/x"}}
	if err := r.Adopt(bad, ""); err == nil {
		t.Fatal("adopted a record mounting another agent's home")
	}
	if len(g.calls) != 0 {
		t.Fatal("Adopt reached the guest")
	}
}

func TestAdoptRecord(t *testing.T) {
	r, g, _ := verbRuntime(t)
	rec, err := r.AdoptRecord(startOpts("w"), KindSpawned, DesiredStopped, NextFresh)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Kind != KindSpawned || rec.Desired != DesiredStopped || rec.NextStart != NextFresh ||
		rec.StartID != "" || !rec.StartedAt.IsZero() || rec.Image != "lever.local/agent:1" || rec.LLMAuth != LLMAuthAPIKey ||
		rec.Env[agentrt.SkipPermissionsEnv] != "1" || rec.MemoryBytes != 2<<30 {
		t.Fatalf("record = %+v", rec)
	}
	if _, ok, _ := r.Record("w"); ok {
		t.Fatal("AdoptRecord wrote a record")
	}
	if err := r.Adopt(rec, "x"); err != nil {
		t.Fatal(err)
	}
	if got := mustRecord(t, r, "w"); got.ID != rec.ID || got.NextStart != NextFresh {
		t.Fatalf("adopted = %+v", got)
	}
	if _, err := r.AdoptRecord(startOpts("x"), KindWorker, DesiredRunning, NextContinue); err == nil {
		t.Fatal("a running adoption was accepted")
	}
	bad := startOpts("y")
	bad.Image = "-x"
	if _, err := r.AdoptRecord(bad, KindWorker, DesiredSuspended, NextContinue); err == nil {
		t.Fatal("a bad image was accepted")
	}
	if _, err := r.AdoptRecord(startOpts("z"), KindWorker, DesiredSuspended, "later"); err == nil {
		t.Fatal("a bad next start was accepted")
	}
	if len(g.calls) != 0 {
		t.Fatal("AdoptRecord reached the guest")
	}
}

func TestReportActivity(t *testing.T) {
	r, _, _ := verbRuntime(t)
	if err := r.Adopt(adoptRecord("w"), ""); err != nil {
		t.Fatal(err)
	}
	at := listNow.Add(time.Minute)
	if err := r.ReportActivity("w", agentrt.ActivityWorking, at); err != nil {
		t.Fatal(err)
	}
	rec := mustRecord(t, r, "w")
	if rec.Activity != agentrt.ActivityWorking || !rec.ActivityAt.Equal(at) {
		t.Fatalf("record = %+v", rec)
	}
	// The same value again writes nothing, but counts as heard.
	fi1, _ := os.Stat(r.c.Store.path)
	later := at.Add(time.Minute)
	if err := r.ReportActivity("w", agentrt.ActivityWorking, later); err != nil {
		t.Fatal(err)
	}
	fi2, _ := os.Stat(r.c.Store.path)
	if !fi1.ModTime().Equal(fi2.ModTime()) || !mustRecord(t, r, "w").ActivityAt.Equal(at) {
		t.Fatal("an unchanged activity wrote the record")
	}
	if !r.lastHeard("w").Equal(later) {
		t.Fatal("an unchanged activity was not heard")
	}
	for _, bad := range []string{"", "stalled", "crashed", "running", "idle\n"} {
		if err := r.ReportActivity("w", bad, at); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := r.ReportActivity("nobody", agentrt.ActivityIdle, at); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record = %v", err)
	}
}

func TestVolumes(t *testing.T) {
	r, _, _ := verbRuntime(t)
	if err := r.Start(context.Background(), startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	got, err := r.Volumes(context.Background(), "worker")
	if err != nil || !slices.Equal(got, startOpts("worker").Volumes) {
		t.Fatalf("Volumes = %+v, %v", got, err)
	}
	if got, err := r.Volumes(context.Background(), "nobody"); got != nil || err != nil {
		t.Fatalf("Volumes without a record = %+v, %v", got, err)
	}
}

func TestStartFileAtEveryStart(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	o := startOpts("worker")
	o.Task, o.Instructions = "", ""
	if err := r.Start(ctx, o); err != nil {
		t.Fatal(err)
	}
	if sf := lastStart(t, g); sf != (StartFile{V: 1, Mode: ModeFresh, Model: "claude-x"}) {
		t.Fatalf("start file = %+v", sf)
	}
	for range 2 {
		if err := r.Suspend(ctx, "worker", ""); err != nil {
			t.Fatal(err)
		}
		if err := r.Resume(ctx, "worker", ""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(g.callsOf("stage-start")); n != 3 {
		t.Fatalf("start.json staged %d times for 3 starts", n)
	}
}

func TestSubscriptionCredentialRefusals(t *testing.T) {
	for name, cred := range map[string]func() (string, error){
		"nil":        nil,
		"error":      func() (string, error) { return "", errors.New("no file") },
		"empty":      func() (string, error) { return "  \n", nil },
		"line break": func() (string, error) { return "a\nB=c", nil },
	} {
		t.Run(name, func(t *testing.T) {
			r, g, _ := verbRuntime(t)
			r.c.Credential = cred
			o := startOpts("worker")
			o.APIKey = false
			if err := r.Start(context.Background(), o); err == nil {
				t.Fatal("started")
			}
			if len(g.callsOf("create")) != 0 || len(g.callsOf("stage-env")) != 0 {
				t.Fatalf("steps = %q", g.steps())
			}
			noRecord(t, r, "worker")
		})
	}
}

func TestMemoryBytes(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "512Mi": 512 << 20, "2Gi": 2 << 30, "1536MiB": 1536 << 20, "3GiB": 3 << 30} {
		if got, err := memoryBytes(in); err != nil || got != want {
			t.Errorf("%q = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"2G", "0Mi", "-1Mi", "1.5Gi", "Mi", "1Ki"} {
		if _, err := memoryBytes(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestStartCleanupFailureKeepsRecordStopped(t *testing.T) {
	r, g, m := verbRuntime(t)
	m.problems = []jail.LiveMountProblem{{Target: "/workspace", Reason: jail.LiveMountReplaced}}
	g.fail["rm-force"] = 125
	if err := r.Start(context.Background(), startOpts("worker")); !errors.Is(err, ErrMountMismatch) {
		t.Fatalf("Start = %v", err)
	}
	// The container could not be removed: the record stays, stopped, so it
	// is listed and can be stopped or deleted.
	rec := mustRecord(t, r, "worker")
	if rec.Desired != DesiredStopped || rec.NextStart != NextFresh {
		t.Fatalf("record = %+v", rec)
	}
	if len(g.containers) != 1 {
		t.Fatal("the fake guest should still hold the container")
	}
}

func TestResumeMountFailureRestoresRecord(t *testing.T) {
	r, g, m := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if err := r.Suspend(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	before := mustRecord(t, r, "worker")
	m.problems = []jail.LiveMountProblem{{Target: "/home/lever", Reason: jail.LiveMountMissing}}
	if err := r.Resume(ctx, "worker", ""); !errors.Is(err, ErrMountMismatch) {
		t.Fatalf("Resume = %v", err)
	}
	if after := mustRecord(t, r, "worker"); !equalRecords(before, after) {
		t.Fatalf("record not restored:\n%+v\n%+v", before, after)
	}
	if len(g.containers) != 0 {
		t.Fatal("the container was not removed")
	}
}

func TestDeleteRefusesForeignContainer(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Adopt(adoptRecord("worker"), ""); err != nil {
		t.Fatal(err)
	}
	g.put("proj--worker", "running", map[string]string{"x": "y"})
	if err := r.Delete(ctx, "worker", ""); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("Delete = %v", err)
	}
	if got := g.steps(); !slices.Equal(got, []string{"ps"}) {
		t.Fatalf("steps = %q", got)
	}
	mustRecord(t, r, "worker")
}

func TestRunAndEnvRemovalFailureReportsBoth(t *testing.T) {
	r, g, _ := verbRuntime(t)
	g.fail["create"] = 125
	g.fail["remove-env"] = 1
	o := startOpts("worker")
	o.APIKey = false
	err := r.Start(context.Background(), o)
	if err == nil || !strings.Contains(err.Error(), "removing agent env") {
		t.Fatalf("Start = %v", err)
	}
}

func TestTreePlan(t *testing.T) {
	got := treePlan("/t", []jail.LiveMount{
		{Target: "/workspace", Source: "/t/w/a"},
		{Target: "/home/lever", Source: "/home/x"},
		{Target: "/s", Source: "/t"},
		{Target: "/u", Source: "/tt/x"},
	})
	if !maps.Equal(got, map[string]string{"/workspace": "w/a", "/s": "."}) {
		t.Fatalf("treePlan = %v", got)
	}
}

// The broker's start-up sweep removes the whole env directory in one guest
// call.
func TestSweepEnvFiles(t *testing.T) {
	r, g, _ := verbRuntime(t)
	if err := r.SweepEnvFiles(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(g.calls) != 1 || g.calls[0].argv[0] != "sh" || !strings.Contains(g.calls[0].argv[2], `rm -rf -- "$d"`) ||
		!strings.Contains(g.calls[0].argv[2], "lever/env") {
		t.Fatalf("calls = %+v", g.calls)
	}
}

// The host checks a start's task and a record's model with init's own
// rules, so nothing it saves or stages is refused at every start.
func TestStartChecksMatchInit(t *testing.T) {
	r, g, _ := verbRuntime(t)
	ctx := context.Background()
	for name, mut := range map[string]func(*agentrt.StartOpts){
		"a model with a space":    func(o *agentrt.StartOpts) { o.Model = "claude x" },
		"a model over 128":        func(o *agentrt.StartOpts) { o.Model = strings.Repeat("m", 129) },
		"a flag-shaped model":     func(o *agentrt.StartOpts) { o.Model = "-x" },
		"a task over init's cap":  func(o *agentrt.StartOpts) { o.Task = strings.Repeat("t", agentrt.MaxTaskBytes+1) },
		"a flag-shaped task":      func(o *agentrt.StartOpts) { o.Task = "--resume x" },
		"a task that is not UTF8": func(o *agentrt.StartOpts) { o.Task = "a\xffb" },
	} {
		g.reset()
		o := startOpts("worker")
		mut(&o)
		if err := r.Start(ctx, o); err == nil {
			t.Errorf("%s: started", name)
		}
		noRecord(t, r, "worker")
		if len(g.callsOf("create")) != 0 || len(g.callsOf("stage-start")) != 0 {
			t.Errorf("%s: steps %q", name, g.steps())
		}
	}
	o := startOpts("worker")
	o.Model, o.Task = "claude-opus-4[1m]", strings.Repeat("t", agentrt.MaxTaskBytes)
	if err := r.Start(ctx, o); err != nil {
		t.Fatalf("a valid model and a task at the cap: %v", err)
	}
}

// A resume is a new start: the last run's reported activity is cleared.
func TestResumeClearsActivity(t *testing.T) {
	r, _, _ := verbRuntime(t)
	ctx := context.Background()
	if err := r.Start(ctx, startOpts("worker")); err != nil {
		t.Fatal(err)
	}
	if err := r.ReportActivity("worker", agentrt.ActivityCompleted, listNow); err != nil {
		t.Fatal(err)
	}
	if err := r.Stop(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(ctx, "worker", ""); err != nil {
		t.Fatal(err)
	}
	if rec := mustRecord(t, r, "worker"); rec.Activity != "" || !rec.ActivityAt.IsZero() {
		t.Fatalf("activity after a resume = %q at %v", rec.Activity, rec.ActivityAt)
	}
}
