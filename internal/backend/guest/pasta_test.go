package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

// runPastaScript runs pastaDropInScript under bash with HOME in a temp dir
// and, when help is non-nil, a fake pasta on PATH that prints it. extra adds
// fake tools (name to the text they print).
func runPastaScript(t *testing.T, help *string, extra ...map[string]string) (dropIn string, out string, err error) {
	t.Helper()
	return runPastaScriptOver(t, nil, help, extra...)
}

// runPastaScriptOver is runPastaScript with a drop-in already in place when
// prior is non-nil. A fake whose text starts with "#!" is written as is.
func runPastaScriptOver(t *testing.T, prior *string, help *string, extra ...map[string]string) (dropIn string, out string, err error) {
	t.Helper()
	home := t.TempDir()
	bin := t.TempDir()
	if prior != nil {
		dir := filepath.Join(home, ".config/containers/containers.conf.d")
		if merr := os.MkdirAll(dir, 0o755); merr != nil {
			t.Fatal(merr)
		}
		if werr := os.WriteFile(filepath.Join(dir, "10-lever-pasta.conf"), []byte(*prior), 0o644); werr != nil {
			t.Fatal(werr)
		}
	}
	fakes := map[string]string{}
	if help != nil {
		fakes["pasta"] = *help
	}
	for _, m := range extra {
		for k, v := range m {
			fakes[k] = v
		}
	}
	for name, text := range fakes {
		fake := "#!/bin/sh\ncat <<'EOF'\n" + text + "\nEOF\n"
		if strings.HasPrefix(text, "#!") {
			fake = text
		}
		if werr := os.WriteFile(filepath.Join(bin, name), []byte(fake), 0o755); werr != nil {
			t.Fatal(werr)
		}
	}
	for _, tool := range []string{"sh", "cat", "mkdir", "cmp", "mv", "rm", "timeout"} {
		p, lerr := exec.LookPath(tool)
		if lerr != nil {
			t.Fatalf("look up %s: %v", tool, lerr)
		}
		if serr := os.Symlink(p, filepath.Join(bin, tool)); serr != nil {
			t.Fatal(serr)
		}
	}
	bash, lerr := exec.LookPath("bash")
	if lerr != nil {
		t.Skip("bash not available")
	}
	// set -e is part of the contract: a failed mkdir or write must fail the
	// apply, not leave agents on the old drop-in.
	if !strings.HasPrefix(pastaDropInScript(), "set -e\n") {
		t.Fatal("the drop-in script must start with set -e")
	}
	cmd := exec.Command(bash, "-c", pastaDropInScript())
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin}
	b, err := cmd.CombinedOutput()
	got, _ := os.ReadFile(filepath.Join(home, ".config/containers/containers.conf.d/10-lever-pasta.conf"))
	return string(got), string(b), err
}

// Help text excerpts from the two passt versions lever meets: the OrbStack
// guest's passt 2026-01-20 and Ubuntu 24.04's passt 2024-02-20.
const (
	modernPastaHelp = "  --map-host-loopback ADDR\tTranslate ADDR to refer to host\n  --map-guest-addr ADDR\tTranslate ADDR to guest's address\n  --no-map-gw\t\tDon't map gateway address to host"
	oldPastaHelp    = "  -g, --gateway ADDR\tPass IPv4 or IPv6 address as gateway\n  --no-map-gw\t\tDon't map gateway address to host"
)

func TestPastaDropInModernPasta(t *testing.T) {
	h := modernPastaHelp
	got, out, err := runPastaScript(t, &h)
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if got != pastaDropInModern {
		t.Fatalf("drop-in:\n%s\nwant:\n%s", got, pastaDropInModern)
	}
}

func TestPastaDropInOldPasta(t *testing.T) {
	h := oldPastaHelp
	got, out, err := runPastaScript(t, &h)
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if got != pastaDropInGateway {
		t.Fatalf("drop-in:\n%s\nwant:\n%s", got, pastaDropInGateway)
	}
}

// Both drop-ins must switch podman 4.9 off its slirp4netns default, and
// neither may map any address to the guest's loopback (the hub): no
// --map-host-loopback, no --map-gw, no gateway or address of lever's, and no
// host.containers.internal pin.
func TestPastaDropInsMapNoLoopback(t *testing.T) {
	for name, d := range map[string]string{"modern": pastaDropInModern, "gateway": pastaDropInGateway} {
		if !strings.Contains(d, `default_rootless_network_cmd = "pasta"`) {
			t.Errorf("%s drop-in does not select pasta", name)
		}
		for _, bad := range []string{"--map-host-loopback", "--map-gw", "--gateway", "--address", "169.254.1.2", "host_containers_internal_ip", "[containers]"} {
			if strings.Contains(d, bad) {
				t.Errorf("%s drop-in holds %s", name, bad)
			}
		}
	}
	if pastaDropInModern != "[network]\ndefault_rootless_network_cmd = \"pasta\"\npasta_options = []\n" {
		t.Errorf("modern drop-in:\n%s", pastaDropInModern)
	}
	if pastaDropInGateway != "[network]\ndefault_rootless_network_cmd = \"pasta\"\npasta_options = [\"-4\", \"--no-map-gw\"]\n" {
		t.Errorf("gateway drop-in:\n%s", pastaDropInGateway)
	}
}

