package config

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

const templateBase = "name: app\nbackend: orbstack\ntree: ./tree\nmanager:\n  obtain: [{tool: db, op: read}]\n" +
	"broker:\n  api_key_file: key\n  tools:\n    - {name: db, backend: \"http://127.0.0.1:3201\", command: [/bin/true], operations: [{name: read}, {name: write}]}\n" +
	"workers:\n  - {name: scratch, dir: workers/scratch}\n"

const sessionTmpl = "templates:\n  - name: session\n    prefix: s\n    dir_root: sessions\n    resources: {memory: 2GiB}\n    max_instances: 4\n    max_running: 2\n"

func loadTemplates(t *testing.T, body string) *App {
	t.Helper()
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func TestTemplateLoads(t *testing.T) {
	app := loadTemplates(t, templateBase+sessionTmpl+"    obtain: [{tool: db, op: read}]\n")
	tm, ok := app.TemplateByName("session")
	if !ok || tm.EffectivePrefix() != "s" || tm.EffectiveOnDestroy() != WorkspaceArchive || tm.MaySpawn(SpawnerManager) || !tm.MaySpawn(SpawnerOperator) {
		t.Fatalf("%+v", tm)
	}
	if tm.IdleSuspend != 0 {
		t.Fatalf("idle_suspend defaults to %s", tm.IdleSuspend)
	}
	if tm2, _ := loadTemplates(t, templateBase+sessionTmpl+"    idle_suspend: 2h\n").TemplateByName("session"); tm2.IdleSuspend.Hours() != 2 {
		t.Fatalf("idle_suspend 2h read as %s", tm2.IdleSuspend)
	}
	if got, ok := app.TemplateOf("s-abc234"); !ok || got.Name != "session" {
		t.Fatal("instance name not recognised")
	}
	for _, n := range []string{"s-abc23", "s-abc2345", "s-ABC234", "s-abc018", "session-abc234", "s"} {
		if _, ok := app.TemplateOf(n); ok {
			t.Errorf("%q read as an instance", n)
		}
	}
	w := tm.Worker("s-abc234")
	if w.Dir != "sessions/s-abc234" || w.Resources.Memory != "2GiB" || len(w.Obtain) != 2 || w.SkipRmConfirm {
		t.Fatalf("%+v", w)
	}
	on := loadTemplates(t, templateBase+sessionTmpl+"    even_more_dangerously_skip_permissions: true\n")
	if tm2, _ := on.TemplateByName("session"); !tm2.Worker("s-abc234").SkipRmConfirm {
		t.Fatal("a template's even_more_dangerously_skip_permissions does not reach its instances")
	}
	w.Obtain[0].Op = "write" // the instance's lists are its own
	if tm.Obtain[0].Op != "read" {
		t.Fatal("Worker aliased the template's grants")
	}
	dirs := app.AgentDirs()
	if len(dirs) != 2 || dirs[1].Dir != "sessions" {
		t.Fatalf("%+v", dirs)
	}
}

func TestTemplateRefusals(t *testing.T) {
	lima := strings.Replace(templateBase, "backend: orbstack", "backend: lima", 1)
	for name, tc := range map[string]struct{ body, want string }{
		"bad name":                   {strings.Replace(sessionTmpl, "name: session", "name: Session", 1), "template name"},
		"no dir_root":                {strings.Replace(sessionTmpl, "    dir_root: sessions\n", "", 1), "dir_root"},
		"dir_root escapes":           {strings.Replace(sessionTmpl, "dir_root: sessions", "dir_root: ../x", 1), "dir_root"},
		"dir_root is tree":           {strings.Replace(sessionTmpl, "dir_root: sessions", "dir_root: .", 1), "dir_root"},
		"overlaps a worker":          {strings.Replace(sessionTmpl, "dir_root: sessions", "dir_root: workers", 1), "overlap"},
		"no memory":                  {strings.Replace(sessionTmpl, "    resources: {memory: 2GiB}\n", "", 1), "resources.memory"},
		"no max_running":             {strings.Replace(sessionTmpl, "    max_running: 2\n", "", 1), "max_running"},
		"instances < running":        {strings.Replace(sessionTmpl, "max_instances: 4", "max_instances: 1", 1), "max_instances"},
		"bad on_destroy":             {sessionTmpl + "    on_destroy: {workspace: shred}\n", "on_destroy"},
		"bad spawner":                {sessionTmpl + "    spawners: [worker]\n", "spawners"},
		"idle_suspend too short":     {sessionTmpl + "    idle_suspend: 1m\n", "idle_suspend"},
		"idle_suspend too long":      {sessionTmpl + "    idle_suspend: 1000h\n", "idle_suspend"},
		"idle_suspend negative":      {sessionTmpl + "    idle_suspend: -1h\n", "idle_suspend"},
		"unknown tool":               {sessionTmpl + "    obtain: [{tool: nope, op: x}]\n", "nope"},
		"manager wider":              {sessionTmpl + "    spawners: [manager]\n    obtain: [{tool: db, op: write}]\n", "wider than itself"},
		"manager wider by delegate":  {sessionTmpl + "    spawners: [manager]\n    delegate: [{tool: db, op: write, to: [scratch]}]\n", "wider than itself"},
		"manager template delegates": {sessionTmpl + "    spawners: [manager]\n    obtain: [{tool: db, op: read}]\n    delegate: [{tool: db, op: read, to: [scratch]}]\n", "may not delegate"},
		"named like a worker":        {strings.Replace(sessionTmpl, "name: session", "name: scratch", 1), "already the name"},
		"prefix twice": {sessionTmpl + "  - name: other\n    prefix: s\n    dir_root: others\n    resources: {memory: 1GiB}\n    max_instances: 1\n    max_running: 1\n",
			"both use the prefix"},
		"bad messaging":         {sessionTmpl + "    messaging: manager\n", "messaging"},
		"max_runtime too short": {sessionTmpl + "    max_runtime: 1m\n", "max_runtime"},
		"max_runtime too long":  {sessionTmpl + "    max_runtime: 1000h\n", "max_runtime"},
		"max_runtime negative":  {sessionTmpl + "    max_runtime: -1h\n", "max_runtime"},
		"bad on_deadline":       {sessionTmpl + "    max_runtime: 1h\n    on_deadline: suspend\n", "on_deadline"},
		"on_deadline alone":     {sessionTmpl + "    on_deadline: destroy\n", "no max_runtime"},
		"past the VM's memory":  {"memory: 2560MiB\n" + sessionTmpl, "more than the VM's memory"},
		"default not a size": {strings.Replace(sessionTmpl, "resources: {memory: 2GiB}", "resources: {memory: 2GiB}\n    memory_sizes: [4GiB, 8GiB]", 1),
			"must be one of memory_sizes"},
	} {
		t.Run(name, func(t *testing.T) {
			base := templateBase
			if strings.HasPrefix(tc.body, "memory:") {
				base = lima
			}
			rejectNoHost(t, base+tc.body, tc.want)
		})
	}
}

// Template egress: unset follows the jail, closed seals the template's
// agents, and nothing widens a closed jail.
func TestTemplateEgress(t *testing.T) {
	closedJail := "egress: closed\n" + templateBase
	for name, tc := range map[string]struct {
		body           string
		sealed, closed bool
	}{
		"unset, open jail":    {templateBase + sessionTmpl, false, false},
		"open, open jail":     {templateBase + sessionTmpl + "    egress: open\n", false, false},
		"closed, open jail":   {templateBase + sessionTmpl + "    egress: closed\n", true, true},
		"unset, closed jail":  {closedJail + sessionTmpl, false, true},
		"closed, closed jail": {closedJail + sessionTmpl + "    egress: closed\n", true, true},
	} {
		app := loadTemplates(t, tc.body)
		tm, _ := app.TemplateByName("session")
		if tm.EgressSealed() != tc.sealed || app.TemplateEgressClosed(tm) != tc.closed {
			t.Errorf("%s: sealed %v, closed %v", name, tm.EgressSealed(), app.TemplateEgressClosed(tm))
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"open in a closed jail": {closedJail + sessionTmpl + "    egress: open\n", "cannot widen the jail"},
		"unknown value":         {templateBase + sessionTmpl + "    egress: sealed\n", "want closed|open"},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, tc.body, tc.want) })
	}
}

