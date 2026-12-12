package agent

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	return m
}

func TestMergeClaudeJSONBaseline(t *testing.T) {
	b, err := mergeClaudeJSON(nil, "/workspace", "2.1.322")
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, b)
	for _, k := range []string{"hasCompletedOnboarding", "bypassPermissionsModeAccepted", "effortCalloutDismissed",
		"officialMarketplaceAutoInstallAttempted", "officialMarketplaceAutoInstalled", "shiftEnterKeyBindingInstalled",
		"sonnet45MigrationComplete", "opus45MigrationComplete", "thinkingMigrationComplete"} {
		if m[k] != true {
			t.Errorf("%s = %v, want true", k, m[k])
		}
	}
	if m["numStartups"] != 2.0 {
		t.Errorf("numStartups = %v", m["numStartups"])
	}
	if m["lastOnboardingVersion"] != "2.1.322" || m["lastReleaseNotesSeen"] != "2.1.322" {
		t.Errorf("version keys = %v, %v", m["lastOnboardingVersion"], m["lastReleaseNotesSeen"])
	}
	projects := m["projects"].(map[string]any)
	if len(projects) != 1 {
		t.Fatalf("projects = %v, want only /workspace (no scion path)", projects)
	}
	ws := projects["/workspace"].(map[string]any)
	if ws["hasTrustDialogAccepted"] != true || ws["projectOnboardingSeenCount"] != 1.0 || len(ws) != 10 {
		t.Errorf("project entry = %v", ws)
	}
	if _, ok := m["customApiKeyResponses"]; ok {
		t.Error("customApiKeyResponses written")
	}
}

func TestMergeClaudeJSONKeepsWhatIsThere(t *testing.T) {
	existing := `{
	  "numStartups": 5, "userID": "abc", "firstStartTime": "x",
	  "mcpServers": {"lever-capability": {"type": "stdio", "command": "lever-agent", "args": ["serve-capability"]}},
	  "projects": {
	    "/workspace": {"mcpServers": {"own": {"command": "x"}}, "allowedTools": ["Bash"], "projectOnboardingSeenCount": 3},
	    "/other": {"hasTrustDialogAccepted": false}
	  },
	  "big": 12345678901234567890
	}`
	b, err := mergeClaudeJSON([]byte(existing), "/workspace", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "12345678901234567890") {
		t.Error("a large number lost its digits")
	}
	m := decode(t, b)
	if m["numStartups"] != 5.0 || m["userID"] != "abc" || m["hasCompletedOnboarding"] != true || m["bypassPermissionsModeAccepted"] != true {
		t.Errorf("top level = %v", m)
	}
	if _, ok := m["lastOnboardingVersion"]; ok {
		t.Error("version keys written with no version")
	}
	if _, ok := m["mcpServers"].(map[string]any)["lever-capability"]; !ok {
		t.Error("top-level mcpServers dropped")
	}
	projects := m["projects"].(map[string]any)
	ws := projects["/workspace"].(map[string]any)
	if _, ok := ws["mcpServers"].(map[string]any)["own"]; !ok {
		t.Error("project mcpServers dropped")
	}
	if ws["hasTrustDialogAccepted"] != true || ws["projectOnboardingSeenCount"] != 3.0 || ws["allowedTools"].([]any)[0] != "Bash" {
		t.Errorf("project entry = %v", ws)
	}
	if projects["/other"].(map[string]any)["hasTrustDialogAccepted"] != false {
		t.Error("another project changed")
	}
	if _, ok := m["customApiKeyResponses"]; ok {
		t.Error("customApiKeyResponses written")
	}
}

func TestMergeClaudeJSONNotAnObject(t *testing.T) {
	for _, s := range []string{"{", "[]", "null", `{"a":1} x`} {
		if _, err := mergeClaudeJSON([]byte(s), "/workspace", ""); !errors.Is(err, errNotObject) {
			t.Errorf("%q: err = %v, want errNotObject", s, err)
		}
	}
}

