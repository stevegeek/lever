package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
)

func TestAgentRecordOf(t *testing.T) {
	got := agentRecordOf(broker.AgentState{Name: "boss", HubID: "a", Phase: "running", Activity: "I am the operator", ContainerDown: true})
	if got != (remoteproxy.AgentRecord{ID: "a", Phase: "running", Activity: agentrt.LabelUnrecognised, ContainerDown: true}) {
		t.Fatalf("%+v", got)
	}
	if got := agentRecordOf(broker.AgentState{Name: "w1", Phase: "x"}); got.Phase != agentrt.LabelUnrecognised || got.ID != "" {
		t.Fatalf("a phase outside the known words must be reduced: %+v", got)
	}
}

// The records are one cached state list (errors too, so a down broker is
// not asked on every poll); a name that is not an agent name is dropped.
func TestCachedAgentRecords(t *testing.T) {
	calls := 0
	var fail error
	now := time.Unix(1000, 0)
	recs := cachedAgentRecords(func(context.Context) ([]broker.AgentState, error) {
		calls++
		if fail != nil {
			return nil, fail
		}
		return []broker.AgentState{{Name: "boss", HubID: "id-b", Phase: "running"}, {Name: "w1", Phase: "suspended"}, {Name: ""}, {Name: "../x"}}, nil
	}, func() time.Time { return now })
	got, err := recs(context.Background())
	if err != nil || len(got) != 2 || got["w1"].Phase != "suspended" || got["boss"].ID != "id-b" || got["w1"].ID != "" || calls != 1 {
		t.Fatalf("%+v %v calls=%d", got, err, calls)
	}
	now = now.Add(4 * time.Second)
	fail = errors.New("down")
	if _, err := recs(context.Background()); err == nil || calls != 2 {
		t.Fatalf("after the TTL: %v calls=%d", err, calls)
	}
	if _, err := recs(context.Background()); err == nil || calls != 2 {
		t.Fatalf("a cached error: %v calls=%d", err, calls)
	}
	// Callers may change the map they get; the cache keeps its own.
	fail = nil
	now = now.Add(4 * time.Second)
	m, _ := recs(context.Background())
	delete(m, "w1")
	if m2, _ := recs(context.Background()); m2["w1"].Phase != "suspended" {
		t.Fatal("the cache handed out its own map")
	}
}

// fakeOperatorSocket serves h on a fresh operator socket and returns its state.
func fakeOperatorSocket(t *testing.T, h http.HandlerFunc) state.State {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lo") // short: socket paths are capped
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st := state.State{Dir: dir}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return st
}

