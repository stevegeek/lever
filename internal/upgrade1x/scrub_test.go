package upgrade1x

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// scionHooks is what a 1.x home holds: sciontool hooks on every event, and
// the agent's own hooks beside two of them.
const scionHooks = `{
  "SessionStart": [{"matcher": "*", "hooks": [{"name": "scion-status", "type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "Stop": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}, {"type": "command", "command": "my-own-hook"}]}],
  "PreToolUse": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}, {"matcher": "Bash", "hooks": [{"type": "command", "command": "guard.sh"}]}],
  "Notification": [{"matcher": "permission_prompt", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}]
}`

func TestScrubSettings(t *testing.T) {
	in := []byte(`{"model": "opus", "n": 12345678901234567890, "hooks": ` + scionHooks + `}`)
	out, changed := scrubSettings(in)
	if !changed {
		t.Fatal("nothing removed")
	}
	s := string(out)
	if strings.Contains(s, "sciontool") || strings.Contains(s, "SessionStart") || strings.Contains(s, "Notification") {
		t.Fatalf("a scion hook or an emptied event is left:\n%s", s)
	}
	for _, want := range []string{"my-own-hook", "guard.sh", `"opus"`, "12345678901234567890"} {
		if !strings.Contains(s, want) {
			t.Fatalf("%s was lost:\n%s", want, s)
		}
	}
	// Only scion's hooks: the hooks key goes.
	out, changed = scrubSettings([]byte(`{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "sciontool hook"}]}]}}`))
	if !changed || strings.Contains(string(out), "hooks") {
		t.Fatalf("got %s %v", out, changed)
	}
	// Nothing of scion's, or not an object: left as it is.
	for _, b := range []string{`{"hooks": {"Stop": [{"hooks": [{"command": "mine"}]}]}}`, `[1]`, `not json`, `null`} {
		if out, changed := scrubSettings([]byte(b)); changed || string(out) != b {
			t.Fatalf("%s: got %s %v", b, out, changed)
		}
	}
}

func TestScrubInstructions(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"<!-- BEGIN SCION MANAGED -->\n# Agent Instructions\nrun sciontool\n<!-- END SCION MANAGED -->\n\nmine\n", "mine\n"},
		{"a\n<!-- SCION_MANAGED_BEGIN -->x<!-- SCION_MANAGED_END -->\n", "a\n"},
		{"<!-- BEGIN SCION MANAGED -->only\n<!-- END SCION MANAGED -->", ""},
	} {
		out, changed := scrubInstructions([]byte(c.in))
		if !changed || string(out) != c.want {
			t.Errorf("%q: got %q %v, want %q", c.in, out, changed, c.want)
		}
	}
	// No block, or a begin with no end: kept whole.
	for _, in := range []string{"mine\n", "<!-- BEGIN SCION MANAGED -->\nmine, no end\n"} {
		if out, changed := scrubInstructions([]byte(in)); changed || string(out) != in {
			t.Errorf("%q: got %q %v", in, out, changed)
		}
	}
}

// The import removes scion's hooks, blocks and skills from each moved home,
// and nothing else.
func TestImportScrubsTheHomes(t *testing.T) {
	f := newFixture(t)
	entry := filepath.Join(f.home, ".scion", "project-configs", "lever__c857bb16", ".scion", "agents")
	w1 := filepath.Join(entry, "w1", "home", ".claude")
	write(t, filepath.Join(w1, "settings.json"), `{"hooks": `+scionHooks+`}`)
	write(t, filepath.Join(w1, "CLAUDE.md"), "<!-- BEGIN SCION MANAGED -->\nrun scion\n<!-- END SCION MANAGED -->\nmine\n")
	for _, s := range []string{"scion-messaging", "team-creation", "my-skill"} {
		write(t, filepath.Join(w1, "skills", s, "SKILL.md"), s)
	}
	// The manager's home has a link where .claude/skills was: left alone.
	demo := filepath.Join(entry, "demo", "home", ".claude")
	if err := os.Symlink("/etc", filepath.Join(demo, "skills")); err != nil {
		t.Fatal(err)
	}
	f.export()
	var out bytes.Buffer
	f.env.Out = &out
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	h := filepath.Join(f.runtime().HomeDir("w1"), ".claude")
	b, err := os.ReadFile(filepath.Join(h, "settings.json"))
	if err != nil || strings.Contains(string(b), "sciontool") || !strings.Contains(string(b), "my-own-hook") {
		t.Fatalf("settings.json %s %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(h, "CLAUDE.md")); err != nil || string(b) != "mine\n" {
		t.Fatalf("CLAUDE.md %q %v", b, err)
	}
	for s, want := range map[string]bool{"scion-messaging": false, "team-creation": false, "my-skill": true} {
		if ok, _ := exists(filepath.Join(h, "skills", s)); ok != want {
			t.Errorf("skill %s present %v, want %v", s, ok, want)
		}
	}
	if !strings.Contains(out.String(), "w1: removed scion's state from its home") || !strings.Contains(out.String(), "scion's skills were left there") {
		t.Fatalf("the scrub is not reported:\n%s", out.String())
	}
	if fi, err := os.Lstat(filepath.Join(f.runtime().HomeDir("demo"), ".claude", "skills")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the manager's skills link was touched: %v %v", fi, err)
	}
}
