package jail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

// StageHubToken writes the PAT to a 0600 file in the run user's runtime
// directory (0700 tmpfs, gone on reboot), through the jail runner: the token
// travels on stdin, never on the host argv.
func TestStageHubTokenWritesThroughStdin(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	if err := StageHubToken(context.Background(), jr, "pat-secret-value"); err != nil {
		t.Fatalf("StageHubToken: %v", err)
	}
	if len(host.Calls) != 1 {
		t.Fatalf("want exactly one guest call, got %d", len(host.Calls))
	}
	call := host.Calls[0]
	joined := strings.Join(append([]string{call.Name}, call.Args...), " ")
	if strings.Contains(joined, "pat-secret-value") {
		t.Fatalf("token on the host argv: %q", joined)
	}
	if call.Stdin != "pat-secret-value" {
		t.Fatalf("stdin = %q, want the token", call.Stdin)
	}
	if !strings.Contains(joined, "sh -c "+stageHubTokenScript) || !strings.Contains(joined, "umask 077") {
		t.Fatalf("argv %q must run the staging script under umask 077", joined)
	}
	if !strings.Contains(stageHubTokenScript, hubTokenFile) || !strings.Contains(hubTokenReadScript, hubTokenFile) {
		t.Fatal("writer and reader must name the same guest path")
	}
}

func TestStageHubTokenRefusesEmptyOrMultilineToken(t *testing.T) {
	host := proc.NewFakeRunner()
	host.Script("orb", proc.Result{})
	jr := New(Config{Host: host, Prefix: orbPrefix("lever-x", "u"), UID: "501"})
	for _, tok := range []string{"", "a\nb"} {
		if err := StageHubToken(context.Background(), jr, tok); err == nil {
			t.Fatalf("token %q: want an error", tok)
		}
	}
	if len(host.Calls) != 0 {
		t.Fatalf("nothing may run; got %d call(s)", len(host.Calls))
	}
}

// WithHubTokenFromFile wraps an interactive inner command so the guest shell
// reads the staged file into SCION_HUB_TOKEN before exec — the attach path
// cannot use stdin (that is the user's terminal), and the host argv then
// carries only a fixed script, no secret.
func TestWithHubTokenFromFileWrapsInner(t *testing.T) {
	inner := []string{"env", "SCION_HUB_ENDPOINT=http://127.0.0.1:8080", "scion", "attach", "a", "-g", "/lever"}
	got := WithHubTokenFromFile(inner)
	want := append([]string{"sh", "-c", hubTokenReadScript, "_"}, inner...)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv =\n %q\nwant\n %q", got, want)
	}
	if strings.Contains(hubTokenReadScript, "$1") {
		t.Fatal("the read script must not consume a positional: every positional is the inner command")
	}
}

// The read script exports the token, execs the inner command with every
// positional intact, and removes the staged file before the exec so the PAT
// does not stay at rest in the guest: the attach is a syscall.Exec on the
// host, so nothing host-side can clean up afterwards.
func TestHubTokenReadScriptWithRealShell(t *testing.T) {
	dir := t.TempDir()
	staged := dir + "/lever-hub.pat"
	r := proc.RealRunner{}
	// Stage through the same script the runner uses, with XDG_RUNTIME_DIR
	// pointed at a temp dir instead of the guest's /run/user/<uid>.
	res, err := r.RunStdin(context.Background(), strings.NewReader("pat-secret-value"),
		map[string]string{"XDG_RUNTIME_DIR": dir}, "sh", "-c", stageHubTokenScript)
	if err != nil {
		t.Fatalf("stage: %v (stderr %q)", err, res.Stderr)
	}
	res, err = r.Run(context.Background(), nil, "sh", "-c", `stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"`, "_", staged)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := strings.TrimSpace(res.Stdout); got != "600" {
		t.Fatalf("staged file mode = %q, want 600", got)
	}
	argv := WithHubTokenFromFile([]string{"sh", "-c",
		`printf '%s|%s|%s|' "$SCION_HUB_TOKEN" "$1" "$2"; [ -e "$XDG_RUNTIME_DIR/lever-hub.pat" ] && printf present || printf gone`,
		"_", "a b", "-g"})
	res, err = r.Run(context.Background(), map[string]string{"XDG_RUNTIME_DIR": dir}, argv[0], argv[1:]...)
	if err != nil {
		t.Fatalf("read: %v (stderr %q)", err, res.Stderr)
	}
	if res.Stdout != "pat-secret-value|a b|-g|gone" {
		t.Fatalf("stdout = %q, want the token and positionals, with the staged file gone by exec time", res.Stdout)
	}
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged file must be removed after the read script ran; stat err = %v", err)
	}
}

// A second attach without a fresh stage must fail loudly, not run with an
// empty token: the read script removes the file, so the next session needs
// StageHubToken again (attachArgv always stages right before the exec).
func TestHubTokenReadScriptFailsWhenFileAlreadyConsumed(t *testing.T) {
	dir := t.TempDir()
	r := proc.RealRunner{}
	argv := WithHubTokenFromFile([]string{"true"})
	if _, err := r.Run(context.Background(), map[string]string{"XDG_RUNTIME_DIR": dir}, argv[0], argv[1:]...); err == nil {
		t.Fatal("read script must fail when no token is staged")
	}
}

// No runtime dir means no place to stage: the read script and the stage
// script both refuse rather than fall back to a world-readable path.
func TestHubTokenScriptsRefuseWithoutRuntimeDir(t *testing.T) {
	r := proc.RealRunner{}
	if _, err := r.RunStdin(context.Background(), strings.NewReader("tok"),
		map[string]string{"XDG_RUNTIME_DIR": ""}, "sh", "-c", stageHubTokenScript); err == nil {
		t.Fatal("stage script must fail without XDG_RUNTIME_DIR")
	}
	argv := WithHubTokenFromFile([]string{"true"})
	if _, err := r.Run(context.Background(), map[string]string{"XDG_RUNTIME_DIR": ""}, argv[0], argv[1:]...); err == nil {
		t.Fatal("read script must fail without XDG_RUNTIME_DIR")
	}
}

// No hub token is staged in the guest from stage 3. Until package 4's merge
// rewrites attach, attach.go is the one caller left; then this test goes
// with the seam.
func TestOnlyAttachStagesAHubToken(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := map[string]bool{
		filepath.Join("internal", "jail", "stage3seams.go"):   true,
		filepath.Join("internal", "cli", "host", "attach.go"): true,
	}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".claude" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if l := strings.TrimSpace(line); !strings.HasPrefix(l, "//") && strings.Contains(l, "StageHubToken(") && !allowed[rel] {
				t.Errorf("%s calls StageHubToken", rel)
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