// A worker whose name has an instance's shape would share its CN.
func TestTemplateMessagingAndDeadline(t *testing.T) {
	tm, _ := loadTemplates(t, templateBase+sessionTmpl).TemplateByName("session")
	if tm.Messaging != "" || tm.MaxRuntime != 0 || tm.EffectiveOnDeadline() != OnDeadlineStop {
		t.Fatalf("defaults: %+v", tm)
	}
	tm, _ = loadTemplates(t, templateBase+sessionTmpl+"    messaging: none\n    max_runtime: 30m\n    on_deadline: destroy\n").TemplateByName("session")
	if tm.Messaging != MessagingNone || tm.MaxRuntime.Minutes() != 30 || tm.EffectiveOnDeadline() != OnDeadlineDestroy {
		t.Fatalf("%+v", tm)
	}
}

func TestTemplateMaxBudgetRange(t *testing.T) {
	for _, v := range []string{"10", "-5", "9999999999999"} {
		rejectNoHost(t, templateBase+sessionTmpl+"    max_budget: "+v+"\n", "max_budget")
	}
}

func TestTemplateMaxBudget(t *testing.T) {
	tm, _ := loadTemplates(t, templateBase+sessionTmpl).TemplateByName("session")
	if tm.MaxBudget != 0 {
		t.Fatalf("default %d", tm.MaxBudget)
	}
	tm, _ = loadTemplates(t, templateBase+sessionTmpl+"    max_budget: 5000000\n").TemplateByName("session")
	if tm.MaxBudget != 5_000_000 {
		t.Fatalf("%d", tm.MaxBudget)
	}
}

