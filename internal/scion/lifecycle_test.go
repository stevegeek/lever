package scion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/proc"
)

func TestListParsesAgents(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /g/a --non-interactive", proc.Result{Stdout: `[{"slug":"a","phase":"running","activity":"building"}]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/g/a")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 1 || agents[0].Slug != "a" || agents[0].Phase != "running" || agents[0].Activity != "building" {
		t.Fatalf("agents=%+v", agents)
	}
}

// scion's stderr settings warning contains brackets and would break the JSON
// parse, so List reads stdout alone.
func TestListIgnoresStderrWarnings(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{
		Stdout: `[{"slug":"a","phase":"running"}]`,
		Stderr: "2026/09/22 21:39:27 WARN settings file contains unrecognized keys (these will be ignored) keys=\"[hub.project_id server]\"\n",
	})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 1 || agents[0].Slug != "a" {
		t.Fatalf("agents=%+v", agents)
	}
}

// fakeScion scripts the --role probe and the start. The two keys must not
// overlap as prefixes, or FakeRunner's prefix match is not deterministic.
func fakeScion(roleSupported bool) *proc.FakeRunner {
	f := proc.NewFakeRunner()
	help := "Flags:\n      --harness-auth string   Override auth method\n"
	if roleSupported {
		help += "      --role string   Agent authorization role\n"
	}
	f.Script("scion start --help", proc.Result{Stdout: help})
	f.Script("scion -g", proc.Result{})
	return f
}

// startArgv is the argv of the last call; the capability probe runs first.
func startArgv(f *proc.FakeRunner) string {
	return strings.Join(f.Calls[len(f.Calls)-1].Args, " ")
}

func TestStartArgv(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "do x", Harness: "claude", Project: "/g/a", Image: "img:1", Workspace: "/lever"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := startArgv(f)
	for _, want := range []string{"-g /g/a", "start --harness claude", "-- a do x", "--harness-auth oauth-token", "--image img:1", "--workspace /lever"} {
		if !strings.Contains(got, want) {
			t.Fatalf("argv %q missing %q", got, want)
		}
	}
}

// On a scion without roles the flag must be omitted, or no agent could start;
// omitting it widens nothing there.
func TestStartOmitsRoleFlagWhenUnsupported(t *testing.T) {
	assertStartArgvLacks(t, "--role", "must not carry --role on a scion that has no such flag")
}

func assertStartArgvLacks(t *testing.T, flag, why string) {
	t.Helper()
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := startArgv(f); strings.Contains(got, flag) {
		t.Fatalf("argv %q %s", got, why)
	}
}

// Security-critical: on a scion with roles, lever must stamp baseline even
// when the instance named no role, because scion's unspecified-role default is
// full (agent create, lifecycle and project-secret-read).
func TestStartStampsBaselineWhenRolesSupported(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{}) // no role configured
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := startArgv(f); !strings.Contains(got, "--role baseline") {
		t.Fatalf("argv %q must stamp --role baseline; scion#1090 defaults an unspecified role to FULL", got)
	}
}

// A configured role overrides the default, so an operator can widen or narrow
// deliberately.
func TestStartStampsConfiguredRole(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{AgentRole: "readonly"})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", APIKey: true}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := startArgv(f)
	if !strings.Contains(got, "--role readonly") {
		t.Fatalf("argv %q missing the configured --role readonly", got)
	}
}

// Asking for a role a scion cannot honour must fail loudly, not silently drop
// it.
func TestStartRejectsConfiguredRoleWhenUnsupported(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{AgentRole: "baseline"})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"})
	if err == nil {
		t.Fatal("expected an error: the configured role cannot be honoured")
	}
	if !strings.Contains(err.Error(), "1089") {
		t.Errorf("error should explain which scion change is missing, got %v", err)
	}
}

// A probe that cannot answer must fail closed: guessing "unsupported" could
// grant full authority.
func TestStartFailsClosedWhenProbeFails(t *testing.T) {
	f := proc.NewFakeRunner() // nothing scripted: the probe errors
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"})
	if err == nil {
		t.Fatal("expected an error: agent-role support could not be determined")
	}
	if !strings.Contains(err.Error(), "agent-role support") {
		t.Errorf("error should name the probe, got %v", err)
	}
}

// The probe runs on every start, not once per client (see RolesSupported).
func TestRoleProbeRunsOnEveryStart(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{})
	for i := 0; i < 3; i++ {
		if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
	}
	probes := 0
	for _, call := range f.Calls {
		if strings.Join(call.Args, " ") == "start --help" {
			probes++
		}
	}
	if probes != 3 {
		t.Errorf("probed %d times across 3 starts, want 3 (a memoised verdict can outlive the binary)", probes)
	}
}

