package broker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/convbackup"
	"github.com/stevegeek/lever/v2/internal/workersession"
)

// phaseRuntime is fakeRuntime whose record follows its verbs: suspend and
// stop take the container down, a resume brings it up running.
type phaseRuntime struct{ *fakeRuntime }

func (p phaseRuntime) set(phase, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.agents[testInstanceProject] = []agentrt.Agent{{Slug: "worker", Phase: phase, ContainerStatus: status}}
}
func (p phaseRuntime) Suspend(ctx context.Context, w, proj string) error {
	p.fakeRuntime.Suspend(ctx, w, proj)
	p.set(agentrt.PhaseSuspended, stoppedDown)
	return nil
}
func (p phaseRuntime) Stop(ctx context.Context, w, proj string) error {
	p.fakeRuntime.Stop(ctx, w, proj)
	p.set(agentrt.PhaseStopped, stoppedDown)
	return nil
}
func (p phaseRuntime) Resume(ctx context.Context, w, proj string) error {
	p.fakeRuntime.Resume(ctx, w, proj)
	p.set(agentrt.PhaseRunning, "Up 1 second")
	return nil
}
func (p phaseRuntime) ResumeTask(ctx context.Context, w, proj, task string) error {
	p.fakeRuntime.ResumeTask(ctx, w, proj, task)
	p.set(agentrt.PhaseRunning, "Up 1 second")
	return nil
}

// fakeHome is the worker's home: the transcripts it holds, as one
// transcript's text (the session it belongs to writes its name there).
type fakeHome struct {
	transcript string // "" = no transcripts
	captures   int
	replaces   int
	replaceErr error
}

func tarGz(t *testing.T, prefix string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if prefix != "" {
		tw.WriteHeader(&tar.Header{Name: prefix + "/", Typeflag: tar.TypeDir, Mode: 0o700})
	}
	for name, body := range files {
		if prefix != "" {
			name = prefix + "/" + name
		}
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body)), ModTime: time.Now()})
		io.WriteString(tw, body)
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func (h *fakeHome) CaptureMax(_ context.Context, max int64) (string, bool, bool, error) {
	h.captures++
	if h.transcript == "" {
		return "", false, false, nil
	}
	raw := tarGzT(map[string]string{"-workspace/s.jsonl": h.transcript})
	if int64(len(raw)) > max {
		return "", false, false, convbackup.ErrTooLarge
	}
	return string(raw), true, false, nil
}

// tarGzT is tarGz for the fake, prefixed like a capture.
var tarGzT func(map[string]string) []byte

func (h *fakeHome) Replace(_ context.Context, archive io.Reader, _ string) error {
	h.replaces++
	if h.replaceErr != nil {
		return h.replaceErr
	}
	h.transcript = ""
	if archive == nil {
		return nil
	}
	zr, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if hd.Typeflag == tar.TypeReg {
			b, _ := io.ReadAll(tr)
			h.transcript += string(b)
		}
	}
}

func sessionsBroker(t *testing.T, phase string, limits func() workersession.Limits) (*Broker, phaseRuntime, *fakeHome, workersession.Store, *bytes.Buffer) {
	t.Helper()
	b, rt, audit := operatorStartBroker(t, phase, false, "start task")
	b.liveInterval = time.Millisecond
	rt.staticPhases = true
	pr := phaseRuntime{rt}
	pr.set(phase, map[bool]string{true: "Up 1 minute", false: stoppedDown}[phase == agentrt.PhaseRunning])
	b.runtime = pr
	tarGzT = func(f map[string]string) []byte { return tarGz(t, "projects", f) }
	home := &fakeHome{}
	store := workersession.Store{Dir: filepath.Join(t.TempDir(), "worker-sessions")}
	if limits == nil {
		limits = func() workersession.Limits {
			return workersession.Limits{MaxSessions: 500, MaxSize: 256 << 20, MaxTotal: 20 << 30, Expiry: 30 * 24 * time.Hour}
		}
	}
	b.sessions = &WorkerSessionsConfig{Store: store, Home: func(string) SessionHome { return home },
		Limits: func(string) workersession.Limits { return limits() }, Version: "test"}
	return b, pr, home, store, audit
}