func TestPastaDropInFailsWithoutPasta(t *testing.T) {
	got, out, err := runPastaScript(t, nil)
	if err == nil {
		t.Fatalf("want a failure with no pasta installed; output %q", out)
	}
	if got != "" || !strings.Contains(out, "no pasta") {
		t.Fatalf("drop-in %q, output %q; want no drop-in and a no-pasta message", got, out)
	}
}

func TestPastaDropInFailsOnUnknownPasta(t *testing.T) {
	h := "  -a, --address ADDR\tAssign IPv4 or IPv6 address ADDR"
	got, out, err := runPastaScript(t, &h)
	if err == nil || got != "" || !strings.Contains(out, "does not know") {
		t.Fatalf("err %v, drop-in %q, output %q; want a refusal and no drop-in", err, got, out)
	}
}

// slirp4netns installed no longer matters: no scion picks an agent's
// network, so the drop-in decides it on every podman.
func TestPastaDropInIgnoresSlirp(t *testing.T) {
	h := modernPastaHelp
	got, out, err := runPastaScript(t, &h, map[string]string{"slirp4netns": "slirp4netns version 1.2.1", "podman": "podman version 4.9.3"})
	if err != nil || got != pastaDropInModern {
		t.Fatalf("err %v, output %q; want the modern drop-in", err, out)
	}
}

// The old drop-in (before 2.0) mapped 169.254.1.2 to the guest's loopback.
const oldLoopbackDropIn = "[network]\ndefault_rootless_network_cmd = \"pasta\"\npasta_options = [\"--map-host-loopback\", \"169.254.1.2\"]\n"

// A changed drop-in while containers run would leave them on the old
// mapping: the script refuses, keeps the old file, and leaves no temp file.
func TestPastaDropInRefusesChangeWhileContainersRun(t *testing.T) {
	h, prior := modernPastaHelp, oldLoopbackDropIn
	for name, podman := range map[string]string{
		"running":    "0123456789ab",
		"ps fails":   "#!/bin/sh\necho 'cannot connect' >&2\nexit 125\n",
		"ps two ids": "0123456789ab\nba9876543210",
	} {
		t.Run(name, func(t *testing.T) {
			got, out, err := runPastaScriptOver(t, &prior, &h, map[string]string{"podman": podman})
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != pastaExitLive {
				t.Fatalf("err %v, output %q; want exit %d", err, out, pastaExitLive)
			}
			if got != prior {
				t.Fatalf("drop-in rewritten to %q; want the old one kept", got)
			}
			if !strings.Contains(out, "lever stop") {
				t.Fatalf("output %q does not say what to do", out)
			}
		})
	}
}

// A changed drop-in with no container running is written; an unchanged one
// never asks podman (a fake podman that fails proves it).
func TestPastaDropInChangesWhenNothingRuns(t *testing.T) {
	h, prior := modernPastaHelp, oldLoopbackDropIn
	got, out, err := runPastaScriptOver(t, &prior, &h, map[string]string{"podman": ""})
	if err != nil || got != pastaDropInModern {
		t.Fatalf("err %v, output %q, drop-in %q; want the modern drop-in", err, out, got)
	}
	same := pastaDropInModern
	failing := "#!/bin/sh\nexit 125\n"
	got, out, err = runPastaScriptOver(t, &same, &h, map[string]string{"podman": failing})
	if err != nil || got != pastaDropInModern {
		t.Fatalf("unchanged: err %v, output %q, drop-in %q", err, out, got)
	}
}

// pastaLiveRunner answers the pasta drop-in script with its refusal (exit
// code, with stderr) and every other command with success.
type pastaLiveRunner struct {
	proc.FakeRunner
	code   int
	stderr string
}

func (r *pastaLiveRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	if len(args) > 0 && strings.Contains(args[len(args)-1], ".lever-new") {
		return proc.Result{Code: r.code, Stderr: r.stderr}, fmt.Errorf("exit status %d", r.code)
	}
	return proc.Result{}, nil
}

// The refusal reaches the operator with the commands that clear it, not as
// a bare exit status: by its exit status, or by its stderr when the
// transport loses the status (Lima's shell answered 1 in a live run).
func TestEnsureRuntimesNamesTheFixForALiveDropInChange(t *testing.T) {
	for _, r := range []*pastaLiveRunner{
		{code: pastaExitLive, stderr: "lever: the pasta drop-in changes"},
		{code: 1, stderr: "lever: the pasta drop-in changes, but containers are running with the old one; " + pastaLiveFix},
	} {
		g := Guest{Host: r, UserPrefix: []string{"orb", "-m", "m"}, RootPrefix: []string{"orb", "-u", "root", "-m", "m"}}
		err := g.EnsureRuntimes(context.Background(), "devuser")
		if err == nil || !strings.Contains(err.Error(), "`lever stop`, then `lever up`") {
			t.Fatalf("code %d: err = %v; want the refusal naming lever stop and lever up", r.code, err)
		}
	}
	// Any other failure keeps its own error.
	g := Guest{Host: &pastaLiveRunner{code: 1, stderr: "something else"}, UserPrefix: []string{"orb", "-m", "m"}, RootPrefix: []string{"orb", "-u", "root", "-m", "m"}}
	if err := g.EnsureRuntimes(context.Background(), "devuser"); err == nil || strings.Contains(err.Error(), "`lever stop`") {
		t.Fatalf("err = %v; want the plain failure", err)
	}
}
