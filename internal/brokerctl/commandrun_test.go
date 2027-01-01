package brokerctl

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cmdrun"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// runGuest answers the guest scripts a settled command run reads: its
// boot key, the status its attach recorded ("" for none), its container's
// state and its output files.
type runGuest struct {
	mu         sync.Mutex
	boot, pid1 string
	attached   string
	state      map[string]any
	head, tail string
	removed    bool
}

func (g *runGuest) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return g.RunStdin(ctx, nil, env, name, args...)
}

func (g *runGuest) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return g.RunStdin(ctx, nil, env, name, args...)
}

func (g *runGuest) RunStdin(_ context.Context, _ io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	argv := append([]string{name}, args...)
	if name == "timeout" {
		argv = args[2:]
	}
	key := g.boot + "\n" + g.pid1 + "\n"
	switch {
	case argv[0] == "podman" && argv[1] == "rm":
		g.removed = true
		return proc.Result{}, nil
	case argv[0] == "sh" && strings.Contains(argv[2], "{{json .State}}"):
		b, _ := json.Marshal(g.state)
		return proc.Result{Stdout: key + "status " + cmp.Or(g.attached, "-") + "\n" + string(b) + "\n"}, nil
	case argv[0] == "sh" && strings.Contains(argv[2], "wc -c"):
		if g.attached == "" {
			return proc.Result{Stdout: strconv.Itoa(len(g.head)) + " -1\n" + g.head}, nil
		}
		return proc.Result{Stdout: strconv.Itoa(len(g.head)) + " " + strconv.Itoa(len(g.tail)) + "\n" + g.head + g.tail}, nil
	}
	return proc.Result{Code: 1}, proc.ErrUnscripted
}

// A command run settled through the broker's runtime: the guest's own
// answers go through podmanrt's reading of them and cmdrun.Judge, so a
// pass needs podman's exit 0 and the attach's, in the boot the run started
// in.
func TestACommandRunSettledThroughTheBrokersRuntime(t *testing.T) {
	const boot, cid = "11111111-2222-3333-4444-555555555555", "abababababababababababababababababababababababababababababababab"
	started := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, pid1, attached string
		exit                 int
		byUser               bool
		want, endedBy        string
		output               string
	}{
		{name: "passed", pid1: "100", attached: "0", want: cmdrun.Passed, endedBy: cmdrun.EndedExit, output: "ok\n"},
		{name: "failed", pid1: "100", attached: "2", exit: 2, want: cmdrun.Failed, endedBy: cmdrun.EndedExit, output: "ok\n"},
		{name: "no attach status", pid1: "100", want: cmdrun.Unknown, endedBy: cmdrun.EndedLost, output: "ok\n" + cmdrun.OutputNotCaptured},
		{name: "a machine restart", pid1: "999", attached: "0", want: cmdrun.Unknown, endedBy: cmdrun.EndedLost, output: "ok\n"},
		{name: "stopped from outside", pid1: "100", attached: "0", byUser: true, want: cmdrun.Failed, endedBy: cmdrun.EndedStopped, output: "ok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := podmanrt.OpenStore(filepath.Join(dir, "agents.json"), filepath.Join(dir, "agents.lock"))
			if err != nil {
				t.Fatal(err)
			}
			g := &runGuest{boot: boot, pid1: tc.pid1, attached: tc.attached, head: "ok\n",
				state: map[string]any{"Status": "exited", "ExitCode": tc.exit, "StartedAt": started, "FinishedAt": started.Add(time.Minute), "StoppedByUser": tc.byUser}}
			pr, err := podmanrt.New(podmanrt.Config{
				Runner: g, Store: store, InstanceID: strings.Repeat("a", 32),
				Project: "lever", Tree: "/lever", UID: "501", GuestHome: "/home/lever",
				LockDir: filepath.Join(dir, "locks"), InstructionsDir: filepath.Join(dir, "instructions"),
				Now: func() time.Time { return started.Add(time.Hour) },
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Put(podmanrt.Record{
				Name: "g-aaaaaa", ID: strings.Repeat("b", 32), Kind: podmanrt.KindCommand, Image: "lever.local/agent:1",
				Workspace: "gates/g-aaaaaa", Desired: podmanrt.DesiredRunning, NextStart: podmanrt.NextFresh, CreatedAt: started,
				Command: []string{"make", "test"},
				Run:     &podmanrt.Run{TimeoutSeconds: 1800, ContainerID: cid, BootID: boot + ":100"},
			}); err != nil {
				t.Fatal(err)
			}
			var rt broker.CommandRuntime = brokerRuntime{pr}
			res, done, err := rt.SettleCommand(context.Background(), "g-aaaaaa")
			if err != nil || !done || res.Result != tc.want || res.EndedBy != tc.endedBy {
				t.Fatalf("%+v %v %v", res, done, err)
			}
			if !g.removed {
				t.Fatal("the ended container was not removed")
			}
			out, err := rt.CommandOutput(context.Background(), "g-aaaaaa")
			if err != nil || string(out) != tc.output {
				t.Fatalf("output %q %v", out, err)
			}
		})
	}
}