// A template may run many instances at once.
func TestTemplateFitAllowsManyRunning(t *testing.T) {
	loadTemplates(t, templateBase+strings.Replace(strings.Replace(sessionTmpl, "max_running: 2", "max_running: 20", 1), "max_instances: 4", "max_instances: 20", 1))
}

func TestTemplateRefusesAWorkerShapedLikeAnInstance(t *testing.T) {
	body := strings.Replace(templateBase, "name: scratch, dir: workers/scratch", "name: s-abcdef, dir: workers/s", 1)
	rejectNoHost(t, body+sessionTmpl, "has the shape of an instance")
}

// A manager-spawnable template may hold only what the manager holds.
func TestTemplateManagerSpawnerWithinTheManager(t *testing.T) {
	app := loadTemplates(t, templateBase+sessionTmpl+"    spawners: [manager]\n    obtain: [{tool: db, op: read}]\n")
	tm, _ := app.TemplateByName("session")
	if !tm.MaySpawn(SpawnerManager) {
		t.Fatal("manager may not spawn")
	}
}

// Delegates may name a template's instances, and only a declared template.
func TestTemplateDelegateTargets(t *testing.T) {
	body := strings.Replace(templateBase, "manager:\n  obtain: [{tool: db, op: read}]\n",
		"manager:\n  obtain: [{tool: db, op: read}]\n  delegate: [{tool: db, op: read, to: [\"template:session\"]}]\n", 1)
	loadTemplates(t, body+sessionTmpl)
	rejectNoHost(t, strings.Replace(body, "template:session", "template:nope", 1)+sessionTmpl, "names no declared template")
}

// Templates go into the shared-folder and read_only overlap checks.
func TestTemplateDirRootIsProtectedLikeAWorkerDir(t *testing.T) {
	body := strings.Replace(templateBase, "manager:\n", "manager:\n  read_only: [sessions/docs]\n", 1)
	rejectNoHost(t, body+sessionTmpl, "overlaps manager.read_only")
}

