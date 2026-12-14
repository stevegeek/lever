package upgrade1x

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/proc"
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

func TestRewriteHomePaths(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`{"a": "/home/scion/.local/bin/x", "b": "/home/scion"}`, `{"a": "/home/lever/.local/bin/x", "b": "/home/lever"}`},
		{"PATH=/home/scion/go/bin:/home/scion/bin\n", "PATH=/home/lever/go/bin:/home/lever/bin\n"},
		{`{"/home/scion": {"x": 1}}`, `{"/home/lever": {"x": 1}}`},
		{"/home/scion", "/home/lever"},
	} {
		out, changed := rewriteHomePaths([]byte(c.in))
		if !changed || string(out) != c.want {
			t.Errorf("%q: got %q %v, want %q", c.in, out, changed, c.want)
		}
	}
	// Another user's home, or none: left as it is.
	for _, in := range []string{`{"a": "/home/scionist/x"}`, `{"a": "/home/scion2"}`, `{"a": "/workspace"}`, `/home/scion.old`} {
		if out, changed := rewriteHomePaths([]byte(in)); changed || string(out) != in {
			t.Errorf("%q: got %q %v", in, out, changed)
		}
	}
}

// The import rewrites the home's /home/scion paths in the files Claude and
// lever read, and leaves the transcripts as they are.
func TestImportRewritesTheHomePaths(t *testing.T) {
	f := newFixture(t)
	entry := filepath.Join(f.home, ".scion", "project-configs", "lever__c857bb16", ".scion", "agents")
	w1 := filepath.Join(entry, "w1", "home")
	files := map[string]string{
		".claude.json":                           `{"projects": {"/workspace": {}, "/home/scion": {"allowedTools": []}}, "mcpServers": {"x": {"command": "/home/scion/bin/x"}}}`,
		".claude/settings.json":                  `{"env": {"PATH": "/home/scion/go/bin:/usr/bin"}, "hooks": ` + scionHooks + `}`,
		".claude/settings.local.json":            `{"statusLine": {"command": "/home/scion/.claude/status.sh"}}`,
		".claude/plugins/installed_plugins.json": `{"p": {"installPath": "/home/scion/.claude/plugins/cache/p"}}`,
		".claude/sessions/1234.json":             `{"pid": 1234, "cwd": "/home/scion"}`,
		".claude/CLAUDE.md":                      "notes in /home/scion/notes.md\n",
	}
	for rel, body := range files {
		write(t, filepath.Join(w1, rel), body)
	}
	transcript := `{"cwd": "/home/scion/x"}` + "\n"
	write(t, filepath.Join(w1, ".claude", "projects", "-workspace", "old.jsonl"), transcript)
	// A link in the sessions directory's place is not followed.
	demo := filepath.Join(entry, "demo", "home", ".claude")
	outside := filepath.Join(t.TempDir(), "sessions")
	write(t, filepath.Join(outside, "9.json"), `{"cwd": "/home/scion"}`)
	if err := os.Symlink(outside, filepath.Join(demo, "sessions")); err != nil {
		t.Fatal(err)
	}
	f.export()
	var out bytes.Buffer
	f.env.Out = &out
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	h := f.runtime().HomeDir("w1")
	for rel := range files {
		b, err := os.ReadFile(filepath.Join(h, rel))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "/home/scion") || !strings.Contains(string(b), "/home/lever") {
			t.Errorf("~/%s is not rewritten: %s", rel, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(h, ".claude", "settings.json")); strings.Contains(string(b), "sciontool") {
		t.Errorf("settings.json keeps a scion hook: %s", b)
	}
	if b, err := os.ReadFile(filepath.Join(h, ".claude", "projects", "-workspace", "old.jsonl")); err != nil || string(b) != transcript {
		t.Errorf("the transcript changed: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "9.json")); err != nil || !strings.Contains(string(b), "/home/scion") {
		t.Errorf("a file through the sessions link was rewritten: %q %v", b, err)
	}
	if !strings.Contains(out.String(), "w1: removed scion's state from its home and rewrote its /home/scion paths to /home/lever") ||
		!strings.Contains(out.String(), "its records were left as they are") {
		t.Fatalf("the rewrite is not reported:\n%s", out.String())
	}
}

// runWriteHomeFile runs writeHomeFileScript on home and rel with body on
// stdin, bounded in time so a script that blocks fails the test.
func runWriteHomeFile(t *testing.T, home, rel, body string) proc.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := proc.RealRunner{}.RunStdin(ctx, strings.NewReader(body), nil, "sh", "-c", writeHomeFileScript, opWriteHomeFile, home, rel)
	if ctx.Err() != nil {
		t.Fatalf("the write did not finish: %v", ctx.Err())
	}
	if err != nil && res.Code == 0 {
		t.Fatalf("running the write: %v", err)
	}
	return res
}

// The write never opens a name the agent could have planted: a link or a
// FIFO at the old fixed temp name is left as it is, and a directory or a
// link at the file itself is refused.
func TestWriteHomeFileRefusesPlantedNames(t *testing.T) {
	home := realDir(t)
	dir := filepath.Join(home, ".claude")
	f := filepath.Join(dir, "settings.json")
	write(t, f, "old")
	target := filepath.Join(t.TempDir(), "victim")
	write(t, target, "untouched")
	if err := os.Symlink(target, f+".lever-1x"); err != nil {
		t.Fatal(err)
	}
	if res := runWriteHomeFile(t, home, ".claude/settings.json", "new"); res.Code != 0 {
		t.Fatalf("write with a planted link: %+v", res)
	}
	if b, _ := os.ReadFile(f); string(b) != "new" {
		t.Fatalf("settings.json = %q", b)
	}
	if b, _ := os.ReadFile(target); string(b) != "untouched" {
		t.Fatalf("the link's target was written: %q", b)
	}
	if fi, err := os.Lstat(f + ".lever-1x"); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the planted link was touched: %v", err)
	}

	md := filepath.Join(dir, "CLAUDE.md")
	write(t, md, "old")
	if err := syscall.Mkfifo(md+".lever-1x", 0o600); err != nil {
		t.Fatal(err)
	}
	if res := runWriteHomeFile(t, home, ".claude/CLAUDE.md", "new"); res.Code != 0 {
		t.Fatalf("write with a planted FIFO: %+v", res)
	}
	if b, _ := os.ReadFile(md); string(b) != "new" {
		t.Fatalf("CLAUDE.md = %q", b)
	}

	sub := filepath.Join(dir, "plugins")
	write(t, filepath.Join(sub, "keep"), "x")
	if res := runWriteHomeFile(t, home, ".claude/plugins", "new"); res.Code != exitNotPlainDir {
		t.Fatalf("write onto a directory: %+v", res)
	}
	if b, err := os.ReadFile(filepath.Join(sub, "keep")); err != nil || string(b) != "x" {
		t.Fatalf("the directory changed: %q %v", b, err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "settings.local.json")); err != nil {
		t.Fatal(err)
	}
	if res := runWriteHomeFile(t, home, ".claude/settings.local.json", "new"); res.Code != exitNotPlainDir {
		t.Fatalf("write onto a link: %+v", res)
	}
	if b, _ := os.ReadFile(target); string(b) != "untouched" {
		t.Fatalf("the link's target was written: %q", b)
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".lever-1x.*"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

// limitRunner fails every guest command run with no output limit.
type limitRunner struct {
	proc.Runner
	t *testing.T
}

func (l limitRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	if _, ok := proc.OutputLimit(ctx); !ok {
		l.t.Errorf("unbounded guest command: %s %v", name, tail(args))
	}
	return l.Runner.Run(ctx, env, name, args...)
}

func (l limitRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	if _, ok := proc.OutputLimit(ctx); !ok {
		l.t.Errorf("unbounded guest command: %s %v", name, tail(args))
	}
	return l.Runner.RunStdin(ctx, stdin, env, name, args...)
}

// Every guest command import runs has its output bounded, and the session
// listing stops one past the bound in the guest.
func TestImportBoundsGuestOutput(t *testing.T) {
	f := newFixture(t)
	sessions := filepath.Join(f.home, ".scion", "project-configs", "lever__c857bb16", ".scion", "agents", "w1", "home", ".claude", "sessions")
	for i := range maxSessionFiles + 40 {
		write(t, filepath.Join(sessions, fmt.Sprintf("%04d.json", i)), `{"cwd": "/workspace"}`)
	}
	f.export()
	f.env.Jail = limitRunner{f.env.Jail, t}
	var out bytes.Buffer
	f.env.Out = &out
	if err := Import(context.Background(), f.env, ImportOpts{}); err != nil {
		t.Fatalf("import: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), fmt.Sprintf("more than %d records", maxSessionFiles)) {
		t.Fatalf("the bound is not reported:\n%s", out.String())
	}
	res, err := unshare(context.Background(), f.env.Jail, listSessionsScript, opListSessions, f.runtime().HomeDir("w1"), sessionsRel)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}
	if n := len(strings.Fields(res.Stdout)); n != maxSessionFiles+1 {
		t.Fatalf("the guest listed %d names, want %d", n, maxSessionFiles+1)
	}
}

// Import refuses a state directory inside the tree before any step.
func TestImportRefusesStateInsideTree(t *testing.T) {
	f := newFixture(t)
	f.export()
	inside := f.env.State
	inside.Dir = filepath.Join(f.env.App.Tree, ".lever-state")
	if err := os.Rename(f.env.State.Dir, inside.Dir); err != nil {
		t.Fatal(err)
	}
	f.env.State = inside
	*f.calls = nil
	err := Import(context.Background(), f.env, ImportOpts{SkipChat: true})
	if err == nil || !strings.Contains(err.Error(), "inside the tree") {
		t.Fatalf("import: %v", err)
	}
	if len(*f.calls) != 0 {
		t.Fatalf("the guest was touched: %v", *f.calls)
	}
	if ok, _ := marked(BundleDir(inside), markAgents); ok {
		t.Fatal("a step ran")
	}
}
