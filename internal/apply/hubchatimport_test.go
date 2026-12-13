package apply

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/config"
)

// hub-chat-import runs right before migrate-agents, whose move deletes the
// hub's agent records it reads, and waits for the broker; a broker-only
// plan has none.
func TestPlanHubChatImportPlace(t *testing.T) {
	app := &config.App{Name: "demo", Backend: "orbstack", Tree: "/t", Manager: config.Manager{Image: "img"}}
	steps := Plan(app, PlanOpts{})
	i := slices.IndexFunc(steps, func(s Step) bool { return s.Kind == KindHubChatImport })
	if i < 0 || i+1 >= len(steps) || steps[i+1].Kind != KindMigrateAgents || i < slices.IndexFunc(steps, func(s Step) bool { return s.Kind == KindHubIdentity }) {
		t.Fatalf("hub-chat-import at %d in %v", i, planStepNames(steps))
	}
	if !slices.Contains(waitsFor(KindHubChatImport), "broker") {
		t.Fatal("hub-chat-import must wait for the broker")
	}
	if contains(planStepNames(Plan(app, PlanOpts{BrokerOnly: true})), string(KindHubChatImport)) {
		t.Fatal("a broker-only plan imports")
	}
}

// fakeImport is the step's collaborators, recording each call.
type fakeImport struct {
	done    bool
	records map[string]string
	listErr error
	rooms   []ChatImportRoom
	err     error
	calls   []string
	agents  map[string]string
}

func (f *fakeImport) wire(skip bool) *HubChatImport {
	return &HubChatImport{
		Done:     func() (bool, error) { f.calls = append(f.calls, "done?"); return f.done, nil },
		MarkDone: func() error { f.calls = append(f.calls, "mark"); f.done = true; return nil },
		Skip:     skip,
		HubAgents: func(context.Context) (map[string]string, error) {
			f.calls = append(f.calls, "list")
			return f.records, f.listErr
		},
		Import: func(_ context.Context, agents map[string]string) ([]ChatImportRoom, error) {
			f.calls = append(f.calls, "import")
			f.agents = agents
			return f.rooms, f.err
		},
	}
}

func importRun(f *fakeImport, skip bool) (*run, *[]string) {
	var logs []string
	app := &config.App{Name: "boss", Tree: "/t", Workers: []config.Worker{{Name: "w1"}, {Name: "w2"}}}
	return &run{app: app, d: Deps{
		HubChatImport: f.wire(skip),
		Log:           func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) },
	}}, &logs
}

// The ids are fetched from the hub and only the manager's and the config
// workers' DMs are imported; one line names each room's count or why it
// was skipped (text the hub or a login holds is made terminal-safe); the
// done mark is written last, and a second run does nothing.
func TestHubChatImportStep(t *testing.T) {
	f := &fakeImport{
		records: map[string]string{"boss": "id-boss", "w1": "id-w1", "spawned-1": "id-s1", "gone": "id-gone"},
		rooms: []ChatImportRoom{
			{Login: "op@x", Agent: "boss", Imported: 12},
			{Login: "op@x", Agent: "w1", Imported: 3, Skipped: 1},
			{Login: "c@x", Agent: "w1", Note: "the room does not exist for this login"},
			{Login: "new\x1b[2J@x", Note: "no hub user is recorded"},
		},
	}
	r, logs := importRun(f, false)
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"done?", "list", "import", "mark"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if want := map[string]string{"boss": "id-boss", "w1": "id-w1"}; !maps.Equal(f.agents, want) {
		t.Fatalf("agents %v", f.agents)
	}
	all := strings.Join(*logs, "\n")
	for _, want := range []string{
		"op@x with boss: 12 messages imported",
		"op@x with w1: 3 messages imported, 1 skipped",
		"c@x with w1: skipped (the room does not exist for this login)",
		"skipped (no hub user is recorded)",
	} {
		if !strings.Contains(all, want) {
			t.Fatalf("no line %q in\n%s", want, all)
		}
	}
	if strings.Contains(all, "\x1b") {
		t.Fatalf("an escape reached the terminal:\n%q", all)
	}
	f.calls = nil
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil || !slices.Equal(f.calls, []string{"done?"}) {
		t.Fatalf("second run: %v, calls %v", err, f.calls)
	}
}

// --skip-chat-import writes the done mark and reads nothing from the hub.
func TestHubChatImportSkip(t *testing.T) {
	f := &fakeImport{records: map[string]string{"boss": "id-boss"}}
	r, logs := importRun(f, true)
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"done?", "mark"}) || !strings.Contains(strings.Join(*logs, "\n"), "--skip-chat-import") {
		t.Fatalf("calls %v, logs %v", f.calls, *logs)
	}
}