// Only the manager may delegate to the agents of a template it may spawn
// from: it steers them.
func TestDelegationToManagerTemplateIsTheManagers(t *testing.T) {
	tmpl := sessionTmpl + "    spawners: [manager]\n"
	mgr := strings.Replace(templateBase, "manager:\n  obtain: [{tool: db, op: read}]\n",
		"manager:\n  obtain: [{tool: db, op: read}]\n  delegate: [{tool: db, op: read, to: [\"template:session\"]}]\n", 1)
	loadTemplates(t, mgr+tmpl)
	wk := strings.Replace(templateBase, "{name: scratch, dir: workers/scratch}",
		"{name: scratch, dir: workers/scratch, obtain: [{tool: db, op: write}], delegate: [{tool: db, op: write, to: [\"template:session\"]}]}", 1)
	rejectNoHost(t, wk+tmpl, "only the manager may delegate")
}

// A template's dir_root is read-only in the manager, with no
// manager.read_only set: the manager cannot swap a spawned workspace for a
// link, nor write one. Worker dirs are pinned around it.
func TestTemplateDirRootIsReadOnlyForTheManager(t *testing.T) {
	app := loadTemplates(t, templateBase+strings.Replace(sessionTmpl, "dir_root: sessions", "dir_root: work/sessions", 1))
	got := map[string]TreeMount{}
	for _, m := range app.ManagerTreeMounts() {
		got[m.Rel] = m
	}
	if m, ok := got["work/sessions"]; !ok || !m.ReadOnly {
		t.Fatalf("dir_root not read-only: %+v", app.ManagerTreeMounts())
	}
	if m, ok := got["work"]; !ok || m.ReadOnly {
		t.Fatalf("dir_root's parent not pinned: %+v", app.ManagerTreeMounts())
	}
	if m, ok := got["workers/scratch"]; !ok || m.ReadOnly || !m.WorkerPin {
		t.Fatalf("worker dir not pinned: %+v", app.ManagerTreeMounts())
	}
	if len(app.ReadOnlyEntryMounts()) != 0 {
		t.Fatalf("a dir_root is no manager.read_only entry for the tool guard: %+v", app.ReadOnlyEntryMounts())
	}
}

