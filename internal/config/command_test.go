package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const gateTmpl = "  - name: gate\n    kind: command\n    command: [sh, -c, \"make test\"]\n    dir_root: gates\n    resources: {memory: 2GiB}\n" +
	"    max_instances: 4\n    max_running: 2\n    max_runtime: 30m\n"

// A command template loads with its argv as written; it is no Claude agent,
// so no LLM grant is added and it does not count as an api-key agent.
func TestCommandTemplateLoads(t *testing.T) {
	key := filepath.Join(t.TempDir(), "key")
	mustWriteFile(t, key, "sk-x\n")
	apiKey := strings.Replace(templateBase, "llm_auth: subscription", "llm_auth: api-key\n  api_key_file: "+key, 1)
	app := loadTemplates(t, apiKey+"templates:\n"+gateTmpl+"    egress: closed\n")
	tm, ok := app.TemplateByName("gate")
	if !ok || !tm.IsCommand() || !slices.Equal(tm.Command, []string{"sh", "-c", "make test"}) || !tm.EgressSealed() {
		t.Fatalf("%+v", tm)
	}
	if len(tm.Obtain) != 0 {
		t.Fatalf("a command template was given grants: %+v", tm.Obtain)
	}
	// Closed needs no api-key: a command run reaches nothing.
	sub := loadTemplates(t, templateBase+"templates:\n"+gateTmpl+"    egress: closed\n")
	if sub.AnyAPIKeyAgent() {
		t.Fatal("a command template counted as an api-key agent")
	}
	if tm, _ := loadTemplates(t, templateBase+sessionTmpl).TemplateByName("session"); tm.IsCommand() {
		t.Fatal("a template is kind agent by default")
	}
	loadTemplates(t, templateBase+sessionTmpl+"    kind: agent\n")
	// Unset, a command run's egress is closed, on an open instance too; it
	// opens only when the template says so.
	if tm, _ := loadTemplates(t, templateBase+"templates:\n"+gateTmpl).TemplateByName("gate"); !tm.EgressSealed() {
		t.Fatal("a command template's unset egress is not closed")
	}
	if tm, _ := loadTemplates(t, templateBase+"templates:\n"+gateTmpl+"    egress: open\n").TemplateByName("gate"); tm.EgressSealed() {
		t.Fatal("egress: open on a command template is closed")
	}
	if tm, _ := loadTemplates(t, templateBase+sessionTmpl).TemplateByName("session"); tm.EgressSealed() {
		t.Fatal("an agent template's unset egress is closed")
	}
}

// What only a Claude agent has is refused on a command template, at load.
func TestCommandTemplateRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"no command":          {strings.Replace(gateTmpl, "    command: [sh, -c, \"make test\"]\n", "", 1), "names no program"},
		"empty program":       {strings.Replace(gateTmpl, "[sh, -c, \"make test\"]", "[\"\"]", 1), "names no program"},
		"escape in it":        {strings.Replace(gateTmpl, "\"make test\"", "\"a\\x1bb\"", 1), "control character"},
		"command on an agent": {strings.Replace(gateTmpl, "kind: command", "kind: agent", 1), "for kind: command only"},
		"bad kind":            {strings.Replace(gateTmpl, "kind: command", "kind: script", 1), "kind \"script\" invalid"},
		"model":               {gateTmpl + "    model: claude-x\n", "sets model"},
		"instructions":        {gateTmpl + "    instructions_file: i.md\n", "sets instructions_file"},
		"llm_auth":            {gateTmpl + "    llm_auth: api-key\n", "sets llm_auth"},
		"obtain":              {gateTmpl + "    obtain: [{tool: db, op: read}]\n", "sets obtain"},
		"delegate":            {gateTmpl + "    delegate: [{tool: db, op: read, to: [scratch]}]\n", "sets delegate"},
		"messaging":           {gateTmpl + "    messaging: none\n", "sets messaging"},
		"idle_suspend":        {gateTmpl + "    idle_suspend: 1h\n", "sets idle_suspend"},
		"skip permissions":    {gateTmpl + "    even_more_dangerously_skip_permissions: true\n", "even_more_dangerously_skip_permissions"},
		"after_compact_note":  {gateTmpl + "    after_compact_note: x\n", "after_compact_note"},
		"manager spawns":      {gateTmpl + "    spawners: [manager]\n", "only the operator and remote callers"},
		"no max_runtime":      {strings.Replace(gateTmpl, "    max_runtime: 30m\n", "", 1), "needs max_runtime"},
		"destroy at deadline": {gateTmpl + "    on_deadline: destroy\n", "on_deadline must be stop"},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, templateBase+"templates:\n"+tc.body, tc.want) })
	}
	// No agent may delegate to a command run.
	rejectNoHost(t, strings.Replace(templateBase, "{name: scratch, dir: workers/scratch}", "{name: scratch, dir: workers/scratch, delegate: [{tool: db, op: read, to: [\"template:gate\"]}]}", 1)+
		"templates:\n"+gateTmpl, "takes no delegation")
}