func TestStartWorkspaceSubdirEmitsRelativeFlag(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", WorkspaceSubdir: "workers/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := startArgv(f)
	if !strings.Contains(got, "--workspace workers/a") {
		t.Fatalf("argv %q must contain --workspace workers/a", got)
	}
	if strings.Contains(got, "--workspace /") {
		t.Fatalf("argv %q must not emit an absolute --workspace when a subdir is set (the relative form is what scopes the mount to the subtree)", got)
	}
}

func TestStartWorkspaceSubdirWinsOverWorkspace(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", Workspace: "/lever", WorkspaceSubdir: "workers/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := startArgv(f)
	if !strings.Contains(got, "--workspace workers/a") || strings.Contains(got, "--workspace /lever") {
		t.Fatalf("subdir must take precedence over absolute workspace; argv %q", got)
	}
}

func TestStartModelEmitsFlag(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", Model: "claude-opus-5"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := startArgv(f); !strings.Contains(got, "--model claude-opus-5") {
		t.Fatalf("argv %q must contain --model claude-opus-5", got)
	}
}

// An unset model must leave the flag out entirely: an empty --model "" would
// hand scion a value it cannot resolve.
func TestStartWithoutModelOmitsFlag(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	for _, arg := range f.Calls[len(f.Calls)-1].Args {
		if arg == "--model" {
			t.Fatalf("argv %q must not mention --model when no model is configured", startArgv(f))
		}
	}
}

func TestStartAPIKeyUsesAPIKeyAuth(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	// api-key mode must not request oauth-token: no CLAUDE_CODE_OAUTH_TOKEN
	// exists in that mode.
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Harness: "claude", Project: "/g/a", APIKey: true}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got := startArgv(f)
	if !strings.Contains(got, "--harness-auth api-key") {
		t.Fatalf("api-key Start argv %q must use --harness-auth api-key", got)
	}
	if strings.Contains(got, "oauth-token") {
		t.Fatalf("api-key Start argv %q must NOT request oauth-token auth", got)
	}
}

func TestStartOmitsWorkspaceWhenEmpty(t *testing.T) {
	assertStartArgvLacks(t, "--workspace", "should not contain --workspace when Workspace empty")
}

func TestResumeStopSuspendResetAuthArgv(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{})
	c := New(f, Options{})
	_ = c.Resume(context.Background(), "a", "/g/a")
	_ = c.Stop(context.Background(), "a", "/g/a")
	_ = c.Suspend(context.Background(), "a", "/g/a")
	_ = c.ResumeForce(context.Background(), "a", "/g/a")
	_ = c.ResetAuth(context.Background(), "a", "/g/a")
	joined := []string{}
	for _, cc := range f.Calls {
		joined = append(joined, strings.Join(cc.Args, " "))
	}
	all := strings.Join(joined, "|")
	want := "resume a -g /g/a --non-interactive|stop a -g /g/a --non-interactive|suspend a -g /g/a --non-interactive|" +
		"resume a --force -g /g/a --non-interactive|reset-auth a -g /g/a --non-interactive"
	if all != want {
		t.Fatalf("argv =\n %q\nwant\n %q", all, want)
	}
}

