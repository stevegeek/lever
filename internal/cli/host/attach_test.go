package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/cli/clitest"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/testutil"
)

func attachApp() *config.App {
	return &config.App{
		Name: "assistant",
		Workers: []config.Worker{
			{Name: "scratch", Dir: "workers/scratch"},
			{Name: "worker", Dir: "workers/worker"},
		},
	}
}

func wantAttachTarget(t *testing.T, to, wantSlug string) {
	t.Helper()
	slug, err := attachTarget(attachApp(), to)
	if err != nil {
		t.Fatalf("attachTarget: %v", err)
	}
	if slug != wantSlug {
		t.Fatalf("got %q, want %s", slug, wantSlug)
	}
}

func TestAttachTargetDefaultsToManager(t *testing.T) { wantAttachTarget(t, "", "assistant") }

func TestAttachTargetManagerByName(t *testing.T) { wantAttachTarget(t, "assistant", "assistant") }

func TestAttachTargetWorker(t *testing.T) { wantAttachTarget(t, "scratch", "scratch") }

func TestAttachTargetUnknownListsValidNames(t *testing.T) {
	_, err := attachTarget(attachApp(), "nope")
	if err == nil {
		t.Fatal("want error for unknown name")
	}
	testutil.WantErrContaining(t, err, "nope", "assistant", "scratch", "worker")
}

// TestAttachNamePositionalIsNotAConfigPath: the positional is the agent name
// and config comes from the CWD; taking "scratch" as a config path would fail
// before the jail-not-up hint.
func TestAttachNamePositionalIsNotAConfigPath(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	sb := &stubBackend{resolveRunUserErr: fmt.Errorf("machine %q does not exist", "lever-demo")}
	root := stubRoot(sb)
	_, err := clitest.Exec(t, root, "attach", "scratch")
	wantJailNotUp(t, err)
}

// TestAttachIsPassiveWhenJailNotUp: attach against a down jail fails fast with
// a `lever start` hint and never provisions the machine.
func TestAttachIsPassiveWhenJailNotUp(t *testing.T) {
	dir := writeInstance(t, managerYAML)
	t.Chdir(dir)

	sb := &stubBackend{resolveRunUserErr: fmt.Errorf("machine %q does not exist", "lever-demo")}
	root := stubRoot(sb)
	_, err := clitest.Exec(t, root, "attach")
	wantJailNotUp(t, err)
	if sb.up {
		t.Fatal("attach must never call EnsureUp — it must not provision the jail")
	}
}

// One argv shape for the manager and a worker: podman exec into the
// container id Lever's labels resolve (never a name), as the agent's user.
// Nothing is staged, and no token is anywhere in the argv.
func TestAttachOnePathForEveryAgent(t *testing.T) {
	host := proc.NewFakeRunner()
	sb := &stubBackend{runner: host}
	for _, agent := range []string{"assistant", "deal-1"} {
		id := strings.Repeat(agent[:1], 64)
		var out bytes.Buffer
		argv, err := prepareAttach(context.Background(), &out, sb, agent, false,
			func(_ context.Context, got string) (string, error) {
				if got != agent {
					t.Fatalf("resolved %q, want %q", got, agent)
				}
				return id, nil
			})
		if err != nil {
			t.Fatalf("prepareAttach %s: %v", agent, err)
		}
		want := []string{"stub-attach", "podman", "exec", "-it", "--user", jail.AgentUser, id, "tmux", "attach", "-t", "lever"}
		if strings.Join(argv, " ") != strings.Join(want, " ") {
			t.Fatalf("%s: argv = %q, want %q", agent, argv, want)
		}
	}
	if len(host.Calls) != 0 {
		t.Fatalf("an attach stages nothing; got %d call(s)", len(host.Calls))
	}
	var out bytes.Buffer
	// No running container of its own, or no runtime: no attach at all.
	if _, err := prepareAttach(context.Background(), &out, sb, "assistant", false,
		func(context.Context, string) (string, error) { return "", errors.New("not running") }); err == nil {
		t.Fatal("attached with no container")
	}
	if _, err := prepareAttach(context.Background(), &out, sb, "assistant", false, nil); err == nil {
		t.Fatal("attached with no resolver")
	}
}

// stubDetachOthers replaces the detachOtherClients seam, answers n, and
// returns the refs it was asked about.
func stubDetachOthers(t *testing.T, n int, err error) *[]string {
	t.Helper()
	var refs []string
	old := detachOtherClients
	detachOtherClients = func(_ context.Context, _ proc.Runner, ref string) (int, error) {
		refs = append(refs, ref)
		return n, err
	}
	t.Cleanup(func() { detachOtherClients = old })
	return &refs
}