func switchTo(t *testing.T, b *Broker, session string) *httpRecorder {
	t.Helper()
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionSwitch, `{"worker":"worker","session":"`+session+`"}`)
	return &httpRecorder{rec.Code, rec.Header().Get(ReasonHeader), rec.Body.String()}
}

type httpRecorder struct {
	code   int
	reason string
	body   string
}

// A worker goes from its first conversation to a new session, back, and
// forth again: each switch saves the session left on the host and the home
// holds only the one it goes to, whole.
func TestSessionSwitchRoundTrip(t *testing.T) {
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "{\"conv\":\"first\"}\n"

	if r := switchTo(t, b, "search-1"); r.code != 200 {
		t.Fatalf("to search-1: %+v", r)
	}
	if home.transcript != "" || len(rt.suspend) != 1 || len(rt.stopped) != 1 || len(rt.resumeTasks) != 1 || rt.resumeTasks[0] != "start task" {
		t.Fatalf("new session: home %q suspend %v stop %v tasks %q", home.transcript, rt.suspend, rt.stopped, rt.resumeTasks)
	}
	if a, _ := store.Active("worker"); a != "search-1" {
		t.Fatalf("active %q", a)
	}
	home.transcript = "{\"conv\":\"search-1\"}\n"

	if r := switchTo(t, b, workersession.DefaultSession); r.code != 200 {
		t.Fatalf("back to default: %+v", r)
	}
	if home.transcript != "{\"conv\":\"first\"}\n" {
		t.Fatalf("home after switching back: %q", home.transcript)
	}
	if len(rt.resumeTasks) != 1 || len(rt.resumed) != 2 || len(rt.stopped) != 1 {
		t.Fatalf("a stored session is continued, not restarted: resumed %v tasks %q stopped %v", rt.resumed, rt.resumeTasks, rt.stopped)
	}
	home.transcript += "{\"conv\":\"first, later\"}\n"

	if r := switchTo(t, b, "search-1"); r.code != 200 {
		t.Fatalf("to search-1 again: %+v", r)
	}
	if home.transcript != "{\"conv\":\"search-1\"}\n" {
		t.Fatalf("home: %q", home.transcript)
	}
	var out bytes.Buffer
	if _, err := workersession.Export(context.Background(), &out, func() (io.ReadCloser, error) {
		rc, _, err := store.Open("worker", workersession.DefaultSession)
		return rc, err
	}); err != nil || out.String() != "{\"conv\":\"first\"}\n{\"conv\":\"first, later\"}\n" {
		t.Fatalf("stored default: %q %v", out.String(), err)
	}

	// Already on it: nothing happens.
	n := home.captures
	if r := switchTo(t, b, "search-1"); r.code != 200 || home.captures != n {
		t.Fatalf("same session: %+v captures %d", r, home.captures)
	}
}