func TestListParsesContainerStatusAndIgnoresUnknownFields(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: `[
		{"slug":"assistant","phase":"running","containerStatus":"running","other":"ignored"},
		{"slug":"scratch","phase":"suspended","containerStatus":"stopped"}
	]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := strings.Join(f.Calls[0].Args, " ")
	if want := "list --format json -g /lever --non-interactive"; got != want {
		t.Fatalf("argv = %q, want exactly %q", got, want)
	}
	if len(agents) != 2 {
		t.Fatalf("agents=%+v", agents)
	}
	if agents[0].Slug != "assistant" || agents[0].Phase != "running" || agents[0].ContainerStatus != "running" {
		t.Fatalf("agents[0]=%+v", agents[0])
	}
	if agents[1].Slug != "scratch" || agents[1].Phase != "suspended" || agents[1].ContainerStatus != "stopped" {
		t.Fatalf("agents[1]=%+v", agents[1])
	}
}

func TestListEmptyStdoutIsEmptySlice(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: "   \n"})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(agents) != 0 {
		t.Fatalf("agents=%+v, want empty slice", agents)
	}
}

func TestListMalformedJSONErrors(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion list --format json -g /lever --non-interactive", proc.Result{Stdout: `[{"slug": "a", `})
	c := New(f, Options{})
	if _, err := c.List(context.Background(), "/lever"); err == nil {
		t.Fatal("expected error parsing malformed JSON")
	}
}

func TestDeleteArgv(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{})
	c := New(f, Options{})
	if err := c.Delete(context.Background(), "scratch", "/lever"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got := startArgv(f)
	if want := "delete scratch -g /lever --non-interactive"; got != want {
		t.Fatalf("argv = %q, want exactly %q", got, want)
	}
}

// scion delete exits 0 for a delete the hub accepted (202) but whose
// completion its own wait did not see; lever does not report that as done.
func TestDeleteAcceptedButUnconfirmed(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion delete", proc.Result{Stdout: "Using hub: http://127.0.0.1:8080\nDeleting agent 'scratch'...\n" +
		"Agent 'scratch': delete accepted; cannot observe completion; local worktree kept (still running when the wait ended).\n"})
	c := New(f, Options{})
	err := c.Delete(context.Background(), "scratch", "/lever")
	if !errors.Is(err, agentrt.ErrDeleteUnconfirmed) {
		t.Fatalf("Delete err = %v, want ErrDeleteUnconfirmed", err)
	}
	if !strings.Contains(err.Error(), "still running when the wait ended") || !strings.Contains(err.Error(), "scratch") {
		t.Fatalf("error lacks scion's reason or the agent: %v", err)
	}
	f = proc.NewFakeRunner()
	f.Script("scion delete", proc.Result{Stdout: "Deleting agent 'scratch'...\nCleaned up locally: scratch\nAgent 'scratch' deleted via Hub.\n"})
	if err := New(f, Options{}).Delete(context.Background(), "scratch", "/lever"); err != nil {
		t.Fatalf("confirmed delete: %v", err)
	}
}

func TestAttachArgvNotRun(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion"})
	argv := c.AttachArgv("a", "/g/a")
	want := []string{"scion", "attach", "a", "-g", "/g/a"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Fatalf("argv=%v", argv)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("AttachArgv must NOT execute anything")
	}
}

// TestAttachArgvNeverEmbedsHubToken: the attach argv lands on a host command
// line that ps shows to every local user, so the controller PAT must not
// appear in it.
func TestAttachArgvNeverEmbedsHubToken(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion", HubTokenSource: func() string { return "pat123" }})
	argv := c.AttachArgv("a", "/g/a")
	want := []string{"scion", "attach", "a", "-g", "/g/a"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Fatalf("argv=%v, want=%v", argv, want)
	}
	if got := c.HubToken(); got != "pat123" {
		t.Fatalf("HubToken() = %q, want the lazy source's value", got)
	}
}

// TestAttachArgvOmitsHubTokenWhenEmpty: no token means no env prefix at all.
func TestAttachArgvOmitsHubTokenWhenEmpty(t *testing.T) {
	f := proc.NewFakeRunner()
	c := New(f, Options{Bin: "scion"})
	argv := c.AttachArgv("a", "/g/a")
	for _, tok := range argv {
		if strings.HasPrefix(tok, "SCION_HUB_TOKEN=") || tok == "env" {
			t.Fatalf("argv=%v should not contain an env/SCION_HUB_TOKEN prefix when no token set", argv)
		}
	}
}

// TestAttachArgvPinsTheHubEndpoint: attach execs scion directly, so it must
// carry the endpoint itself rather than fall back to the jail's persisted one
// (see AttachArgv).
func TestAttachArgvPinsTheHubEndpoint(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{HubEndpoint: "http://127.0.0.1:8080"})
	argv := strings.Join(c.AttachArgv("a", "/g/a"), " ")
	if !strings.Contains(argv, "SCION_HUB_ENDPOINT=http://127.0.0.1:8080") {
		t.Fatalf("attach argv must pin the hub endpoint, got %q", argv)
	}
	if !strings.HasPrefix(argv, "env ") {
		t.Fatalf("env assignments must lead the argv, got %q", argv)
	}
}

// The endpoint rides an `env` prefix and the scion command follows it; the
// token does not ride along (see TestAttachArgvNeverEmbedsHubToken).
func TestAttachArgvCarriesEndpointWithoutToken(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{
		HubEndpoint:    "http://127.0.0.1:8080",
		HubTokenSource: func() string { return "tok" },
	})
	argv := c.AttachArgv("a", "/g/a")
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "SCION_HUB_ENDPOINT=http://127.0.0.1:8080") {
		t.Fatalf("the endpoint assignment must be present, got %q", joined)
	}
	if strings.Contains(joined, "tok") {
		t.Fatalf("the token must not be present, got %q", joined)
	}
	if i := indexOf(argv, "attach"); i < 0 || argv[i-1] != "scion" {
		t.Fatalf("the scion attach command must follow the env prefix, got %q", joined)
	}
}

func indexOf(argv []string, want string) int {
	for i, a := range argv {
		if a == want {
			return i
		}
	}
	return -1
}

// With neither a token nor an endpoint there is no env prefix at all.
func TestAttachArgvHasNoEnvPrefixWhenNothingToPin(t *testing.T) {
	c := New(proc.NewFakeRunner(), Options{})
	argv := c.AttachArgv("a", "/g/a")
	if argv[0] == "env" {
		t.Fatalf("no env assignments means no env prefix, got %q", strings.Join(argv, " "))
	}
}

// Standing instructions must never cross argv (see TaskArgvBudget): they go as
// JSON inline config on stdin, while the task stays positional.
func TestStartInstructionsGoOverStdinNotArgv(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	manual := "# Manual\n\nIt's \"quoted\", has a\ttab and a trailing newline.\n"
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "boot", Project: "/g/a", Instructions: manual}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	last := f.Calls[len(f.Calls)-1]
	argv := strings.Join(last.Args, " ")
	if !strings.Contains(argv, "--config -") {
		t.Fatalf("argv %q must ask scion to read inline config from stdin", argv)
	}
	if !strings.HasSuffix(argv, " -- a boot") {
		t.Fatalf("argv %q must keep the task positional", argv)
	}
	if strings.Contains(argv, "Manual") {
		t.Fatalf("argv %q must not carry the instructions text", argv)
	}
	if !strings.HasPrefix(strings.TrimSpace(last.Stdin), "{") {
		t.Fatalf("stdin must be JSON (scion picks its JSON parser on a leading brace), got %q", last.Stdin)
	}
	var body struct {
		AgentInstructions string `json:"agent_instructions"`
	}
	if err := json.Unmarshal([]byte(last.Stdin), &body); err != nil {
		t.Fatalf("stdin is not valid JSON: %v (%q)", err, last.Stdin)
	}
	if body.AgentInstructions != manual {
		t.Fatalf("agent_instructions = %q, want the manual verbatim %q", body.AgentInstructions, manual)
	}
}

// Without instructions there is no --config and nothing on stdin.
func TestStartWithoutInstructionsOmitsConfigAndStdin(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	last := f.Calls[len(f.Calls)-1]
	for _, arg := range last.Args {
		if arg == "--config" {
			t.Fatalf("argv %q must not mention --config when no instructions are configured", startArgv(f))
		}
	}
	if last.Stdin != "" {
		t.Fatalf("nothing may be written to scion's stdin without instructions, got %q", last.Stdin)
	}
}

// An oversized task fails by name before any scion call, not even the --role
// probe.
func TestStartRefusesOversizedTaskBeforeAnyScionCall(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: strings.Repeat("x", agentrt.TaskArgvBudget+1), Project: "/g/a"})
	var tl *agentrt.TaskTooLongError
	if !errors.As(err, &tl) {
		t.Fatalf("want *TaskTooLongError, got %v", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("no scion call may be made for a task that cannot start; got %d call(s)", len(f.Calls))
	}
}

// Over-cap instructions never reach scion, where they would fail as an opaque
// transport error.
func TestStartRefusesOversizedInstructionsBeforeAnyScionCall(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", Instructions: strings.Repeat("m", agentrt.MaxInstructionsBytes+1)})
	if err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("want the named cap error, got %v", err)
	}
	if len(f.Calls) != 0 {
		t.Fatalf("no scion call may be made for instructions that cannot be sent; got %d", len(f.Calls))
	}
}

// TestListDecodesImage: List must carry the image the record was created with.
func TestListDecodesImage(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{Stdout: `[{"slug":"assistant","phase":"running","containerStatus":"Up 1 day","image":"scionlocal/lever-claude:arm64"}]`})
	agents, err := New(f, Options{}).List(context.Background(), "/lever")
	if err != nil {
		t.Fatal(err)
	}
	if a := agentrt.FindAgent(agents, "assistant"); a == nil || a.Image != "scionlocal/lever-claude:arm64" {
		t.Fatalf("image not decoded: %+v", agents)
	}
}

// Both positionals are chosen by an untrusted caller, so every flag comes
// first and the positionals sit behind -- (see startArgs).
func TestStartArgvPutsFlagsFirstThenTerminatorThenPositionals(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "do x", Harness: "claude", Project: "/g/a",
		Image: "img:1", Model: "m1", WorkspaceSubdir: "workers/a", Instructions: "manual"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	args := f.Calls[len(f.Calls)-1].Args
	want := []string{"-g", "/g/a", "start", "--harness", "claude", "--harness-auth", "oauth-token",
		"--role", "baseline", "--image", "img:1", "--model", "m1", "--workspace", "workers/a",
		"--config", "-", "--non-interactive", "--", "a", "do x"}
	if strings.Join(args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv =\n %q\nwant\n %q", args, want)
	}
}

// startArgs is tested directly because Start's CheckTask refuses a
// flag-shaped task first; the argv shape must hold on its own.
func TestStartArgsKeepsFlagShapedTaskPositional(t *testing.T) {
	for _, task := range []string{"--config=/lever/x.json", "--no-auth", "--", "-b"} {
		args := startArgs(agentrt.StartOpts{Worker: "a", Task: task, Project: "/g/a"}, "")
		i := indexOf(args, "--")
		if i < 0 {
			t.Fatalf("task %q: argv %q has no -- terminator", task, args)
		}
		if got := args[i+1:]; len(got) != 2 || got[0] != "a" || got[1] != task {
			t.Fatalf("task %q: positionals after -- = %q, want [a %q]", task, got, task)
		}
		for _, a := range args[:i] {
			if a == task {
				t.Fatalf("task %q: appears before the -- terminator in %q", task, args)
			}
		}
	}
}

// Defence in depth under the argv shape: a flag-shaped task is refused by name
// before any scion call.
func TestStartRefusesFlagShapedTaskBeforeAnyScionCall(t *testing.T) {
	for _, task := range []string{"--config=/x", "--", "-b"} {
		f := fakeScion(false)
		c := New(f, Options{})
		err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: task, Project: "/g/a"})
		var fe *agentrt.TaskFlagError
		if !errors.As(err, &fe) {
			t.Fatalf("task %q: want *TaskFlagError, got %v", task, err)
		}
		if len(f.Calls) != 0 {
			t.Fatalf("task %q: no scion call may be made; got %d call(s)", task, len(f.Calls))
		}
	}
}

// Volumes or env alone still send the inline config on stdin, and the argv
// shape is unchanged.
func TestStartVolumesAndEnvGoOverStdin(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "do x", Project: "/g/a", WorkspaceSubdir: "workers/a",
		Volumes: []agentrt.VolumeMount{{Source: "/run/user/501/lever/tickets/a", Target: "/run/lever", ReadOnly: true}},
		Env:     map[string]string{"LEVER_BOOTSTRAP": "/run/lever/bootstrap.json"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	last := f.Calls[len(f.Calls)-1]
	want := []string{"-g", "/g/a", "start", "--harness", "claude", "--harness-auth", "oauth-token",
		"--role", "baseline", "--workspace", "workers/a", "--config", "-", "--non-interactive", "--", "a", "do x"}
	if strings.Join(last.Args, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv =\n %q\nwant\n %q", last.Args, want)
	}
	var body struct {
		AgentInstructions *string               `json:"agent_instructions"`
		Volumes           []agentrt.VolumeMount `json:"volumes"`
		Env               map[string]string     `json:"env"`
	}
	if err := json.Unmarshal([]byte(last.Stdin), &body); err != nil {
		t.Fatalf("stdin is not valid JSON: %v (%q)", err, last.Stdin)
	}
	if body.AgentInstructions != nil {
		t.Fatalf("agent_instructions must be absent when no instructions are configured (scion treats a present empty string as inline-provided), got %q", *body.AgentInstructions)
	}
	if len(body.Volumes) != 1 || body.Volumes[0].Source != "/run/user/501/lever/tickets/a" || body.Volumes[0].Target != "/run/lever" || !body.Volumes[0].ReadOnly {
		t.Fatalf("volumes = %+v", body.Volumes)
	}
	if !strings.Contains(last.Stdin, `"read_only":true`) {
		t.Fatalf("stdin %q must spell the read-only flag the way scion's VolumeMount reads it (read_only)", last.Stdin)
	}
	if body.Env["LEVER_BOOTSTRAP"] != "/run/lever/bootstrap.json" {
		t.Fatalf("env = %v", body.Env)
	}
}

// Instructions, volumes and env share one inline config document.
func TestStartInlineConfigCarriesInstructionsVolumesAndEnvTogether(t *testing.T) {
	f := fakeScion(false)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a", Instructions: "manual",
		Volumes: []agentrt.VolumeMount{{Source: "/src", Target: "/dst", ReadOnly: true}}, Env: map[string]string{"K": "v"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	var body inlineAgentConfig
	if err := json.Unmarshal([]byte(f.Calls[len(f.Calls)-1].Stdin), &body); err != nil {
		t.Fatal(err)
	}
	if body.AgentInstructions != "manual" || len(body.Volumes) != 1 || body.Env["K"] != "v" {
		t.Fatalf("inline config = %+v", body)
	}
}

// Container limits travel as inline config resources.limits in scion's
// ResourceSpec shape, and on their own still switch the start to `--config -`.
func TestStartResourcesGoOverStdin(t *testing.T) {
	f := fakeScion(true)
	c := New(f, Options{})
	err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a",
		Resources: agentrt.Resources{Memory: "1536Mi", CPU: "1.5"}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	last := f.Calls[len(f.Calls)-1]
	if !slices.Contains(last.Args, "--config") {
		t.Fatalf("argv %q: resources alone must send the inline config", last.Args)
	}
	var body struct {
		Resources struct {
			Limits struct {
				CPU    string `json:"cpu"`
				Memory string `json:"memory"`
			} `json:"limits"`
			Requests *json.RawMessage `json:"requests"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(last.Stdin), &body); err != nil {
		t.Fatalf("stdin is not valid JSON: %v (%q)", err, last.Stdin)
	}
	if body.Resources.Limits.CPU != "1.5" || body.Resources.Limits.Memory != "1536Mi" {
		t.Fatalf("resources = %+v (stdin %q)", body.Resources, last.Stdin)
	}
	if body.Resources.Requests != nil {
		t.Fatalf("lever sends limits only, got requests in %q", last.Stdin)
	}
	// One limit alone: the other is absent, so scion's default for it applies.
	f2 := fakeScion(true)
	if err := New(f2, Options{}).Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a",
		Resources: agentrt.Resources{Memory: "2Gi"}}); err != nil {
		t.Fatal(err)
	}
	if got := f2.Calls[len(f2.Calls)-1].Stdin; !strings.Contains(got, `"resources":{"limits":{"memory":"2Gi"}}`) {
		t.Fatalf("memory-only stdin = %q", got)
	}
	// No limits: no resources key at all, and no stdin when nothing else is set.
	f3 := fakeScion(true)
	if err := New(f3, Options{}).Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "x", Project: "/g/a"}); err != nil {
		t.Fatal(err)
	}
	if last := f3.Calls[len(f3.Calls)-1]; slices.Contains(last.Args, "--config") || last.Stdin != "" {
		t.Fatalf("a start with no inline material sent config: argv %q stdin %q", last.Args, last.Stdin)
	}
}