// noAttachBinary empties PATH, so the attach fails before it starts
// anything.
func noAttachBinary(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

// By default an attach leaves other terminals attached; with --detach-others
// they are detached first (a stale one can freeze the view), and the count is
// printed.
func TestDetachBeforeAttach(t *testing.T) {
	for _, tc := range []struct {
		name         string
		detachOthers bool
		n            int
		err          error
		want         string
		asked        bool
	}{
		{"default keeps others", false, 3, nil, "", false},
		{"one stale", true, 1, nil, `lever: detached 1 other terminal attached to "assistant" (--detach-others)`, true},
		{"two", true, 2, nil, "detached 2 other terminals", true},
		{"none", true, 0, nil, "", true},
		{"probe fails", true, 0, errors.New("podman: no"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs := stubDetachOthers(t, tc.n, tc.err)
			var out bytes.Buffer
			detachBeforeAttach(context.Background(), &out, proc.NewFakeRunner(), "assistant", "lever--assistant", tc.detachOthers)
			if tc.asked != (len(*refs) == 1) || (tc.asked && (*refs)[0] != "lever--assistant") {
				t.Fatalf("refs = %q, want asked %t", *refs, tc.asked)
			}
			got := out.String()
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Errorf("output %q, want %q", got, tc.want)
			}
		})
	}
}

// The attach (`lever attach`, and `lever start` on a terminal or off one)
// detaches other terminals only when asked, and before it attaches.
func TestAttachDetachesOnlyWhenAsked(t *testing.T) {
	for _, detachOthers := range []bool{false, true} {
		t.Run(fmt.Sprintf("detach-others=%t", detachOthers), func(t *testing.T) {
			noAttachBinary(t)
			refs := stubDetachOthers(t, 1, nil)
			sb := &stubBackend{runner: proc.NewFakeRunner()}
			var out bytes.Buffer
			argv, err := prepareAttach(context.Background(), &out, sb, "assistant", detachOthers,
				func(context.Context, string) (string, error) { return "lever--assistant", nil })
			if err == nil {
				err = attachChild(argv, nil, nil, nil)
			}
			testutil.WantErrContaining(t, err, "stub-attach")
			if got := len(*refs) == 1 && (*refs)[0] == "lever--assistant"; got != detachOthers || len(*refs) > 1 {
				t.Fatalf("detach refs = %q with --detach-others=%t", *refs, detachOthers)
			}
			if said := strings.Contains(out.String(), "detached 1 other terminal"); said != detachOthers {
				t.Errorf("output %q with --detach-others=%t", out.String(), detachOthers)
			}
		})
	}
}

// `lever attach` keeps the other terminals by default and detaches them
// with --detach-others, end to end through the command.
func TestAttachCommandDetachOthersFlag(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		asked bool
	}{
		{[]string{"attach"}, false},
		{[]string{"attach", "--detach-others"}, true},
		{[]string{"attach", "scratch", "--detach-others"}, true},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			dir := writeInstance(t, managerYAML+"workers:\n  - name: scratch\n    dir: workers/scratch\n")
			t.Chdir(dir)
			noAttachBinary(t)
			refs := stubDetachOthers(t, 0, nil)
			oldResolver := attachResolver
			attachResolver = func(backend.Backend, *config.App, state.State) containerResolver {
				return func(_ context.Context, agent string) (string, error) { return "lever--" + agent + "-id", nil }
			}
			t.Cleanup(func() { attachResolver = oldResolver })
			sb := &stubBackend{runner: proc.NewFakeRunner()}
			_, err := clitest.Exec(t, stubRoot(sb), tc.args...)
			// The attach reached its binary lookup, so the detach decision was made.
			testutil.WantErrContaining(t, err, "stub-attach")
			if (len(*refs) == 1) != tc.asked || len(*refs) > 1 {
				t.Fatalf("detach refs = %q, want asked %t", *refs, tc.asked)
			}
			if tc.asked && !strings.HasPrefix((*refs)[0], "lever--") {
				t.Errorf("detach ref %q is not an agent container", (*refs)[0])
			}
		})
	}
}

// Both attaching verbs take --detach-others, off by default, and not --shared.
func TestAttachAndUpDetachOthersFlag(t *testing.T) {
	root := stubRoot(&stubBackend{})
	for _, verb := range []string{"attach", "start"} {
		c, _, err := root.Find([]string{verb})
		if err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		f := c.Flags().Lookup("detach-others")
		if f == nil || f.Value.Type() != "bool" || f.DefValue != "false" {
			t.Errorf("%s: --detach-others = %+v, want a bool flag defaulting to false", verb, f)
		}
		if c.Flags().Lookup("shared") != nil {
			t.Errorf("%s: --shared must be gone", verb)
		}
	}
}