// A new session's first turn comes only from a task: a podman fresh start
// carries no earlier task. With neither --task-file nor a task_file the record is resumed with
// no task, so Claude waits at its prompt and writes no transcript; the
// request's task is the session's first turn.
func TestSessionSwitchNewSessionTask(t *testing.T) {
	for _, tc := range []struct {
		name, body, taskFile, want string
	}{
		{"request task", `"task":"look into the regression"`, "", "look into the regression"},
		{"request task over task_file", `"task":"look into the regression"`, "start task", "look into the regression"},
		{"task_file", "", "start task", "start task"},
		{"none", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
			spec, _ := b.workers.get("worker")
			spec.TaskPath = ""
			if tc.taskFile != "" {
				spec.TaskPath = filepath.Join(t.TempDir(), "task.md")
				if err := os.WriteFile(spec.TaskPath, []byte(tc.taskFile+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			b.workers.put(spec)
			home.transcript = "{\"conv\":\"first\"}\n"
			body := `{"worker":"worker","session":"s2"`
			if tc.body != "" {
				body += "," + tc.body
			}
			rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionSwitch, body+"}")
			if rec.Code != 200 {
				t.Fatalf("switch: %d %s", rec.Code, rec.Body)
			}
			if tc.want == "" {
				if len(rt.resumeTasks) != 0 || len(rt.resumed) != 1 {
					t.Fatalf("no task: resumed %v tasks %q; want one resume with no task", rt.resumed, rt.resumeTasks)
				}
				return
			}
			if len(rt.resumeTasks) != 1 || rt.resumeTasks[0] != tc.want {
				t.Fatalf("tasks %q, want %q", rt.resumeTasks, tc.want)
			}
		})
	}
}

func TestSessionSwitchRefusals(t *testing.T) {
	t.Run("bad name", func(t *testing.T) {
		b, _, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
		if r := switchTo(t, b, "../x"); r.code != 400 || r.reason != ReasonBadSession || home.captures != 0 {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("sessions off", func(t *testing.T) {
		b, _, _, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
		b.sessions = nil
		if r := switchTo(t, b, "a"); r.code != 409 || r.reason != ReasonSessionsOff {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("max sessions", func(t *testing.T) {
		b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, func() workersession.Limits {
			return workersession.Limits{MaxSessions: 2, MaxSize: 256 << 20, MaxTotal: 20 << 30, Expiry: 30 * 24 * time.Hour}
		})
		home.transcript = "x\n"
		if r := switchTo(t, b, "a"); r.code != 200 {
			t.Fatalf("first: %+v", r)
		}
		if r := switchTo(t, b, "b"); r.code != 409 || r.reason != ReasonSessionLimit {
			t.Fatalf("past max: %+v", r)
		}
		if a, _ := store.Active("worker"); a != "a" || len(rt.suspend) != 1 {
			t.Fatalf("changed: active %q suspends %v", a, rt.suspend)
		}
		// A stored session is no new one: switching back is allowed.
		if r := switchTo(t, b, workersession.DefaultSession); r.code != 200 {
			t.Fatalf("back: %+v", r)
		}
	})
	t.Run("too large", func(t *testing.T) {
		b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, func() workersession.Limits {
			return workersession.Limits{MaxSessions: 10, MaxSize: 10, MaxTotal: 20 << 30, Expiry: time.Hour}
		})
		home.transcript = strings.Repeat("big transcript ", 100)
		r := switchTo(t, b, "a")
		if r.code != 409 || r.reason != ReasonSessionTooLarge || !strings.Contains(r.body, "left suspended on session default") {
			t.Fatalf("%+v", r)
		}
		// Fail closed: never back on the session the next message is not for.
		if a, _ := store.Active("worker"); a != workersession.DefaultSession || home.replaces != 0 || len(rt.resumed) != 0 {
			t.Fatalf("active %q replaces %d resumed %v", a, home.replaces, rt.resumed)
		}
		if ok, _ := store.Has("worker", workersession.DefaultSession); ok {
			t.Fatal("saved past max_size")
		}
	})
	t.Run("max total", func(t *testing.T) {
		lim := workersession.Limits{MaxSessions: 10, MaxSize: 256 << 20, MaxTotal: 20 << 30, Expiry: 30 * 24 * time.Hour}
		b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, func() workersession.Limits { return lim })
		home.transcript = "x\n"
		if r := switchTo(t, b, "a"); r.code != 200 {
			t.Fatalf("first: %+v", r)
		}
		used, err := store.Usage("worker")
		if err != nil || used == 0 {
			t.Fatalf("usage %d %v", used, err)
		}
		// Full already: refused before the worker is touched.
		lim.MaxTotal = used
		if r := switchTo(t, b, "b"); r.code != 409 || r.reason != ReasonSessionTotal || !strings.Contains(r.body, "The worker was not touched") {
			t.Fatalf("full: %+v", r)
		}
		if len(rt.suspend) != 1 || home.captures != 1 {
			t.Fatalf("touched: suspends %v captures %d", rt.suspend, home.captures)
		}
		// Room for less than this session: known only once it is read.
		lim.MaxTotal = used + 10
		home.transcript = "y\n"
		if r := switchTo(t, b, "b"); r.code != 409 || r.reason != ReasonSessionTotal || !strings.Contains(r.body, "left suspended on session a") {
			t.Fatalf("past: %+v", r)
		}
		if a, _ := store.Active("worker"); a != "a" || home.replaces != 1 {
			t.Fatalf("changed: active %q replaces %d", a, home.replaces)
		}
		if ok, _ := store.Has("worker", "a"); ok {
			t.Fatal("saved past max_total")
		}
		lim.MaxTotal = 20 << 30
		if r := switchTo(t, b, "b"); r.code != 200 {
			t.Fatalf("with room: %+v", r)
		}
	})
	t.Run("replace fails before the swap", func(t *testing.T) {
		b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
		home.transcript = "x\n"
		home.replaceErr = convbackup.ErrNotSwapped
		if r := switchTo(t, b, "a"); r.code != 502 || len(rt.resumed) != 0 || home.transcript != "x\n" {
			t.Fatalf("%+v resumed %v", r, rt.resumed)
		}
		if a, _ := store.Active("worker"); a != workersession.DefaultSession {
			t.Fatalf("active %q", a)
		}
	})
	t.Run("stopped worker to a stored session", func(t *testing.T) {
		b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseStopped, nil)
		if _, err := store.Save("worker", "old", bytes.NewReader(tarGz(t, "projects", map[string]string{"-workspace/o.jsonl": "o\n"})), convbackup.Meta{}); err != nil {
			t.Fatal(err)
		}
		if r := switchTo(t, b, "old"); r.code != 409 || r.reason != ReasonStopped || home.captures != 0 || len(rt.resumed) != 0 {
			t.Fatalf("%+v", r)
		}
		// A new session is fine: a stopped record starts one.
		if r := switchTo(t, b, "fresh"); r.code != 200 || len(rt.suspend) != 0 || len(rt.resumeTasks) != 1 {
			t.Fatalf("new from stopped: %+v suspends %v tasks %v", r, rt.suspend, rt.resumeTasks)
		}
	})
}

func TestSessionDelete(t *testing.T) {
	b, _, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "x\n"
	if r := switchTo(t, b, "a"); r.code != 200 {
		t.Fatalf("%+v", r)
	}
	del := func(s string) (int, string) {
		rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionDelete, `{"worker":"worker","session":"`+s+`"}`)
		return rec.Code, rec.Header().Get(ReasonHeader)
	}
	if c, r := del("a"); c != 409 || r != ReasonActiveSession {
		t.Fatalf("active: %d %s", c, r)
	}
	if c, r := del("nope"); c != 404 || r != ReasonNoSession {
		t.Fatalf("missing: %d %s", c, r)
	}
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionDelete, `{"worker":"worker","session":"default"}`)
	var got WorkerSessionDeleted
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Session != "default" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ok, _ := store.Has("worker", "default"); ok {
		t.Fatal("still stored")
	}
}

// A phase that reads suspended is the worker's word: the home is touched
// only once the container is down, so a worker claiming suspended while it
// runs is refused with its home untouched.
func TestSessionSwitchWaitsForTheContainerDown(t *testing.T) {
	b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	rt.set(agentrt.PhaseSuspended, "Up 3 minutes")
	home.transcript = "x\n"
	if r := switchTo(t, b, "a"); r.code != 502 || home.captures != 0 || home.replaces != 0 || len(rt.suspend) != 0 {
		t.Fatalf("%+v captures %d replaces %d", r, home.captures, home.replaces)
	}
}

// A switch that failed part way through the install leaves the record
// saying so; the next switch saves the home under a name of its own, never
// over the session it was leaving.
func TestSessionSwitchRecoversAfterAPartialInstall(t *testing.T) {
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "{\"conv\":\"default\"}\n"
	home.replaceErr = context.DeadlineExceeded
	if r := switchTo(t, b, "a"); r.code != 502 || !strings.Contains(r.body, "part way") || len(rt.resumed) != 0 {
		t.Fatalf("%+v resumed %v", r, rt.resumed)
	}
	if cur, switching, _ := store.State("worker"); cur != "default" || switching != "a" {
		t.Fatalf("state %q %q", cur, switching)
	}
	// The home now holds something else: half of a, say.
	home.transcript = "{\"conv\":\"half of a\"}\n"
	home.replaceErr = nil
	if r := switchTo(t, b, "b"); r.code != 200 {
		t.Fatalf("%+v", r)
	}
	var out bytes.Buffer
	if _, err := workersession.Export(context.Background(), &out, func() (io.ReadCloser, error) {
		rc, _, err := store.Open("worker", "default")
		return rc, err
	}); err != nil || out.String() != "{\"conv\":\"default\"}\n" {
		t.Fatalf("default overwritten: %q %v", out.String(), err)
	}
	list, _ := store.List("worker")
	recovered := false
	for _, i := range list {
		recovered = recovered || strings.HasPrefix(i.Name, "recovered-")
	}
	if !recovered {
		t.Fatalf("no recovered session: %+v", list)
	}
	if cur, switching, _ := store.State("worker"); cur != "b" || switching != "" {
		t.Fatalf("state %q %q", cur, switching)
	}
}

// Files of the session left that could not be deleted keep the worker down.
func TestSessionSwitchLeftoverKeepsTheWorkerDown(t *testing.T) {
	b, rt, home, store, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "x\n"
	home.replaceErr = convbackup.ErrLeftover
	if r := switchTo(t, b, "a"); r.code != 502 || len(rt.resumed) != 0 || len(rt.resumeTasks) != 0 {
		t.Fatalf("%+v resumed %v", r, rt.resumed)
	}
	if a, _ := store.Active("worker"); a != "a" {
		t.Fatalf("active %q", a)
	}
}

// Switching to the session it is on continues a suspended worker and
// leaves a running one alone; a session name is lower case.
func TestSessionSwitchSameSessionAndNames(t *testing.T) {
	b, rt, home, _, _ := sessionsBroker(t, agentrt.PhaseSuspended, nil)
	if r := switchTo(t, b, "default"); r.code != 200 || len(rt.resumed) != 1 || home.captures != 0 {
		t.Fatalf("suspended: %+v resumed %v", r, rt.resumed)
	}
	if r := switchTo(t, b, "default"); r.code != 200 || len(rt.resumed) != 1 {
		t.Fatalf("running: %+v resumed %v", r, rt.resumed)
	}
	if r := switchTo(t, b, "Search-1"); r.code != 400 || r.reason != ReasonBadSession {
		t.Fatalf("upper case: %+v", r)
	}
}

// The socket's list and export, for a host program that talks only to it.
func TestSessionListAndExportOnTheSocket(t *testing.T) {
	b, _, home, _, _ := sessionsBroker(t, agentrt.PhaseRunning, nil)
	home.transcript = "{\"conv\":\"default\"}\n"
	if r := switchTo(t, b, "search-1"); r.code != 200 {
		t.Fatalf("%+v", r)
	}
	rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionList, `{"worker":"worker"}`)
	var list WorkerSessionList
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Sessions) != 2 {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	by := map[string]workersession.Info{}
	for _, i := range list.Sessions {
		by[i.Name] = i
	}
	if !by["search-1"].Active || by["search-1"].Saves != 0 || by["default"].Active || by["default"].Files != 1 {
		t.Fatalf("list %+v", list.Sessions)
	}
	rec = callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionExport, `{"worker":"worker","session":"default"}`)
	if rec.Code != 200 || rec.Body.String() != "{\"conv\":\"default\"}\n" || rec.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("export %d %q", rec.Code, rec.Body)
	}
	rec = callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionExport, `{"worker":"worker","session":"default","archive":true}`)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/gzip" || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x1f, 0x8b}) {
		t.Fatalf("archive %d", rec.Code)
	}
	for body, want := range map[string]int{
		`{"worker":"worker","session":"nope"}`: 404,
		`{"worker":"worker","session":"../x"}`: 400,
		`{"worker":"manager","session":"a"}`:   403,
	} {
		if rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionExport, body); rec.Code != want {
			t.Errorf("%s: %d, want %d", body, rec.Code, want)
		}
	}
}