func TestListParsesContainerID(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{Stdout: `[{"slug":"w","phase":"running","containerStatus":"Up 1 second","containerId":"abc123"}]`})
	c := New(f, Options{})
	agents, err := c.List(context.Background(), "/lever")
	if err != nil {
		t.Fatal(err)
	}
	if len(agents) != 1 || agents[0].ContainerID != "abc123" {
		t.Fatalf("agents = %+v", agents)
	}
}

// ResumeTask puts both positionals behind --, so a task can never bind as one
// of scion's flags, and refuses what Start's task checks refuse.
func TestResumeTaskArgv(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion", proc.Result{Stdout: resumedJSON})
	c := New(f, Options{})
	if err := c.ResumeTask(context.Background(), "m", "/g/m", "boot: read NOTES.md"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.Calls[0].Args, " ")
	if want := "resume --json -g /g/m --non-interactive -- m boot: read NOTES.md"; got != want {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	for _, bad := range []string{"", "--config=/x", strings.Repeat("x", agentrt.TaskArgvBudget+1)} {
		if err := c.ResumeTask(context.Background(), "m", "/g/m", bad); err == nil {
			t.Fatalf("task %.20q: want refusal", bad)
		}
	}
	if len(f.Calls) != 1 {
		t.Fatalf("a refused task reached scion: %d calls", len(f.Calls))
	}
}

// resumedJSON is scion's --json answer to a resume that started the record.
const resumedJSON = `{
  "status": "success",
  "command": "start",
  "agent": "m",
  "message": "Agent 'm' resumed via Hub.",
  "details": {"slug": "m", "phase": "running"}
}
`

// A resume with a task that finds the record running exits 0 (scion
// a13b247a): the hub drops the task and warns, which must fail ResumeTask.
// Only scion's JSON answer on stdout counts: stderr carries warnings lever
// does not write, and in text mode the CLI's own lines are there too.
func TestResumeTaskOnRunningRecordFails(t *testing.T) {
	for name, res := range map[string]proc.Result{
		"flag and warning": {Stdout: `{"status":"success","command":"start","agent":"m","message":"Agent 'm' is already running.",` +
			`"warnings":["agent is already running; task was not applied (use 'scion message' to send a task to a running agent)"],"details":{"alreadyRunning":true}}`},
		"flag only":    {Stdout: `{"status":"success","command":"start","details":{"alreadyRunning":true}}`},
		"warning only": {Stdout: `{"status":"success","command":"start","warnings":["Agent is already running; task was not applied"],"details":{}}`},
	} {
		f := proc.NewFakeRunner()
		f.Script("scion", res)
		err := New(f, Options{}).ResumeTask(context.Background(), "m", "/g/m", "boot")
		if !errors.Is(err, agentrt.ErrTaskNotApplied) {
			t.Errorf("%s: err %v; want ErrTaskNotApplied", name, err)
		}
	}
	for name, res := range map[string]proc.Result{
		"resumed": {Stdout: resumedJSON},
		// stderr text that names the refusal is not scion's answer.
		"stderr spoof": {Stdout: resumedJSON, Stderr: "Warning: settings key \"x\": agent is already running; task was not applied\nAgent 'm' is already running.\n"},
		// A warning that only mentions it, not the hub's whole warning.
		"warning mentions it": {Stdout: `{"status":"success","command":"start","warnings":["label \"task was not applied\" ignored; agent 'm' is already running."],"details":{}}`},
	} {
		f := proc.NewFakeRunner()
		f.Script("scion", res)
		if err := New(f, Options{}).ResumeTask(context.Background(), "m", "/g/m", "boot"); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An answer lever cannot read is neither success nor "not applied".
	for name, res := range map[string]proc.Result{
		"empty":       {},
		"text":        {Stdout: "Agent 'm' resumed via Hub.\n"},
		"not success": {Stdout: `{"status":"error","command":"start"}`},
	} {
		f := proc.NewFakeRunner()
		f.Script("scion", res)
		err := New(f, Options{}).ResumeTask(context.Background(), "m", "/g/m", "boot")
		if err == nil || errors.Is(err, agentrt.ErrTaskNotApplied) || !strings.Contains(err.Error(), "cannot tell whether the task was applied") {
			t.Errorf("%s: err %v; want an unreadable answer", name, err)
		}
	}
}

// A phase refusal is told from scion's error line on stderr alone, the last
// line it writes; a warning before it naming the refusal is not one.
func TestResumeTransitionalFromScionsErrorLine(t *testing.T) {
	const refusal = `failed to start agent via Hub: conflict: agent "m" is currently stopping; wait for it to finish stopping and retry 'scion resume m' (status: 409)`
	for name, tc := range map[string]struct {
		stderr string
		want   bool
	}{
		"error line":                             {"Using hub: http://x\n\nError: " + refusal + "\n\n", true},
		"error line, colored":                    {"\n\x1b[41m\x1b[37m\x1b[1mError: " + refusal + "\x1b[0m\n\n", true},
		"error in force":                         {"\nError: conflict: agent \"m\" is in the error phase and cannot be resumed without --force; inspect its logs (status: 409)\n\n", true},
		"warning spoof":                          {"Warning: " + refusal + "\n\nError: failed to start agent via Hub: internal error (status: 500)\n\n", false},
		"spoofed error line before the real one": {"Warning: x\nError: " + refusal + "\n\nError: container state corrupt\n\n", false},
		"no 409":                                 {"\nError: agent \"m\" is currently stopping; wait for it to finish stopping (status: 500)\n\n", false},
	} {
		for _, verb := range []func(c *Client) error{
			func(c *Client) error { return c.Resume(context.Background(), "m", "/g/m") },
			func(c *Client) error { return c.ResumeForce(context.Background(), "m", "/g/m") },
			func(c *Client) error { return c.ResumeTask(context.Background(), "m", "/g/m", "boot") },
		} {
			f := proc.NewFakeRunner()
			f.Script("scion", proc.Result{Code: 1, Stderr: tc.stderr})
			err := verb(New(&failingRunner{f}, Options{}))
			if err == nil {
				t.Fatalf("%s: no error", name)
			}
			if got := IsResumeTransitional(err); got != tc.want {
				t.Errorf("%s: IsResumeTransitional(%q) = %v, want %v", name, err, got, tc.want)
			}
			if tc.want && !IsRefusedByHub(err) {
				t.Errorf("%s: a phase refusal is a hub refusal", name)
			}
			if tc.want && !strings.Contains(err.Error(), "is ") {
				t.Errorf("%s: the error lost scion's text: %q", name, err)
			}
		}
	}
}

func TestListOversizedIsAgentListTooLarge(t *testing.T) {
	r := &cappedRunner{}
	_, err := New(r, Options{}).List(context.Background(), "proj")
	if !errors.Is(err, agentrt.ErrAgentListTooLarge) || !errors.Is(err, proc.ErrOutputLimit) {
		t.Fatalf("err = %v, want ErrAgentListTooLarge wrapping proc.ErrOutputLimit", err)
	}
	for _, want := range []string{"agent list is too large", "lever up --fresh --keep-conversation", "lever worker purge NAME --force", "troubleshooting quick table"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	// The capped output is agent-written: none of it reaches the error, where
	// IsBrokerUnavailable would match it.
	for _, bad := range []string{"AGENT-WRITTEN", "/api/v1"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error carries %q: %v", bad, err)
		}
	}
	if IsBrokerUnavailable(err) {
		t.Errorf("the capped list reads as broker unavailable: %v", err)
	}
}

func TestListOtherErrorIsNotAgentListTooLarge(t *testing.T) {
	r := &refusingRunner{stderr: "Error: hub is not responding\n"}
	_, err := New(r, Options{}).List(context.Background(), "proj")
	if err == nil || errors.Is(err, agentrt.ErrAgentListTooLarge) || errors.Is(err, proc.ErrOutputLimit) {
		t.Fatalf("err = %v, want a plain list error", err)
	}
}

// The live waits and ObserveAgent poll List; an oversized list ends each at
// the first call instead of after its whole budget.
func TestAgentWaitsFailAtOnceOnOversizedList(t *testing.T) {
	ctx := context.Background()
	calls := 0
	tooLarge := func(context.Context) ([]agentrt.Agent, error) {
		calls++
		return nil, listErr(fmt.Errorf("scion list: %w", proc.ErrOutputLimit))
	}
	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, agentrt.ErrAgentListTooLarge) || calls != 1 {
			t.Errorf("%s: err = %v after %d calls, want ErrAgentListTooLarge after 1", name, err, calls)
		}
		calls = 0
	}
	check("WaitAgentLive", agentrt.WaitAgentLive(ctx, tooLarge, "w", agentrt.LiveBudget{Attempts: 100, Interval: time.Millisecond}))
	_, err := agentrt.ObserveAgent(ctx, tooLarge, "w", 100, time.Millisecond)
	check("ObserveAgent", err)

	live := []agentrt.Agent{{Slug: "w", Phase: "running", ContainerStatus: "Up 1 second"}}
	first := true
	liveThenTooLarge := func(ctx context.Context) ([]agentrt.Agent, error) {
		if first {
			first = false
			return live, nil
		}
		return tooLarge(ctx)
	}
	check("WaitAgentLive settle", agentrt.WaitAgentLive(ctx, liveThenTooLarge, "w", agentrt.LiveBudget{Attempts: 1, Interval: time.Millisecond, Settle: time.Hour}))
}

