package brokerctl

import (
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// createRunner answers a start's guest calls up to podman create, which it
// records and fails.
type createRunner struct {
	create       []string
	conversation string
}

func (c *createRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return c.RunStdin(ctx, nil, env, name, args...)
}

func (c *createRunner) RunIn(ctx context.Context, _ string, env map[string]string, name string, args ...string) (proc.Result, error) {
	return c.RunStdin(ctx, nil, env, name, args...)
}

func (c *createRunner) RunStdin(_ context.Context, stdin io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	argv := append([]string{name}, args...)
	if name == "timeout" {
		argv = args[2:]
	}
	switch {
	case argv[0] == "bash":
		b, _ := io.ReadAll(stdin)
		c.conversation = string(b)
		return proc.Result{}, nil
	case argv[0] == "podman" && argv[1] == "create":
		c.create = argv
		return proc.Result{Code: 125}, errors.New("exit status 125")
	case argv[0] == "podman":
		return proc.Result{}, nil
	case strings.Contains(argv[2], `case "$w"`):
		return proc.Result{Stdout: path.Join(argv[4], argv[5])}, nil
	case strings.Contains(argv[2], `/home" || exit 1`):
		return proc.Result{Stdout: argv[4] + "/" + argv[5] + "/home"}, nil
	}
	return proc.Result{}, nil
}

// What the broker asks for a spawned agent, or for a closed worker, reaches podman: dropping either
// part of the shape on the way would start an open agent, or one that can
// write its input.
func TestSpawnShapeReachesPodman(t *testing.T) {
	stubGuestHome(t)
	starts := map[string]func(broker.ShapedRuntime, agentrt.StartOpts) error{}
	for name, sh := range map[string]broker.SpawnShape{"plain": {}, "closed": {EgressClosed: true}, "input": {Input: true}, "closed, input": {EgressClosed: true, Input: true}, "conversation": {Conversation: strings.NewReader("transcript")}} {
		starts[name] = func(r broker.ShapedRuntime, o agentrt.StartOpts) error {
			return r.StartSpawnedShaped(context.Background(), o, sh)
		}
	}
	starts["closed worker"] = func(r broker.ShapedRuntime, o agentrt.StartOpts) error {
		return r.StartWorkerClosed(context.Background(), o)
	}
	const capDrop, inputMount = "--cap-drop=all", ",dst=/workspace/input,ro"
	for sh, start := range starts {
		run := &createRunner{}
		st := state.ForConfig(t.TempDir())
		id, err := st.EnsureInstanceID()
		if err != nil {
			t.Fatal(err)
		}
		pr, err := HostRuntime(wiringApp(t.TempDir(), ""), st, run, "1000", id, "192.168.5.2")
		if err != nil {
			t.Fatal(err)
		}
		if err := pr.SetMigrationDone(); err != nil {
			t.Fatal(err)
		}
		o := adoptionOpts("s-aaaaaa")
		o.Volumes[0].Source = pr.StartDir("s-aaaaaa")
		err = start(BrokerRuntime(pr).(broker.ShapedRuntime), o)
		if run.create == nil {
			t.Fatalf("%s: podman create did not run: %v", sh, err)
		}
		if got := slices.Contains(run.create, capDrop); got != strings.HasPrefix(sh, "closed") {
			t.Errorf("%s: closed in podman's argv = %v", sh, got)
		}
		if got := strings.Contains(strings.Join(run.create, " "), inputMount); got != strings.HasSuffix(sh, "input") {
			t.Errorf("%s: the input in podman's argv = %v", sh, got)
		}
		if got := run.conversation == "transcript"; got != (sh == "conversation") {
			t.Errorf("%s: the conversation put in the home = %q", sh, run.conversation)
		}
	}
}

// The runtime the broker serves with knows the broker's address as the guest
// resolved it, and the broker whether the jail is closed.
func TestDispatchConfigWiresEgress(t *testing.T) {
	stubGuestHome(t)
	be, err := registry.Select("orbstack", proc.RealRunner{}, "lever-demo")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []config.EgressMode{config.EgressOpen, config.EgressClosed} {
		app := wiringApp(t.TempDir(), "")
		app.Egress = mode
		app.Broker.JailPort = 9443
		d, err := dispatchConfig(app, state.ForConfig(t.TempDir()), be, ServeEnv{JailUser: "jail", JailUID: "501", HostAliasIP: "192.168.5.2"}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if got := d.Runtime.(brokerRuntime).BrokerAddr().String(); got != "192.168.5.2:9443" {
			t.Errorf("%s: the runtime's broker address is %s", mode, got)
		}
		if d.JailClosed != (mode == config.EgressClosed) {
			t.Errorf("%s: JailClosed = %v", mode, d.JailClosed)
		}
	}
}
