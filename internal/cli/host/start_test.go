package host

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// TestFirstLine: a CLI error can carry its usage dump after the first line,
// which must never reach the terminal.
func TestFirstLine(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			"multi-line input keeps only the first line",
			"Error: Hub at http://127.0.0.1:8080 is not responding: dial tcp: connect: connection refused\n\nUsage:\n  tool list [flags]\n\nFlags:\n  -h, --help   help for list\n",
			"Error: Hub at http://127.0.0.1:8080 is not responding: dial tcp: connect: connection refused",
		},
		{"single line input is unchanged", "no git origin remote found for this project.", "no git origin remote found for this project."},
		{"empty input stays empty", "", ""},
		{"leading/trailing whitespace on the first line is trimmed", "  Error: project not found (status: 404)  \nUsage:\n  tool list\n", "Error: project not found (status: 404)"},
		// a jail error can be coloured; a compromised jail can emit anything.
		{"ANSI colour on the first line is stripped", "\x1b[1;31mError:\x1b[0m hub down\nUsage:\n", "Error: hub down"},
		{"OSC title and CR on the first line are neutralised", "ok\x1b]0;pwned\x07\rrow\nrest", "ok\ufffdrow"},
	}
	for _, c := range cases {
		if got := firstLine(c.input); got != c.want {
			t.Errorf("%s: firstLine(%q)=%q want %q", c.name, c.input, got, c.want)
		}
	}
}

// brokerReusable: only a broker whose /epoch identity matches this binary and
// broker config is kept; empty fields always mismatch.
func TestBrokerReusable(t *testing.T) {
	got := wire.EpochResponse{Version: "v", ConfigHash: "h"}
	if !brokerReusable(got, "v", "h") {
		t.Fatal("matching identity must be reusable")
	}
	if brokerReusable(got, "v2", "h") {
		t.Fatal("binary version drift must force a restart")
	}
	if brokerReusable(got, "v", "h2") {
		t.Fatal("config drift must force a restart")
	}
	if brokerReusable(wire.EpochResponse{}, "v", "h") {
		t.Fatal("an old broker (no identity fields) must force a restart")
	}
}

// TestUpIsDeprecatedStart: up runs start with every one of its flags, prints a
// warning first, and is not in the help.
func TestUpIsDeprecatedStart(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.yaml")
	run := func(name string) (string, error) {
		root := NewRoot()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{name, missing})
		err := root.Execute()
		return out.String(), err
	}
	upOut, err := run("up")
	startOut, serr := run("start")
	if err == nil || serr == nil || err.Error() != serr.Error() {
		t.Fatalf("up failed with %v, start with %v", err, serr)
	}
	warning, rest, _ := strings.Cut(upOut, "\n")
	if !strings.Contains(warning, "deprecated") || !strings.Contains(warning, "`lever start`") {
		t.Errorf("up's first line is not the warning: %q", upOut)
	}
	if rest != startOut {
		t.Errorf("after the warning up printed %q, start %q", rest, startOut)
	}
	root := NewRoot()
	up, _, _ := root.Find([]string{"up"})
	start, _, _ := root.Find([]string{"start"})
	if up.Name() != "up" || start.Name() != "start" || up.Flags().FlagUsages() != start.Flags().FlagUsages() {
		t.Errorf("the flags of %q and %q differ", up.Name(), start.Name())
	}
	if up.IsAvailableCommand() {
		t.Error("the help lists up")
	}
}