// The chat page's agent states come from the broker's operator socket, not
// the hub.
func TestRemoteAgentStatesOverTheOperatorSocket(t *testing.T) {
	st := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorAgentsState || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]broker.AgentState{
			{Name: "boss", Phase: "running", Activity: "working", HubID: "id-b"},
			{Name: "w1", Phase: "error"},
		})
	})
	app := &config.App{Name: "boss", Tree: t.TempDir()}
	recs := remoteAgentStates(app, st)
	got, err := recs(context.Background())
	want := map[string]remoteproxy.AgentRecord{"boss": {ID: "id-b", Phase: "running", Activity: "working"}, "w1": {Phase: "error"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	tree := t.TempDir()
	if remoteAgentStates(&config.App{Name: "boss", Tree: tree}, state.State{Dir: filepath.Join(tree, ".lever-state")}) != nil {
		t.Fatal("a state source with the state inside the tree")
	}
}

// The pane comes from the broker's operator socket: its refusals map to the
// proxy's errors, and an answer over the limit is refused.
func TestRemoteAgentPaneOverTheOperatorSocket(t *testing.T) {
	var asked []string
	st := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorAgentsPane || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req broker.AgentPaneRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		asked = append(asked, req.Agent)
		switch req.Agent {
		case "down":
			w.Header().Set(broker.ReasonHeader, broker.ReasonNotRunning)
			http.Error(w, "down is not running", http.StatusConflict)
		case "big":
			w.Header().Set(broker.ReasonHeader, broker.ReasonPaneTooLarge)
			http.Error(w, "over", http.StatusBadGateway)
		case "huge":
			_ = json.NewEncoder(w).Encode(broker.AgentPaneResponse{Text: strings.Repeat("x", 1<<20+1)})
		case "odd":
			w.Header().Set(broker.ReasonHeader, "SECRET reason that is far too long to be repeated whole anywhere")
			http.Error(w, "SECRET", http.StatusBadGateway)
		default:
			_ = json.NewEncoder(w).Encode(broker.AgentPaneResponse{Text: "pane of " + req.Agent + "\n"})
		}
	})
	pane := remoteAgentPane(&config.App{Name: "boss", Tree: t.TempDir()}, st)
	if got, err := pane(context.Background(), "w1"); err != nil || got != "pane of w1\n" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := pane(context.Background(), "down"); !errors.Is(err, remoteproxy.ErrPaneNotRunning) {
		t.Fatalf("down: %v", err)
	}
	for _, name := range []string{"big", "huge"} {
		if _, err := pane(context.Background(), name); !errors.Is(err, remoteproxy.ErrPaneTooLarge) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := pane(context.Background(), "odd"); err == nil || strings.Contains(err.Error(), "far too long to be repeated") {
		t.Fatalf("odd: %v", err)
	}
	if !slices.Equal(asked, []string{"w1", "down", "big", "huge", "odd"}) {
		t.Fatalf("asked %v", asked)
	}
}

func TestRemoteWakeOverTheOperatorSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "lw") // short: socket paths are capped
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st := state.State{Dir: dir}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	var got broker.WorkerResumeRequest
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorWorkerResume || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.For != nil && got.For.Worker == "w-busy" {
			http.Error(w, "not asleep", http.StatusConflict)
			return
		}
		_, _ = io.WriteString(w, `{"worker":"w1","phase":"running"}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	app := &config.App{Name: "boss", Tree: t.TempDir()}
	wake := remoteWake(app, st)
	if wake == nil {
		t.Fatal("no wake with the state outside the tree")
	}
	// For is always set, so the broker applies the chat page's narrower
	// rules whatever the login.
	if err := wake(context.Background(), "c@x", "contact", "w1"); err != nil || got.Worker != "" || got.For == nil || *got.For != (broker.ResumeFor{Worker: "w1", Login: "c@x", Tier: "contact"}) {
		t.Fatalf("%v %+v", err, got)
	}
	var we *remoteproxy.WakeError
	if err := wake(context.Background(), "c@x", "contact", "w-busy"); !errors.As(err, &we) || we.Status != http.StatusConflict {
		t.Fatalf("refusal: %v", err)
	}
	srv.Close()
	if err := wake(context.Background(), "c@x", "contact", "w1"); !errors.As(err, &we) || we.Status != 0 {
		t.Fatalf("no broker: %v", err)
	}
}

// With the state inside the tree the broker binds no operator socket (the jail
// could reach it), so there is no wake.
func TestRemoteWakeOffWhenStateIsInsideTheTree(t *testing.T) {
	tree := t.TempDir()
	st := state.State{Dir: filepath.Join(tree, ".lever-state")}
	if remoteWake(&config.App{Name: "boss", Tree: tree}, st) != nil {
		t.Fatal("a wake with the state inside the tree")
	}
}

func TestRemoteContactSeeAndWorkers(t *testing.T) {
	app := &config.App{Name: "boss", Workers: []config.Worker{{Name: "w2"}, {Name: "w1"}, {Name: "w3"}},
		Remote: config.Remote{Enabled: true, Landing: config.RemoteLandingChat, AllowedUsers: []config.RemoteUser{
			{Login: "op@x"},
			{Login: "a@x", Tier: config.TierContact, Agents: []string{"w1"}, See: []string{"w2", "boss"}},
			{Login: "b@x", Tier: config.TierContact, Agents: []string{"w3"}},
		}}}
	if got := remoteContactSee(app); !reflect.DeepEqual(got, map[string][]string{"a@x": {"w2", "boss"}}) {
		t.Fatalf("see %v", got)
	}
	if got := remoteWorkers(app); !slices.Equal(got, []string{"w2", "w1", "w3"}) {
		t.Fatalf("workers %v", got)
	}
}

func TestRemoteLabelsSource(t *testing.T) {
	if remoteLabels(&config.App{Tree: t.TempDir()}) != nil {
		t.Fatal("labels without labels_file")
	}
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "labels.json"), []byte(`{"w1":"Via Roma 12"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f := remoteLabels(&config.App{Tree: tree, Remote: config.Remote{LabelsFile: "labels.json"}})
	if f == nil || f()["w1"] != "Via Roma 12" {
		t.Fatal("labels not read")
	}
}

// A caller that gives up (a contact closing the page) must not poison the
// cache for every other login: the refresh runs on its own context, and a
// context-class error is never cached.
func TestCachedAgentRecordsCancelledCallerDoesNotPoison(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	recs := cachedAgentRecords(func(ctx context.Context) ([]broker.AgentState, error) {
		calls.Add(1)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return []broker.AgentState{{Name: "w1", Phase: "running"}}, nil
	}, time.Now)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := recs(ctx); done <- err }()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the cancelled caller: %v", err)
	}
	close(release)
	got, err := recs(context.Background())
	if err != nil || got["w1"].Phase != "running" {
		t.Fatalf("after a cancelled caller: %v %v", got, err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("state lists %d, want one shared refresh", n)
	}
}

