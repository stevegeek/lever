package guest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/backend/types"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/layout"
	"gopkg.in/yaml.v3"
)

// TestEnsureScionSettingsWritesOnlyOnChange composes the read, the pure
// convergence and the write through the guest transport. The telemetry block
// is left as it is.
func TestEnsureScionSettingsWritesOnlyOnChange(t *testing.T) {
	run := func(t *testing.T, settings string) (string, int) {
		t.Helper()
		f := proc.NewFakeRunner()
		f.Script("orb -m m /bin/bash -c", proc.Result{Stdout: "LEGACY 0\n" + settings})
		f.Script("orb -m m bash -c", proc.Result{})
		g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "m"}, RootPrefix: []string{"orb", "-u", "root", "-m", "m"}}
		if err := g.EnsureScionSettings(context.Background()); err != nil {
			t.Fatalf("EnsureScionSettings: %v", err)
		}
		return writtenSettings(f)
	}

	written, writes := run(t, "version: 1\ntelemetry:\n  enabled: true\n")
	if writes != 1 || !strings.Contains(written, "update_policy: disabled") || !strings.Contains(written, "enabled: true") {
		t.Fatalf("a bare file: writes=%d\n%s", writes, written)
	}
	if _, writes := run(t, written); writes != 0 {
		t.Fatalf("a converged file was rewritten: writes=%d", writes)
	}
}

// An agent could turn on scion's gcloud credential injection through the
// workstation settings route; the apply's settings write removes the key.
func TestEnsureScionSettingsRemovesGcloudADC(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("orb -m m /bin/bash -c", proc.Result{Stdout: "LEGACY 0\nschema_version: \"1\"\nauto_inject_gcloud_adc: true\nserver:\n  maintenance:\n    update_policy: disabled\n"})
	f.Script("orb -m m bash -c", proc.Result{})
	g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "m"}, RootPrefix: []string{"orb", "-u", "root", "-m", "m"}}
	if err := g.EnsureScionSettings(context.Background()); err != nil {
		t.Fatal(err)
	}
	written, writes := writtenSettings(f)
	if writes != 1 || strings.Contains(written, "gcloud") || !strings.Contains(written, "schema_version") {
		t.Fatalf("writes=%d\n%s", writes, written)
	}
}

func TestEnsureScionSettingsFailsWhenItCannotRead(t *testing.T) {
	f := proc.NewFakeRunner()
	f.Script("orb -m m /bin/bash -c", proc.Result{Stdout: "not the LEGACY header\n"})
	g := Guest{Host: f, UserPrefix: []string{"orb", "-m", "m"}}
	if err := g.EnsureScionSettings(context.Background()); err == nil {
		t.Fatal("an unreadable settings file was treated as empty")
	}
}

// A settings parse error quotes guest-written text (an alias names its
// anchor); what reaches the operator is bounded.
func TestJailSettingsParseErrorIsBounded(t *testing.T) {
	long := []byte("a: *" + strings.Repeat("x", 100000) + "\n")
	if _, raw := layout.ParseSettings(long); raw == nil || len(raw.Error()) < 100000 {
		t.Fatalf("the YAML error no longer quotes the anchor, so this test proves nothing: %.200q", fmt.Sprint(raw))
	}
	_, _, err := withUpdatesDisabled(long, false)
	if err == nil || utf8.RuneCountInString(err.Error()) > settingsErrMax+100 {
		t.Fatalf("long: %d runes: %.200q", utf8.RuneCountInString(fmt.Sprint(err)), fmt.Sprint(err))
	}
	if _, _, _, err := hubAuthSettingsConverged(long, types.HubAuth{}, false); err == nil || utf8.RuneCountInString(err.Error()) > settingsErrMax+100 {
		t.Fatalf("hub auth: %.200q", fmt.Sprint(err))
	}
}

func TestWithUpdatesDisabled(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		changed  bool
	}{
		{"empty file", "", true},
		{"other keys kept", "telemetry:\n  enabled: false\nserver:\n  hub:\n    port: 9810\n", true},
		{"notify becomes disabled", "server:\n  maintenance:\n    update_policy: notify\n    github_repo: x/y\n", true},
		{"already disabled", "server:\n  maintenance:\n    update_policy: disabled\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, changed, err := withUpdatesDisabled([]byte(tc.in), false)
			if err != nil || changed != tc.changed {
				t.Fatalf("changed=%v err=%v", changed, err)
			}
			var doc struct {
				Telemetry map[string]any `yaml:"telemetry"`
				Server    struct {
					Hub         map[string]any    `yaml:"hub"`
					Maintenance map[string]string `yaml:"maintenance"`
				} `yaml:"server"`
			}
			if err := yaml.Unmarshal(out, &doc); err != nil {
				t.Fatalf("%q: %v", out, err)
			}
			if doc.Server.Maintenance["update_policy"] != "disabled" {
				t.Fatalf("update_policy not disabled: %q", out)
			}
			if strings.Contains(tc.in, "port: 9810") && doc.Server.Hub["port"] != 9810 {
				t.Fatalf("server.hub lost: %q", out)
			}
			if strings.Contains(tc.in, "github_repo") && doc.Server.Maintenance["github_repo"] != "x/y" {
				t.Fatalf("other maintenance keys lost: %q", out)
			}
		})
	}
	if _, _, err := withUpdatesDisabled([]byte("server: 3\n"), false); err == nil {
		t.Fatal("a non-mapping server key must be an error")
	}
}

// With a legacy server.yaml and no server: key, adding one would make scion
// stop reading server.yaml, so the pin changes nothing.
func TestWithUpdatesDisabledLeavesLegacyServerYAML(t *testing.T) {
	for _, in := range []string{"", "telemetry:\n  enabled: false\n"} {
		out, changed, err := withUpdatesDisabled([]byte(in), true)
		if err != nil || changed || string(out) != in {
			t.Fatalf("%q: changed=%v err=%v out=%q", in, changed, err, out)
		}
	}
	out, changed, err := withUpdatesDisabled([]byte("server:\n  hub:\n    port: 1\n"), true)
	if err != nil || !changed || !strings.Contains(string(out), "update_policy: disabled") {
		t.Fatalf("an existing server key: changed=%v err=%v out=%q", changed, err, out)
	}
}
