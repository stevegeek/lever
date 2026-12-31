package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
)

// writeNoJailHub writes a hub config (hub: {}) in a fresh directory, with
// a pinned server card, and returns the directory. extra is added to the
// remote block.
func writeNoJailHub(t *testing.T, extra string) string {
	t.Helper()
	server := newTestIdentity(t)
	card := server.Card(identity.KindServer, "relay", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "relay.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: hub\nhub: {}\nchat:\n  server:\n    url: https://127.0.0.1:1\n    card: relay.card.json\n    fingerprint: \"" +
		card.Fingerprint() + "\"\nremote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@example.com]\n" + extra
	if err := os.WriteFile(filepath.Join(dir, config.CanonicalName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// hubAwareCommands are the commands that serve or read a hub, or never
// read lever.yaml. Every other command refuses a hub's directory; one
// added later is covered by default.
var hubAwareCommands = []string{
	"help", "completion", "version", "backends", "chat",
	"hub serve", "doctor", "identity", "remote status",
	// A service host's own config, not lever.yaml.
	"service-host init", "service-host serve",
	// The chat server child: it reads no config, only its descriptors.
	"broker chat",
}

// hubWalkArgs get a command past its own argument and flag checks, so that
// it reaches its config.
var hubWalkArgs = map[string][]string{
	"agent archive-delete": {"x", "--force"},
	"agent destroy":        {"x", "--force"},
	"agent gc":             {"--force"},
	"agent rebind":         {"x", "--force"},
	"agent remote-verb":    {"--as", "x", "--templates", "x"},
	"directive send":       {"x", "--instruction", "x"},
	"manager restart":      {"--by", "chat"},
	"manager start":        {"--by", "chat"},
	"manager suspend":      {"--by", "chat"},
	"msg send":             {"--to", "x", "x"},
	"provision":            {"--tree", "x"},
	"tree diff":            {"latest"},
	"tree lock":            {"--", "true"},
	"tree restore":         {"latest", "--to", "restored"},
	"worker purge":         {"x", "--force"},
}

// hubWalkRefusal is a refusal that names no host path, in place of
// ErrHubConfig (an ssh forced command's).
var hubWalkRefusal = map[string]string{
	"agent remote-verb": "its config does not load",
}

func hubAware(path string) bool {
	return slices.ContainsFunc(hubAwareCommands, func(e string) bool { return path == e || strings.HasPrefix(path, e+" ") })
}

// leafCommands is every runnable command under c, by its path below the
// root.
func leafCommands(c *cobra.Command, path []string, out map[string]*cobra.Command) {
	for _, sub := range c.Commands() {
		p := append(slices.Clone(path), sub.Name())
		if sub.Runnable() {
			out[strings.Join(p, " ")] = sub
		}
		leafCommands(sub, p, out)
	}
}

// fewestArgs is the smallest list of placeholder arguments c accepts.
func fewestArgs(c *cobra.Command) []string {
	for n := range 4 {
		args := slices.Repeat([]string{"x"}, n)
		if c.ValidateArgs(args) == nil {
			return args
		}
	}
	return nil
}

// TestEveryCommandRefusesAHub: in a hub's directory every command but the
// hub-aware ones fails with config.ErrHubConfig, and none builds a backend
// (provision, for one, would start a machine).
func TestEveryCommandRefusesAHub(t *testing.T) {
	t.Chdir(writeNoJailHub(t, ""))
	t.Setenv(remoteCommandEnv, "list")
	trap := func(name, machine string) (backend.Backend, error) {
		t.Errorf("a backend (%q, %q) was built in a hub's directory", name, machine)
		return nil, errors.New("no backend on a hub")
	}
	leaves := map[string]*cobra.Command{}
	leafCommands(newRootWith(trap), nil, leaves)
	n := 0
	for _, path := range slices.Sorted(func(yield func(string) bool) {
		for k := range leaves {
			if !yield(k) {
				return
			}
		}
	}) {
		if hubAware(path) || leaves[path].HasSubCommands() {
			continue
		}
		n++
		args, ok := hubWalkArgs[path]
		if !ok {
			args = fewestArgs(leaves[path])
		}
		root := newRootWith(trap)
		root.SetArgs(append(strings.Fields(path), args...))
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetIn(strings.NewReader(""))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := root.ExecuteContext(ctx)
		cancel()
		if alt := hubWalkRefusal[path]; alt != "" && err != nil && strings.Contains(err.Error(), alt) {
			continue
		}
		if !errors.Is(err, config.ErrHubConfig) {
			t.Errorf("lever %s in a hub's directory: %v, want a hub refusal", path, err)
		}
	}
	if n < 40 {
		t.Fatalf("only %d commands walked", n)
	}
}

// up, apply, reload, stop and destroy refuse a hub in one line, and stop
// and destroy say how a hub stops; with a malformed hub: too, which is a
// hub by its operator's intent.
func TestLifecycleCommandsRefuseAHub(t *testing.T) {
	for _, form := range []string{"hub: {}\n", "hub:\n", "hub: true\n", "hub: {x: 1}\n"} {
		t.Run(form, func(t *testing.T) { lifecycleRefusesAHub(t, form) })
	}
}

func lifecycleRefusesAHub(t *testing.T, form string) {
	dir := writeNoJailHub(t, "")
	p := filepath.Join(dir, config.CanonicalName)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(string(b), "hub: {}\n", form, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, args := range [][]string{{"up"}, {"apply"}, {"reload"}, {"stop"}, {"destroy"}, {"down"}, {"stop", "--machine", "lever-x"},
		{"destroy", "--machine", "lever-x", "--force"}, {"health"}, {"provision", "--tree", "x"}} {
		root := newRootWith(func(string, string) (backend.Backend, error) {
			t.Errorf("lever %v built a backend", args)
			return nil, errors.New("no")
		})
		root.SetArgs(args)
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		err := root.Execute()
		if !errors.Is(err, config.ErrHubConfig) || strings.Contains(err.Error(), "\n") {
			t.Errorf("lever %v: %v", args, err)
			continue
		}
		if args[0] == "stop" || args[0] == "destroy" || args[0] == "down" {
			if !strings.Contains(err.Error(), "lever hub serve") || !strings.Contains(err.Error(), "systemctl stop") {
				t.Errorf("lever %v: %v", args, err)
			}
		}
	}
}