// A sealed agent carries --message-mode before the -- terminator; a scion
// without the flag refuses the start instead of leaving the agent open.
func TestStartMessageMode(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("scion start --help", proc.Result{Stdout: "Flags:\n      --role string   x\n      --message-mode string   x\n"})
	f.Script("scion -g", proc.Result{})
	c := New(f, Options{})
	if err := c.Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "do x", Project: "/g/a", MessageMode: agentrt.MessageModeOwner}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	args := f.Calls[len(f.Calls)-1].Args
	i, j := indexOf(args, "--message-mode"), indexOf(args, "--")
	if i < 0 || j < i || args[i+1] != agentrt.MessageModeOwner {
		t.Fatalf("argv %q", args)
	}

	old := fakeScion(true)
	err := New(old, Options{}).Start(context.Background(), agentrt.StartOpts{Worker: "a", Task: "do x", Project: "/g/a", MessageMode: agentrt.MessageModeOwner})
	if err == nil || !strings.Contains(err.Error(), "--message-mode") {
		t.Fatalf("want a refusal naming --message-mode, got %v", err)
	}
	for _, call := range old.Calls {
		if indexOf(call.Args, "-g") == 0 {
			t.Fatalf("no start may run: %q", call.Args)
		}
	}
	assertStartArgvLacks(t, "--message-mode", "must not carry --message-mode when none is asked for")
}