// scionHooks is what a migrated home holds: ten events of sciontool hooks.
const scionHooks = `{
  "SessionStart": [{"matcher": "*", "hooks": [{"name": "scion-status", "type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "SessionEnd": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "UserPromptSubmit": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "Stop": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}, {"type": "command", "command": "my-own-hook"}]}],
  "StopFailure": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "SubagentStop": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "PreToolUse": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}, {"matcher": "Bash", "hooks": [{"type": "command", "command": "guard.sh"}]}],
  "PostToolUse": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "PostToolUseFailure": [{"matcher": "*", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}],
  "Notification": [{"matcher": "permission_prompt", "hooks": [{"type": "command", "command": "sciontool hook --dialect=claude"}]}]
}`

func TestMergeUserSettings(t *testing.T) {
	b, err := mergeUserSettings(nil)
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, b)
	if _, ok := m["hooks"]; ok {
		t.Error("baseline has hooks")
	}
	if m["skipDangerousModePermissionPrompt"] != true || m["disableBundledSkills"] != true || m["includeCoAuthoredBy"] != false {
		t.Errorf("baseline = %v", m)
	}
	if deny := m["permissions"].(map[string]any)["deny"].([]any); len(deny) != 13 {
		t.Errorf("deny has %d names, want 13", len(deny))
	}

	existing := `{"env": {"ANTHROPIC_BASE_URL": "http://127.0.0.1:8462/llm", "CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN": "1"},
	  "includeCoAuthoredBy": true, "skipDangerousModePermissionPrompt": false, "hooks": ` + scionHooks + `}`
	b, err = mergeUserSettings([]byte(existing))
	if err != nil {
		t.Fatal(err)
	}
	m = decode(t, b)
	env := m["env"].(map[string]any)
	if len(env) != 2 || env["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:8462/llm" {
		t.Errorf("boot's env changed: %v", env)
	}
	if m["includeCoAuthoredBy"] != true {
		t.Error("the agent's own value replaced by the baseline's")
	}
	if m["skipDangerousModePermissionPrompt"] != true || m["disableArtifacts"] != true {
		t.Errorf("baseline keys not filled: %v", m)
	}
	if strings.Contains(string(b), "sciontool") {
		t.Errorf("a sciontool hook is left:\n%s", b)
	}
	hooks := m["hooks"].(map[string]any)
	if len(hooks) != 2 {
		t.Fatalf("hook events left = %v, want Stop and PreToolUse", hooks)
	}
	stop := hooks["Stop"].([]any)[0].(map[string]any)["hooks"].([]any)
	if len(stop) != 1 || stop[0].(map[string]any)["command"] != "my-own-hook" {
		t.Errorf("Stop = %v", stop)
	}
	pre := hooks["PreToolUse"].([]any)
	if len(pre) != 1 || pre[0].(map[string]any)["matcher"] != "Bash" {
		t.Errorf("PreToolUse = %v", pre)
	}

	// Only scion's hooks: the hooks key goes.
	b, err = mergeUserSettings([]byte(`{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "sciontool hook"}]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := decode(t, b)["hooks"]; ok {
		t.Error("an empty hooks key is left")
	}
	if _, err := mergeUserSettings([]byte("[")); !errors.Is(err, errNotObject) {
		t.Errorf("bad JSON: err = %v", err)
	}
}

func TestMergeInstructions(t *testing.T) {
	block := func(s string) string {
		return leverManagedBegin + "\n\n# Agent Instructions\n\n" + s + "\n\n" + leverManagedEnd + "\n"
	}
	for _, tc := range []struct{ name, existing, instr, want string }{
		{"new file", "", "do this", block("do this")},
		{"replace a Lever block", block("old") + "\nmy notes\n", "new", block("new") + "\nmy notes\n"},
		{"remove a scion block", "<!-- BEGIN SCION MANAGED -->\n# Agent Instructions\nrun sciontool\n<!-- END SCION MANAGED -->\n\nmine\n", "lever's", block("lever's") + "\nmine\n"},
		{"legacy scion markers", "a\n<!-- SCION_MANAGED_BEGIN -->x<!-- SCION_MANAGED_END -->\n", "", "a\n"},
		{"keep unmanaged text, no instructions", "just mine", "", "just mine\n"},
		{"empty instructions and no other text", block("old"), "", ""},
		{"nothing at all", "", "  \n", ""},
		{"unmatched begin keeps the text", "<!-- BEGIN SCION MANAGED -->\nkeep me", "", "<!-- BEGIN SCION MANAGED -->\nkeep me\n"},
		{"both blocks", block("old") + "<!-- BEGIN SCION MANAGED -->s<!-- END SCION MANAGED -->\nmine", "new", block("new") + "\nmine\n"},
	} {
		if got := mergeInstructions(tc.existing, tc.instr); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

func provisionHome(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func TestProvisionClaudeFreshHome(t *testing.T) {
	home := provisionHome(t)
	err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace", Instructions: "hello", ClaudeVersion: "2.1.322"})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{claudeJSONRel, claudeSettingsRel, claudeMDRel} {
		fi, err := os.Lstat(filepath.Join(home, rel))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v, want 0600", rel, fi.Mode().Perm())
		}
	}
	md, _ := os.ReadFile(filepath.Join(home, claudeMDRel))
	if !strings.Contains(string(md), "hello") {
		t.Errorf("CLAUDE.md = %q", md)
	}
	// A second run changes nothing but keeps working, and with no
	// instructions the file goes.
	if err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, claudeMDRel)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CLAUDE.md left with no instructions: %v", err)
	}
	m := decode(t, mustRead(t, filepath.Join(home, claudeJSONRel)))
	if m["lastOnboardingVersion"] != "2.1.322" {
		t.Error("version from the first run lost")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProvisionClaudeSetsAsideBadJSON(t *testing.T) {
	home := provisionHome(t)
	if err := os.WriteFile(filepath.Join(home, claudeJSONRel), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logged []string
	err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace",
		Log: func(f string, a ...any) { logged = append(logged, f) }})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, mustRead(t, filepath.Join(home, claudeJSONRel)))
	if m["numStartups"] != 2.0 {
		t.Error("baseline not written after setting the bad file aside")
	}
	aside, _ := filepath.Glob(filepath.Join(home, ".claude.json.lever-bad-*"))
	if len(aside) != 1 || string(mustRead(t, aside[0])) != "{broken" {
		t.Errorf("bad file not kept aside: %v", aside)
	}
	if len(logged) == 0 {
		t.Error("nothing logged")
	}
}

func TestProvisionClaudeRemovesScionSkills(t *testing.T) {
	home := provisionHome(t)
	for _, s := range []string{"scion-messaging", "team-creation", "my-skill"} {
		if err := os.MkdirAll(filepath.Join(home, claudeSkillsRel, s), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, claudeSkillsRel, s, "SKILL.md"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace"}); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(filepath.Join(home, claudeSkillsRel))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "my-skill" {
		t.Errorf("skills left = %v, want only my-skill", ents)
	}
}

func TestProvisionClaudeRefusesLinks(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "target")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{claudeJSONRel, claudeSettingsRel, claudeMDRel, claudeDirRel, claudeSkillsRel} {
		home := provisionHome(t)
		if err := os.MkdirAll(filepath.Join(home, filepath.Dir(rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		link := target
		if rel == claudeDirRel || rel == claudeSkillsRel {
			link = outside
		}
		if err := os.Symlink(link, filepath.Join(home, rel)); err != nil {
			t.Fatal(err)
		}
		err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace", Instructions: "x"})
		if !errors.Is(err, errRefusedPath) {
			t.Errorf("link at %s: err = %v, want errRefusedPath", rel, err)
		}
		if b := mustRead(t, target); string(b) != "{}" {
			t.Fatalf("link at %s: the target was written", rel)
		}
	}
	// A directory where a file belongs is refused too.
	home := provisionHome(t)
	if err := os.MkdirAll(filepath.Join(home, claudeJSONRel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ProvisionClaude(ProvisionConfig{Home: home, Workspace: "/workspace"}); !errors.Is(err, errRefusedPath) {
		t.Errorf("directory at .claude.json: err = %v", err)
	}
}

func TestParseClaudeVersion(t *testing.T) {
	for in, want := range map[string]string{
		"2.1.322 (Claude Code)\n": "2.1.322",
		"2.1.322":                 "2.1.322",
		"":                        "",
		"error: x":                "",
		"1.2":                     "",
	} {
		if got := ParseClaudeVersion(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