// obtain values (T2057): one tool, each template held to its own values.
func TestGrantValues(t *testing.T) {
	app := loadTemplates(t, templateBase+sessionTmpl+"    obtain: [{tool: db, op: read, values: {repo: [a/x, a/y]}}]\n")
	tm, _ := app.TemplateByName("session")
	if got := tm.Obtain[0].Values["repo"]; len(got) != 2 || got[0] != "a/x" {
		t.Fatalf("values %+v", tm.Obtain)
	}
	// A worker and the manager take them too.
	body := strings.Replace(templateBase, "manager:\n  obtain: [{tool: db, op: read}]\n", "manager:\n  obtain: [{tool: db, op: read, values: {repo: [a/x, a/y]}}]\n", 1)
	loadTemplates(t, body+sessionTmpl+"    spawners: [manager]\n    obtain: [{tool: db, op: read, values: {repo: [a/x]}}]\n")
	for name, tc := range map[string]struct{ body, want string }{
		"empty list":      {sessionTmpl + "    obtain: [{tool: db, op: read, values: {repo: []}}]\n", "lists no value"},
		"empty key":       {sessionTmpl + "    obtain: [{tool: db, op: read, values: {\"\": [a]}}]\n", "empty key"},
		"empty value":     {sessionTmpl + "    obtain: [{tool: db, op: read, values: {repo: [\"\"]}}]\n", "empty or over-long"},
		"twice":           {sessionTmpl + "    obtain: [{tool: db, op: read, values: {repo: [a, a]}}]\n", "twice"},
		"unknown field":   {sessionTmpl + "    obtain: [{tool: db, op: read, value: {repo: [a]}}]\n", "value"},
		"wider values":    {sessionTmpl + "    spawners: [manager]\n    obtain: [{tool: db, op: read, values: {repo: [a/x, a/z]}}]\n", "wider than itself"},
		"listed twice":    {sessionTmpl + "    obtain: [{tool: db, op: read, values: {repo: [a]}}, {tool: db, op: read}]\n", "twice"},
		"drops the limit": {sessionTmpl + "    spawners: [manager]\n    obtain: [{tool: db, op: read}]\n", "without limiting"},
	} {
		b := templateBase
		if name == "wider values" || name == "drops the limit" {
			b = body
		}
		if _, err := LoadNoHostChecks(writeConfig(t, b+tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
}

// workers[].egress follows the rules of a template's.
func TestWorkerEgress(t *testing.T) {
	with := func(base, egress string) string {
		return strings.Replace(base, "dir: workers/scratch}", "dir: workers/scratch, egress: "+egress+"}", 1)
	}
	closedJail := "egress: closed\n" + templateBase
	for name, tc := range map[string]struct {
		body   string
		own    EgressMode
		closed bool
	}{
		"unset, open jail":    {templateBase, "", false},
		"open, open jail":     {with(templateBase, "open"), EgressOpen, false},
		"closed, open jail":   {with(templateBase, "closed"), EgressClosed, true},
		"unset, closed jail":  {closedJail, "", true},
		"closed, closed jail": {with(closedJail, "closed"), EgressClosed, true},
	} {
		app := loadTemplates(t, tc.body)
		if g := app.Workers[0]; g.Egress != tc.own || app.WorkerEgressClosed(g) != tc.closed {
			t.Errorf("%s: egress %q, closed %v", name, g.Egress, app.WorkerEgressClosed(g))
		}
	}
	for name, tc := range map[string]struct{ body, want string }{
		"open in a closed jail": {with(closedJail, "open"), "cannot widen the jail"},
		"unknown value":         {with(templateBase, "sealed"), "want closed|open"},
	} {
		t.Run(name, func(t *testing.T) { rejectNoHost(t, tc.body, tc.want) })
	}
}

func TestTemplateNestedVirt(t *testing.T) {
	lima := strings.Replace(templateBase, "backend: orbstack", "backend: lima", 1)
	tmpl := sessionTmpl + "    nested_virt: true\n"
	if app := loadTemplates(t, lima+sessionTmpl); app.AnyNestedVirt() || app.EffectiveGuestKernel() != GuestKernelGA {
		t.Fatal("nested_virt is not off by default")
	}
	if runtime.GOOS == "linux" {
		app := loadTemplates(t, lima+tmpl)
		if app.NestedVirt || !app.AnyNestedVirt() || !slices.Equal(app.NestedVirtTemplates(), []string{"session"}) || app.EffectiveGuestKernel() != GuestKernelHWE {
			t.Fatalf("nested %v, any %v, templates %v, kernel %s", app.NestedVirt, app.AnyNestedVirt(), app.NestedVirtTemplates(), app.EffectiveGuestKernel())
		}
		loadTemplates(t, "nested_virt: true\n"+lima+tmpl+"    spawners: [manager]\n")
	}
	for name, c := range map[string]struct{ body, want string }{
		"orbstack":        {templateBase + tmpl, "nested_virt is Lima-only"},
		"manager may":     {lima + tmpl + "    spawners: [manager]\n", "wider than itself"},
		"a command's run": {lima + tmpl + "    kind: command\n    command: [/bin/true]\n    max_runtime: 1h\n", "only a Claude agent has"},
		"not on a worker": {strings.Replace(lima, "dir: workers/scratch}", "dir: workers/scratch, nested_virt: true}", 1), "nested_virt"},
	} {
		if _, err := LoadNoHostChecks(writeConfig(t, c.body)); err == nil || (!strings.Contains(err.Error(), c.want) && runtime.GOOS == "linux") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := validateLimaKeys(&App{Backend: BackendLima, Templates: []Template{{Name: "a", NestedVirt: true}}}, "darwin"); err == nil || !strings.Contains(err.Error(), "qemu driver") {
		t.Errorf("darwin: %v", err)
	}
}
