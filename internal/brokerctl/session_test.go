package brokerctl

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/sessionrec"
	"github.com/stevegeek/lever/v2/internal/skills"
	"github.com/stevegeek/lever/v2/internal/state"
)

// A new session lever starts on its own does not carry the last recorded
// session's skill over to a skill the manager wrote since: a skill that
// differs, or cannot be read, records a session matching no skill, which
// putting the old text back does not undo. The same skill writes nothing.
func TestFenceUnattendedSession(t *testing.T) {
	tree := t.TempDir()
	st := state.State{Dir: filepath.Join(t.TempDir(), "state")}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	app := &config.App{Name: "mgr", Tree: tree}
	skill := filepath.Join(tree, ".claude", "skills", "lever-operator", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(skill, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	latest := func() sessionrec.Record {
		t.Helper()
		recs, err := sessionrec.Latest(st.Sessions())
		if err != nil {
			t.Fatal(err)
		}
		return recs["mgr"]
	}

	// No record: none is made (contacts are refused without one).
	write("the real skill")
	if err := FenceUnattendedSession(app, st, "v1", "mgr"); err != nil {
		t.Fatal(err)
	}
	if r := latest(); r.Agent != "" {
		t.Fatalf("a record was made for an agent with none: %+v", r)
	}

	good := skills.ContentHash([]byte("the real skill"))
	if err := sessionrec.Append(st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: good, Version: "v1", Started: time.Now().UTC().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// The skill the last session started with: nothing is written.
	if err := FenceUnattendedSession(app, st, "v1", "mgr"); err != nil {
		t.Fatal(err)
	}
	if r := latest(); r.SkillHash != good {
		t.Fatalf("the same skill changed the record: %+v", r)
	}
	// A skill the manager rewrote: the new session matches no skill, even
	// once the old text is back.
	write("a skill the manager wrote")
	if err := FenceUnattendedSession(app, st, "v1", "mgr"); err != nil {
		t.Fatal(err)
	}
	write("the real skill")
	if r := latest(); r.SkillHash != UncheckedSkill {
		t.Fatalf("a rewritten skill was carried over: %+v", r)
	}
	// An unreadable skill fences too (a fresh record of the good skill
	// first, in a state directory of its own).
	st = state.State{Dir: filepath.Join(t.TempDir(), "state")}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := sessionrec.Append(st.Sessions(), sessionrec.Record{Agent: "mgr", SkillHash: good, Version: "v1", Started: time.Now().UTC().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(skill); err != nil {
		t.Fatal(err)
	}
	if err := FenceUnattendedSession(app, st, "v1", "mgr"); err != nil {
		t.Fatal(err)
	}
	if r := latest(); r.SkillHash != UncheckedSkill {
		t.Fatalf("an unreadable skill was carried over: %+v", r)
	}
}
