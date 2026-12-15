package podmanrt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/cmdrun"
	"github.com/stevegeek/lever/internal/jail"
)

func commandOpts(name string) CommandOpts {
	return CommandOpts{Name: name, Image: "lever.local/agent:1", Workspace: "gates/" + name,
		Command: []string{"sh", "-c", "make test"}, Memory: "2Gi", CPU: "2", Timeout: 30 * time.Minute}
}

func startCommand(t *testing.T, r *Runtime, o CommandOpts) Record {
	t.Helper()
	if err := r.StartCommand(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	return mustRecord(t, r, o.Name)
}

// The create runs the argv after the image, under podman's init, with no
// entrypoint of the image's, no capability, no credential and no env but the
// four; its mounts are its workspace and its input, nothing of an agent's.
func TestCommandArgv(t *testing.T) {
	r, g, m := verbRuntime(t)
	o := commandOpts("g-aaaaaa")
	o.Input, o.EgressClosed = true, true
	rec := startCommand(t, r, o)
	argv := g.callsOf("create")[0].argv[1:]
	ws := testTree + "/gates/g-aaaaaa"
	want := []string{"create", "--name", "proj--g-aaaaaa",
		"--label", "lever.instance=" + testInstance, "--label", "lever.agent=g-aaaaaa", "--label", "lever.record=" + rec.ID, "--label", "lever.start=" + rec.StartID,
		"--pull=never", jail.KeepIDUserns, "--user", "1000:1000", "--workdir", "/workspace",
		"--init", "--entrypoint=", "--cap-drop=all", "--security-opt", "no-new-privileges", "--log-driver", "none",
		"--timeout", "1800", "--stop-signal", "SIGTERM", "--stop-timeout", "10", "--network", "none",
		"--memory", "2147483648", "--cpus", "2",
		"--env", "HOME=/home/lever", "--env", "USER=lever", "--env", "LOGNAME=lever", "--env", "PATH=" + argvPATH(argv),
		"--mount", "type=bind,src=" + ws + ",dst=/workspace",
		"--mount", "type=bind,src=" + ws + "/input,dst=/workspace/input,ro",
		"--", "lever.local/agent:1", "sh", "-c", "make test"}
	if !slices.Equal(argv, want) {
		t.Fatalf("argv\n%q\nwant\n%q", argv, want)
	}
	if got := m.calls[0]; len(got) != 2 || got[0].Target != "/workspace" || got[1] != (jail.LiveMount{Target: "/workspace/input", Source: ws + "/input", ReadOnly: true}) {
		t.Fatalf("mount check %+v", got)
	}
	for _, step := range []string{"stage-start", "stage-env", "seal4", "seal6"} {
		if len(g.callsOf(step)) != 0 {
			t.Errorf("a command run's start made %s", step)
		}
	}
	if rec.Run.ContainerID == "" || rec.SealedID != rec.Run.ContainerID || rec.Run.BootID != g.bootID() || rec.LLMAuth != "" || len(rec.Env) != 0 {
		t.Fatalf("record %+v %+v", rec, rec.Run)
	}

	// Open: no --network, so the jail's own.
	o = commandOpts("g-bbbbbb")
	startCommand(t, r, o)
	if argv := g.callsOf("create")[1].argv; slices.Contains(argv, "--network") || !slices.Contains(argv, "--cap-drop=all") {
		t.Fatalf("open argv %q", argv)
	}
}

func argvPATH(argv []string) string {
	for _, a := range argv {
		if p, ok := strings.CutPrefix(a, "PATH="); ok {
			return p
		}
	}
	return ""
}

// The order: create, init, the mount check, the network check of a closed
// run, the boot id, then the start; the ids are saved before the start.
func TestStartCommandOrder(t *testing.T) {
	r, g, m := verbRuntime(t)
	o := commandOpts("g-aaaaaa")
	o.EgressClosed = true
	startCommand(t, r, o)
	var got []string
	for _, s := range g.steps() {
		switch s {
		case "create", "init", "netdev", "boot", "start-attached", "status":
			got = append(got, s)
		}
	}
	if want := []string{"create", "init", "netdev", "boot", "start-attached", "status"}; !slices.Equal(got, want) {
		t.Fatalf("steps %v", got)
	}
	if len(m.states) != 1 || m.states[0] != "initialized" {
		t.Fatalf("the mounts were checked in %v", m.states)
	}
}

// A closed run whose container has any interface but the loopback is never
// started, and nothing of it is left.
func TestClosedCommandWithANetworkIsRefused(t *testing.T) {
	r, g, _ := verbRuntime(t)
	g.netdev = netDevLo + "  eth0: 1 2 3\n"
	o := commandOpts("g-aaaaaa")
	o.EgressClosed = true
	err := r.StartCommand(context.Background(), o)
	if !errors.Is(err, ErrEgressNotSealed) || len(g.callsOf("start-attached")) != 0 || len(g.containers) != 0 {
		t.Fatalf("%v; containers %v", err, g.containers)
	}
	noRecord(t, r, "g-aaaaaa")
	if len(g.callsOf("remove-home")) == 0 {
		t.Fatal("its home directory was left")
	}
}

func (g *fakeGuest) end(name string, code int, oom bool, ran time.Duration) {
	c := g.containers["proj--"+name]
	c.state, c.exitCode, c.oom, c.finished = "exited", code, oom, c.started.Add(ran)
}

// The result is podman's: settled once, saved before the container is
// removed, and read from the record after.
func TestSettleCommand(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		code   int
		oom    bool
		ran    time.Duration
		result string
		by     string
	}{
		"exit 0":           {0, false, time.Minute, cmdrun.Passed, cmdrun.EndedExit},
		"exit 2":           {2, false, time.Minute, cmdrun.Failed, cmdrun.EndedExit},
		"OOM":              {0, true, time.Minute, cmdrun.Failed, cmdrun.EndedOOM},
		"SIGKILL":          {137, false, time.Minute, cmdrun.Failed, cmdrun.EndedSignal},
		"podman's timeout": {-1, false, 30 * time.Minute, cmdrun.Failed, cmdrun.EndedDeadline},
		"no status, early": {-1, false, time.Minute, cmdrun.Unknown, cmdrun.EndedLost},
	} {
		r, g, _ := verbRuntime(t)
		startCommand(t, r, commandOpts("g-aaaaaa"))
		if _, done, err := r.SettleCommand(ctx, "g-aaaaaa"); err != nil || done {
			t.Fatalf("%s: running: %v %v", name, done, err)
		}
		g.end("g-aaaaaa", tc.code, tc.oom, tc.ran)
		res, done, err := r.SettleCommand(ctx, "g-aaaaaa")
		if err != nil || !done || res.Result != tc.result || res.EndedBy != tc.by {
			t.Fatalf("%s: %+v %v %v", name, res, done, err)
		}
		if len(g.containers) != 0 {
			t.Errorf("%s: the ended container was kept", name)
		}
		rec := mustRecord(t, r, "g-aaaaaa")
		if rec.Run.Result == nil || !sameResult(*rec.Run.Result, res) || rec.Desired != DesiredStopped {
			t.Errorf("%s: record %+v", name, rec.Run)
		}
		g.reset()
		if again, done, err := r.SettleCommand(ctx, "g-aaaaaa"); err != nil || !done || !sameResult(again, res) || len(g.steps()) != 0 {
			t.Errorf("%s: settled again: %+v %v %v %v", name, again, done, err, g.steps())
		}
		agents, err := r.List(ctx, "")
		if err != nil || len(agents) != 1 || agents[0].Phase != "stopped" {
			t.Errorf("%s: list %+v %v", name, agents, err)
		}
	}
}