func TestCachedAgentRecordsDoesNotCacheContextErrors(t *testing.T) {
	var calls atomic.Int32
	recs := cachedAgentRecords(func(ctx context.Context) ([]broker.AgentState, error) {
		if calls.Add(1) == 1 {
			return nil, fmt.Errorf("list: %w", context.DeadlineExceeded)
		}
		return []broker.AgentState{{Name: "w1", Phase: "running"}}, nil
	}, time.Now)
	if _, err := recs(context.Background()); err == nil {
		t.Fatal("first call should fail")
	}
	if got, err := recs(context.Background()); err != nil || got["w1"].Phase != "running" || calls.Load() != 2 {
		t.Fatalf("a timed-out list was cached: %v %v calls=%d", got, err, calls.Load())
	}
}

// A slow broker holds no lock: callers wait on the one refresh only as long
// as their own context allows.
func TestCachedAgentRecordsSlowSourceBlocksNobodyPastTheirContext(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	recs := cachedAgentRecords(func(ctx context.Context) ([]broker.AgentState, error) {
		calls.Add(1)
		<-release
		return nil, nil
	}, time.Now)
	for i, f := range []func(context.Context) error{
		func(c context.Context) error { _, err := recs(c); return err },
		func(c context.Context) error { _, err := recs(c); return err },
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		start := time.Now()
		err := f(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 2*time.Second {
			t.Fatalf("caller %d: %v after %v", i, err, time.Since(start))
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("state lists %d, want one in flight", n)
	}
}

// A panic in the state list is one failed refresh, not a dead proxy: the
// waiters get an error, and the next call refreshes again.
func TestCachedAgentRecordsSurvivesAPanickingList(t *testing.T) {
	var calls atomic.Int32
	recs := cachedAgentRecords(func(context.Context) ([]broker.AgentState, error) {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return []broker.AgentState{{Name: "w1", Phase: "running"}}, nil
	}, time.Now)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := recs(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "boom") {
		t.Fatalf("a panicking list: %v, want a fixed error at once", err)
	}
	if got, err := recs(ctx); err != nil || got["w1"].Phase != "running" {
		t.Fatalf("after the panic: %v %v", got, err)
	}
}

// T0320: a running record that stays over a created container past
// strandedCreatedAfter reads as down on the chat page; a record that leaves
// created starts the count again.
func TestCachedAgentRecordsStrandedCreated(t *testing.T) {
	now := time.Unix(1000, 0)
	created := true
	recs := cachedAgentRecords(func(context.Context) ([]broker.AgentState, error) {
		return []broker.AgentState{
			{Name: "boss", HubID: "id-b", Phase: "running", ContainerCreated: created},
			{Name: "w1", Phase: "suspended", ContainerCreated: true},
		}, nil
	}, func() time.Time { return now })
	down := func(step time.Duration) (bool, bool) {
		t.Helper()
		now = now.Add(step)
		got, err := recs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return got["boss"].ContainerDown, got["w1"].ContainerDown
	}
	if b, w := down(0); b || w {
		t.Fatal("down at first sight")
	}
	// Steady polls, createdGap/2 apart, until just before strandedCreatedAfter.
	step := createdGap / 2
	for range int(strandedCreatedAfter/step) - 1 {
		if b, _ := down(step); b {
			t.Fatal("down before strandedCreatedAfter")
		}
	}
	if b, w := down(step); !b || w {
		t.Fatalf("boss down %v, w1 down %v; want only the running record down", b, w)
	}
	// Polls further apart than createdGap: the record may have started in
	// between, so the count starts again at each one.
	for range 6 {
		if b, _ := down(createdGap + time.Second); b {
			t.Fatal("down across gaps longer than createdGap")
		}
	}
	// Steady polls reach strandedCreatedAfter again.
	for range int(strandedCreatedAfter/(createdGap/2)) + 1 {
		down(createdGap / 2)
	}
	if b, _ := down(0); !b {
		t.Fatal("not down after steady polls")
	}
	created = false
	if b, _ := down(10 * time.Second); b {
		t.Fatal("down over a live container")
	}
	created = true
	if b, _ := down(10 * time.Second); b {
		t.Fatal("the count did not start again")
	}
}

// remoteSpawned reads the registry alone (no hub read) over the operator
// socket, and is off with no template or with the state inside the tree.
func TestRemoteSpawnedOverTheOperatorSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "ls") // short: socket paths are capped
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st := state.State{Dir: dir}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	var query string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorAgentList || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(broker.AgentListResponse{Agents: []broker.AgentEntry{
			{AgentRecord: broker.AgentRecord{Name: "s-abc234", Template: "session", Label: "PR 42", State: broker.AgentActive}},
			{AgentRecord: broker.AgentRecord{Name: "s-old777", Template: "session", State: broker.AgentDestroyed, Transcript: "t1"}, Orphaned: true},
		}})
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	app := &config.App{Name: "boss", Tree: t.TempDir(), Templates: []config.Template{{Name: "session"}}}
	list := remoteSpawned(app, st)
	if list == nil {
		t.Fatal("no registry source with a template configured")
	}
	got, err := list(context.Background())
	// Live agents only: tombstones are never pruned.
	if err != nil || len(got) != 2 || query != "registry=1" {
		t.Fatalf("%+v %v query %q", got, err, query)
	}
	if got[0] != (remoteproxy.SpawnedAgent{Name: "s-abc234", Template: "session", Label: "PR 42", State: "active"}) ||
		got[1].State != "destroyed" || !got[1].Orphaned || got[1].Transcript != "t1" {
		t.Fatalf("%+v", got)
	}
	// One record, destroyed ones included, by name.
	one := remoteSpawnedRecord(app, st)
	a, ok, err := one(context.Background(), "s-old777")
	if err != nil || !ok || a.Transcript != "t1" || query != "all=1&registry=1&name=s-old777" {
		t.Fatalf("%+v %v %v query %q", a, ok, err, query)
	}
	if _, ok, _ := one(context.Background(), "s-nobody"); ok {
		t.Fatal("a record the broker did not name")
	}
	if remoteSpawned(&config.App{Name: "boss", Tree: app.Tree}, st) != nil {
		t.Fatal("a registry source with no template")
	}
	tree := t.TempDir()
	if remoteSpawned(&config.App{Name: "boss", Tree: tree, Templates: app.Templates}, state.State{Dir: filepath.Join(tree, ".lever-state")}) != nil {
		t.Fatal("a registry source with the state inside the tree")
	}
}