// A hub with no agent records has nothing to import: no import, and the
// done mark is written once migrate-agents completes (a fresh install never
// imports later), not before.
func TestHubChatImportNoRecords(t *testing.T) {
	f := &fakeImport{}
	r, _ := importRun(f, false)
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil || !slices.Equal(f.calls, []string{"done?", "list"}) {
		t.Fatalf("%v, calls %v", err, f.calls)
	}
	if f.done {
		t.Fatal("the mark was written before migrate-agents")
	}
	if err := r.step(context.Background(), Step{Kind: KindMigrateAgents}); err != nil {
		t.Fatal(err)
	}
	if !f.done || slices.Contains(f.calls, "import") {
		t.Fatalf("after migrate-agents: mark %v, calls %v", f.done, f.calls)
	}
}

// A failed migrate-agents writes no mark for a hub with no records.
func TestHubChatImportNoRecordsMigrateFails(t *testing.T) {
	f := &fakeImport{}
	r, _ := importRun(f, false)
	r.d.MigrateAgents = func(context.Context) (MigrateReport, error) { return MigrateReport{}, errors.New("broker down") }
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil {
		t.Fatal(err)
	}
	if err := r.step(context.Background(), Step{Kind: KindMigrateAgents}); err == nil || f.done {
		t.Fatalf("err %v, mark %v", err, f.done)
	}
}

// A hub whose records name none of the configured agents imports an empty
// map, names each configured agent it lacks, and still writes the mark.
func TestHubChatImportNoConfiguredAgents(t *testing.T) {
	f := &fakeImport{records: map[string]string{"spawned-1": "id-s1"}}
	r, logs := importRun(f, false)
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"done?", "list", "import", "mark"}) || len(f.agents) != 0 {
		t.Fatalf("calls %v, agents %v", f.calls, f.agents)
	}
	all := strings.Join(*logs, "\n")
	for _, name := range []string{"boss", "w1", "w2"} {
		if !strings.Contains(all, "chat import: "+name+": the hub holds no record of it") {
			t.Fatalf("no line for %s in\n%s", name, all)
		}
	}
}

// A failed list or import fails the step, with the way past it, and writes
// no mark; the rooms done before the failure are still named.
func TestHubChatImportFails(t *testing.T) {
	f := &fakeImport{records: map[string]string{"boss": "id-boss"}, rooms: []ChatImportRoom{{Login: "op@x", Agent: "boss", Imported: 2}},
		err: errors.New("hub history: HTTP 500")}
	r, logs := importRun(f, false)
	err := r.step(context.Background(), Step{Kind: KindHubChatImport})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "--skip-chat-import") || !strings.Contains(err.Error(), "no agent is moved") {
		t.Fatalf("err = %v", err)
	}
	if f.done || !strings.Contains(strings.Join(*logs, "\n"), "op@x with boss: 2 messages imported") {
		t.Fatalf("mark %v, logs %v", f.done, *logs)
	}
	g := &fakeImport{listErr: errors.New("hub down")}
	r, _ = importRun(g, false)
	if err := r.step(context.Background(), Step{Kind: KindHubChatImport}); err == nil || g.done || slices.Contains(g.calls, "import") {
		t.Fatalf("list failure: %v, calls %v", err, g.calls)
	}
}

// A failure of the import stops the apply before migrate-agents: no agent
// is moved off scion, and the manager is not started.
func TestHubChatImportFailureStopsBeforeMigration(t *testing.T) {
	f := scionOKRunner()
	app := helloApp(t.TempDir())
	imp := &fakeImport{records: map[string]string{app.Name: "id-mgr"}, err: errors.New("hub history: HTTP 500")}
	migrated := false
	deps := Deps{
		Scion:         hubScion(f, app),
		HubChatImport: imp.wire(false),
		MigrateAgents: func(context.Context) (MigrateReport, error) {
			migrated = true
			return MigrateReport{Done: true}, nil
		},
	}
	fm := newFakeManager("hello", "")
	deps.ManagerVerbs, deps.ManagerRecord = fm, fm.record
	err := runApply(app, deps)
	if err == nil || !strings.Contains(err.Error(), "hub-chat-import") {
		t.Fatalf("Run = %v", err)
	}
	if migrated || imp.done {
		t.Fatalf("migrated %v, marked %v", migrated, imp.done)
	}
	if c := fm.called(); c != "" {
		t.Fatalf("the manager was touched: %s", c)
	}
}