// A guest that restarted shows the container exited 0: that is never a
// pass. Nor is a container that is gone.
func TestALostCommandIsUnknown(t *testing.T) {
	ctx := context.Background()
	r, g, _ := verbRuntime(t)
	startCommand(t, r, commandOpts("g-aaaaaa"))
	g.end("g-aaaaaa", 0, false, time.Minute)
	g.boot = "99999999-2222-3333-4444-555555555555"
	if res, done, err := r.SettleCommand(ctx, "g-aaaaaa"); err != nil || !done || res.Result != cmdrun.Unknown || res.ExitCode != nil || res.EndedBy != cmdrun.EndedLost {
		t.Fatalf("after a reboot: %+v %v %v", res, done, err)
	}

	r, g, _ = verbRuntime(t)
	startCommand(t, r, commandOpts("g-bbbbbb"))
	clear(g.containers)
	if res, done, err := r.SettleCommand(ctx, "g-bbbbbb"); err != nil || !done || res.Result != cmdrun.Unknown {
		t.Fatalf("gone: %+v %v %v", res, done, err)
	}
}

// A run that never started is removed past the starting window, and ends
// unknown, so nothing can start it later.
func TestANeverStartedCommandIsRemoved(t *testing.T) {
	ctx := context.Background()
	r, g, _ := verbRuntime(t)
	startCommand(t, r, commandOpts("g-aaaaaa"))
	c := g.containers["proj--g-aaaaaa"]
	c.state = "initialized"
	if _, done, _ := r.SettleCommand(ctx, "g-aaaaaa"); done {
		t.Fatal("ended within the starting window")
	}
	r.c.Now = func() time.Time { return listNow.Add(startingWindow) }
	res, done, err := r.SettleCommand(ctx, "g-aaaaaa")
	if err != nil || !done || res.Result != cmdrun.Unknown || len(g.containers) != 0 {
		t.Fatalf("%+v %v %v, containers %v", res, done, err, g.containers)
	}
}