// Messages that wait were sent to the session being left: a switch is
// refused before anything changes, unless it is asked to hand them over.
func TestSessionSwitchWithQueuedMessages(t *testing.T) {
	for _, tc := range []struct {
		phase, extra string
		code         int
	}{
		{agentrt.PhaseRunning, "", http.StatusConflict},
		{agentrt.PhaseSuspended, "", http.StatusConflict},
		{agentrt.PhaseSuspended, `,"with_queued":true`, http.StatusOK},
		{agentrt.PhaseStopped, "", http.StatusOK},
	} {
		b, rt, home, store, _ := sessionsBroker(t, tc.phase, nil)
		b.queue = newMsgQueue(MessageQueueConfig{Dir: filepath.Join(t.TempDir(), "q")})
		home.transcript = "{\"conv\":\"first\"}\n"
		if _, err := b.queue.add(context.Background(), queuedMsg{Slug: "worker", ID: "0123456789abcdef", Recipient: "worker", Sender: operatorActor, Kind: "k", Body: "for the first", QueuedAt: time.Now()}, ""); err != nil {
			t.Fatal(err)
		}
		rec := callOperator(t, b, http.MethodPost, PathOperatorWorkerSessionSwitch, `{"worker":"worker","session":"s2"`+tc.extra+`}`)
		if rec.Code != tc.code {
			t.Fatalf("%s%s: %d %s", tc.phase, tc.extra, rec.Code, rec.Body)
		}
		if tc.code == http.StatusOK {
			continue
		}
		active, _ := store.Active("worker")
		if rec.Header().Get(ReasonHeader) != ReasonMessagesQueued || len(rt.suspend) != 0 || home.captures != 0 || active == "s2" {
			t.Fatalf("%s: %s, suspends %v, captures %d, active %q", tc.phase, rec.Header().Get(ReasonHeader), rt.suspend, home.captures, active)
		}
		// One it is already on is no switch.
		if r := switchTo(t, b, workersession.DefaultSession); r.code != http.StatusOK {
			t.Fatalf("%s: the session it is on: %+v", tc.phase, r)
		}
	}
}

// A switch that did not finish can be run again whatever waits.
func TestSessionSwitchAgainWithQueuedMessages(t *testing.T) {
	b, _, home, store, _ := sessionsBroker(t, agentrt.PhaseSuspended, nil)
	b.queue = newMsgQueue(MessageQueueConfig{Dir: filepath.Join(t.TempDir(), "q")})
	home.transcript = "{\"conv\":\"part\"}\n"
	if err := store.BeginSwitch("worker", workersession.DefaultSession, "s2", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := b.queue.add(context.Background(), queuedMsg{ID: "0123456789abcdef", Recipient: "worker", Slug: "worker", Sender: operatorActor, Kind: "k", Body: "x", QueuedAt: time.Now()}, ""); err != nil {
		t.Fatal(err)
	}
	if r := switchTo(t, b, "s2"); r.code != http.StatusOK {
		t.Fatalf("%+v", r)
	}
}