// A run is started once: resume, suspend and a second start are refused.
func TestACommandRunsOnce(t *testing.T) {
	ctx := context.Background()
	r, g, _ := verbRuntime(t)
	rec := startCommand(t, r, commandOpts("g-aaaaaa"))
	g.end("g-aaaaaa", 1, false, time.Minute)
	for name, err := range map[string]error{
		"resume":      r.Resume(ctx, "g-aaaaaa", ""),
		"resume task": r.ResumeTask(ctx, "g-aaaaaa", "", "again"),
		"suspend":     r.Suspend(ctx, "g-aaaaaa", ""),
	} {
		if !errors.Is(err, ErrRunsOnce) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := r.StartCommand(ctx, commandOpts("g-aaaaaa")); !errors.Is(err, ErrExists) {
		t.Errorf("a second create: %v", err)
	}
	if err := r.startAttached(ctx, "g-aaaaaa", rec.Run.ContainerID); err == nil || !strings.Contains(err.Error(), "not started again") {
		t.Errorf("a second start: %v", err)
	}
	if n := len(g.callsOf("start-attached")); n != 2 {
		t.Errorf("%d starts", n)
	}
}

// A stop ends the run as stopped, with no exit code (the status is the
// stop's); a run that ended first keeps its own result.
func TestStopCommand(t *testing.T) {
	ctx := context.Background()
	r, g, _ := verbRuntime(t)
	startCommand(t, r, commandOpts("g-aaaaaa"))
	if err := r.Stop(ctx, "g-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	rec := mustRecord(t, r, "g-aaaaaa")
	if res := rec.Run.Result; res == nil || res.Result != cmdrun.Failed || res.EndedBy != cmdrun.EndedStopped || res.ExitCode != nil || rec.Run.Ending != cmdrun.EndedStopped {
		t.Fatalf("%+v", rec.Run)
	}
	if len(g.containers) != 0 {
		t.Fatal("the stopped container was kept")
	}

	startCommand(t, r, commandOpts("g-bbbbbb"))
	g.end("g-bbbbbb", 0, false, time.Minute)
	res, err := r.StopCommand(ctx, "g-bbbbbb", cmdrun.EndedDeadline)
	if err != nil || res.Result != cmdrun.Passed {
		t.Fatalf("ended before its deadline: %+v %v", res, err)
	}
}

// The output is the head and the tail, the cut marked; none before a start.
func TestCommandOutput(t *testing.T) {
	ctx := context.Background()
	r, g, _ := verbRuntime(t)
	startCommand(t, r, commandOpts("g-aaaaaa"))
	g.head, g.tail = "ok\n", ""
	if out, err := r.CommandOutput(ctx, "g-aaaaaa"); err != nil || string(out) != "ok\n" {
		t.Fatalf("%q %v", out, err)
	}
	g.head, g.tail = strings.Repeat("h", cmdrun.OutputKeep), "X"+strings.Repeat("t", cmdrun.OutputKeep)
	out, err := r.CommandOutput(ctx, "g-aaaaaa")
	if err != nil || len(out) != 2*cmdrun.OutputKeep+len(cmdrun.OutputCut) || strings.Contains(string(out), "X") {
		t.Fatalf("%d bytes, %v", len(out), err)
	}
	delete(g.outputs, "g-aaaaaa")
	if out, err := r.CommandOutput(ctx, "g-aaaaaa"); err != nil || out != nil {
		t.Fatalf("no output directory: %q %v", out, err)
	}
	if _, err := r.CommandOutput(ctx, "nobody"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record: %v", err)
	}
}

// A damaged records file cannot hold a pass the runtime did not make, nor
// give a command run an agent's credential or mounts.
func TestCommandRecordCheck(t *testing.T) {
	r, _, _ := verbRuntime(t)
	rec := startCommand(t, r, commandOpts("g-aaaaaa"))
	zero := 0
	for name, change := range map[string]func(*Record){
		"a pass at its deadline": func(r *Record) {
			r.Run.Result = &cmdrun.Result{Result: cmdrun.Passed, ExitCode: &zero, EndedBy: cmdrun.EndedDeadline, FinishedAt: listNow}
		},
		"a pass with no code": func(r *Record) {
			r.Run.Result = &cmdrun.Result{Result: cmdrun.Passed, EndedBy: cmdrun.EndedExit, FinishedAt: listNow}
		},
		"an auth mode":     func(r *Record) { r.LLMAuth = LLMAuthAPIKey },
		"an env":           func(r *Record) { r.Env = map[string]string{"LEVER_START": startPath} },
		"a mount":          func(r *Record) { r.Mounts = []Mount{{Source: testTree + "/x", Target: "/x"}} },
		"no command":       func(r *Record) { r.Command = nil },
		"no run":           func(r *Record) { r.Run = nil },
		"no timeout":       func(r *Record) { r.Run.TimeoutSeconds = 0 },
		"a bad ending":     func(r *Record) { r.Run.Ending = "exit" },
		"a bad boot id":    func(r *Record) { r.Run.BootID = "x" },
		"an agent command": func(r *Record) { r.Kind = KindSpawned; r.LLMAuth = LLMAuthAPIKey },
	} {
		bad := rec
		run := *rec.Run
		bad.Run, bad.Command = &run, slices.Clone(rec.Command)
		change(&bad)
		if bad.check() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := rec.check(); err != nil {
		t.Fatal(err)
	}
}

func sameResult(a, b cmdrun.Result) bool {
	return a.Result == b.Result && a.EndedBy == b.EndedBy && a.FinishedAt.Equal(b.FinishedAt) &&
		(a.ExitCode == nil) == (b.ExitCode == nil) && (a.ExitCode == nil || *a.ExitCode == *b.ExitCode)
}

// The start script, run by a real sh against a stand-in podman: an output
// a little past the head is split into the head and the rest with no byte
// lost between them (head must not read past its count), and a second start of the run is refused before podman is called.
func TestStartAttachedScript(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	podman := "#!/bin/sh\necho \"$*\" >> " + calls + "\nseq 1 400\n"
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "g-aaaaaa"), 0o700); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		cmd := exec.Command("sh", "-c", startAttachedScript, "_", root, "g-aaaaaa", "cid", "1000", "1001")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		return cmd.Run()
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	var want bytes.Buffer
	for i := 1; i <= 400; i++ {
		fmt.Fprintf(&want, "%d\n", i)
	}
	out := filepath.Join(root, "g-aaaaaa", commandOutputDir)
	var head, tail []byte
	for range 200 {
		head, _ = os.ReadFile(filepath.Join(out, "head"))
		tail, _ = os.ReadFile(filepath.Join(out, "tail"))
		if len(head)+len(tail) == want.Len() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !bytes.Equal(head, want.Bytes()[:1000]) || !bytes.Equal(tail, want.Bytes()[1000:]) {
		t.Fatalf("head %d bytes, tail %d bytes, not the output's", len(head), len(tail))
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("output dir %v %v", fi, err)
	}
	var ee *exec.ExitError
	if err := run(); !errors.As(err, &ee) || ee.ExitCode() != 27 {
		t.Fatalf("second start: %v", err)
	}
	if got, _ := os.ReadFile(calls); string(got) != "start --attach --sig-proxy=false -- cid\n" {
		t.Fatalf("podman calls %q", got)
	}
}
