package broker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/termframe"
)

// holdKeyboard opens a session for opLogin on scratch and takes its
// keyboard.
func (f *termFixture) holdKeyboard(t *testing.T) *termConn {
	t.Helper()
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	if st := c.state(t); !st.You {
		t.Fatal("the take was refused")
	}
	return c
}

// Control frames come out of the input bucket: a loop of takes and
// releases cannot flood the audit log or the other sessions. The test's
// clock stands still, so the bucket never refills: only its first 64 KiB
// pass, about 16 control frames.
func TestTerminalControlFramesRateLimited(t *testing.T) {
	f := termBroker(t)
	a := f.mustOpen(t, opLogin, "scratch")
	b := f.mustOpen(t, secondOp, "scratch")
	go io.Copy(io.Discard, a.br)
	go io.Copy(io.Discard, b.br)
	go func() {
		for i := 0; i < 5000; i++ {
			if termframe.Write(a.c, termframe.Control, []byte(`{"type":"take"}`)) != nil ||
				termframe.Write(a.c, termframe.Control, []byte(`{"type":"release"}`)) != nil {
				return
			}
		}
	}()
	eventually(t, "the first take", func() bool { return strings.Contains(f.audit.String(), "take scratch") })
	time.Sleep(300 * time.Millisecond)
	if n := strings.Count(f.audit.String(), "take scratch"); n > termInputRate/termControlCost {
		t.Fatalf("%d takes audited from a flood", n)
	}
}

// A state replaces the state queued just before it; other messages keep
// their order; a session with termCtlQueue other messages unread is ended.
func TestTerminalStatesCoalesce(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	ts := f.b.term
	ts.mu.Lock()
	a := ts.agents["scratch"]
	var s *termSession
	for _, x := range a.sessions {
		s = x
	}
	takeCtlLocked(s)
	for i := 0; i < 10*termCtlQueue; i++ {
		f.b.sendLocked(s, termState{Type: "state", Cols: i})
	}
	if len(s.ctl) != 1 || !strings.Contains(string(s.ctl[0]), `"cols":639`) {
		t.Fatalf("queued %d: %s", len(s.ctl), s.ctl)
	}
	f.b.sendLocked(s, map[string]string{"type": "refused", "holder": "x"})
	f.b.sendLocked(s, termState{Type: "state", Cols: 1})
	f.b.sendLocked(s, termState{Type: "state", Cols: 2})
	if len(s.ctl) != 3 || !strings.Contains(string(s.ctl[1]), "refused") || !strings.Contains(string(s.ctl[2]), `"cols":2`) {
		t.Fatalf("queue %s", s.ctl)
	}
	ts.mu.Unlock()
	if st := c.state(t); st.Cols != 639 {
		t.Fatalf("first %+v", st)
	}
	_, raw, _ := c.control(t)
	if raw["type"] != "refused" {
		t.Fatalf("second %v", raw)
	}
	if st := c.state(t); st.Cols != 2 {
		t.Fatalf("third %+v", st)
	}
	// Other messages unread past the cap: the session is slow.
	ts.mu.Lock()
	for i := 0; i <= termCtlQueue; i++ {
		f.b.sendLocked(s, map[string]string{"type": "released", "reason": "idle"})
	}
	ts.mu.Unlock()
	if r := c.closed(t); r != termReasonSlow {
		t.Fatalf("reason %q", r)
	}
}

// A take waits while a delivery pastes into the pane, and the keyboard is
// the session's after it.
func TestTerminalTakeWaitsForPaste(t *testing.T) {
	f := termBroker(t)
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	pasting, finish := make(chan struct{}), make(chan struct{})
	f.rt.hook = func(context.Context, agentrt.MsgOpts) error {
		close(pasting)
		<-finish
		return nil
	}
	done := make(chan error, 1)
	go func() {
		done <- f.b.deliver(context.Background(), "scratch", agentrt.MsgOpts{To: "agent:scratch", Body: "x"})
	}()
	<-pasting
	c.send(t, termframe.Control, `{"type":"take"}`)
	time.Sleep(100 * time.Millisecond)
	if a := f.agent("scratch"); a.holder != "" {
		t.Fatal("the keyboard was taken during a paste")
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if st := c.state(t); !st.You {
		t.Fatalf("after the paste: %+v", st)
	}
}

// blockingWriter holds each Write until release is closed.
type blockingWriter struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func (w *blockingWriter) Close() error { return nil }

// A typed write under way when the keyboard is released finishes before a
// delivery pastes: no typed byte lands inside a paste.
func TestTerminalPasteWaitsForTypedWrite(t *testing.T) {
	f := termBroker(t)
	ts := f.b.term
	w := &blockingWriter{entered: make(chan struct{}), release: make(chan struct{})}
	s := &termSession{ID: "s1", Agent: "scratch", stream: &jail.Stream{In: w}, wake: make(chan struct{}, 1)}
	a := &termAgent{sessions: map[string]*termSession{"s1": s}, holder: "s1", free: make(chan struct{})}
	ts.mu.Lock()
	ts.agents["scratch"] = a
	ts.mu.Unlock()
	wrote := make(chan bool, 1)
	go func() { wrote <- f.b.termTyped(s, []byte("ls")) }()
	<-w.entered
	ts.mu.Lock()
	f.b.releaseLocked(a)
	ts.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		done <- f.b.deliver(context.Background(), "scratch", agentrt.MsgOpts{To: "agent:scratch", Body: "x"})
	}()
	time.Sleep(100 * time.Millisecond)
	if n := len(f.rt.sends()); n != 0 {
		t.Fatal("a paste ran during a typed write")
	}
	close(w.release)
	if !<-wrote {
		t.Fatal("the write failed")
	}
	if err := <-done; err != nil || len(f.rt.sends()) != 1 {
		t.Fatalf("after the write: %v %d", err, len(f.rt.sends()))
	}
	ts.mu.Lock()
	delete(ts.agents, "scratch")
	ts.mu.Unlock()
}

// Every direct send (sendRecorded: the queue notice, an operator note, a
// directive notice, a service host notice, a note to oneself) waits while
// the keyboard is held, and goes once it is released.
func TestTerminalDirectSendsWaitWhileTyping(t *testing.T) {
	f := termBroker(t)
	c := f.holdKeyboard(t)
	kinds := []string{sentledger.KindQueueNotice, sentledger.KindOperatorNote, sentledger.KindDirectiveNotice,
		sentledger.KindServiceHostNotice, sentledger.KindManager}
	errs := make(chan error, len(kinds))
	for _, k := range kinds {
		go func() {
			_, err := f.b.sendRecorded(context.Background(), "scratch", "scratch", k,
				func(ref string) string { return k + " " + ref }, agentrt.MsgOpts{To: "agent:scratch"})
			errs <- err
		}()
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("%d sends while typing", n)
	}
	c.send(t, termframe.Control, `{"type":"release"}`)
	for range kinds {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.rt.sends()); n != len(kinds) {
		t.Fatalf("%d sends after the release", n)
	}
}

// The five direct send paths go through sendRecorded, and the runtime's
// Message is called only from paste, whose callers hold the pane lock.
func TestTerminalEveryPasteTakesThePaneLock(t *testing.T) {
	for _, site := range []struct{ file, want string }{
		{"msgqueue.go", "sentledger.KindQueueNotice"},
		{"operator.go", "sentledger.KindOperatorNote"},
		{"directive_admin.go", "sentledger.KindDirectiveNotice"},
		{"hostwatch.go", "sentledger.KindServiceHostNotice"},
		{"msg.go", "kind, compose"},
	} {
		src, err := os.ReadFile(site.file)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`b\.sendRecorded\([^\n]*` + regexp.QuoteMeta(site.want)).Match(src) {
			t.Errorf("%s: no sendRecorded with %s", site.file, site.want)
		}
	}
	files, _ := filepath.Glob("*.go")
	pasteCalls := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, _ := os.ReadFile(name)
		if n := strings.Count(string(src), "b.runtime.Message("); n > 0 && name != "sent.go" {
			t.Errorf("%s calls the runtime's Message outside paste", name)
		}
		if n := strings.Count(string(src), "b.paste("); n > 0 {
			if name != "sent.go" {
				t.Errorf("%s calls paste", name)
			}
			pasteCalls += n
		}
	}
	// deliver, sendRecordedPost and finishSendLocked.
	if pasteCalls != 3 {
		t.Errorf("%d calls of paste", pasteCalls)
	}
}

// A wait for the pane gives up, sending nothing, when its context ends or
// the broker stops; the room queue then leaves the post unsent.
func TestTerminalPasteWaitGivesUp(t *testing.T) {
	f := termBroker(t)
	// The serving context, as ServeListeners sets it.
	bg, stop := context.WithCancel(context.Background())
	f.b.bgMu.Lock()
	f.b.bgCtx = bg
	f.b.bgMu.Unlock()
	f.holdKeyboard(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()
	if _, err := f.b.sendRecorded(ctx, "scratch", "scratch", sentledger.KindOperatorNote,
		func(string) string { return "x" }, agentrt.MsgOpts{To: "agent:scratch"}); !errors.Is(err, errPaneWait) {
		t.Fatalf("err %v", err)
	}
	if rec := f.post(t, opLogin, rooms.DirectKey("scratch", opLogin), "while typing", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", rec.Code, rec.Body)
	}
	time.Sleep(50 * time.Millisecond)
	stop()
	settle(f.b)
	if !errors.Is(f.b.deliver(context.Background(), "scratch", agentrt.MsgOpts{To: "agent:scratch"}), errPaneWait) {
		t.Fatal("a delivery after the stop")
	}
	if f.b.waitKeyboard("scratch") {
		t.Fatal("waitKeyboard after the stop")
	}
	if n := len(f.rt.sends()); n != 0 {
		t.Fatalf("%d sends", n)
	}
}

// An exec that ended by itself on the detach key gets no SIGHUP: its pid
// may be another's by then.
func TestTerminalNoHangupAfterTheExecEnded(t *testing.T) {
	f := termBroker(t)
	f.x.mu.Lock()
	f.x.exitOnDetach = true
	f.x.mu.Unlock()
	c := f.mustOpen(t, opLogin, "scratch")
	c.state(t)
	_ = c.c.Close()
	eventually(t, "the close line", func() bool { return strings.Contains(f.audit.String(), "close scratch") })
	if h := f.x.hungUp(); len(h) != 0 {
		t.Fatalf("hung up %v", h)
	}
}

// An open whose request is abandoned stops waiting for the pid line, and
// the audit says no client pid was had.
func TestTerminalAbandonedOpenStopsThePIDWait(t *testing.T) {
	f := termBroker(t)
	f.x.mu.Lock()
	f.x.silent = true
	f.x.mu.Unlock()
	c, err := net.Dial("tcp", strings.TrimPrefix(f.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	body := termBody(opLogin, "scratch")
	_, _ = io.WriteString(c, "POST "+PathOperatorAgentsTerminal+" HTTP/1.1\r\nHost: lever\r\nConnection: Upgrade\r\nUpgrade: lever-term\r\n"+
		"Content-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	eventually(t, "the exec", func() bool { return f.x.count() == 1 })
	_ = c.Close()
	eventually(t, "the failed open", func() bool { return strings.Contains(f.audit.String(), "no client pid") })
	if !f.x.stream(0).wasKilled() {
		t.Fatal("the exec was left")
	}
}

// A stopping broker waits for a session step under way, which then ends
// its exec rather than registering it.
func TestTerminalShutdownWaitsForAnOpen(t *testing.T) {
	f := termBroker(t)
	gate := make(chan struct{})
	f.x.mu.Lock()
	f.x.gate = gate
	f.x.mu.Unlock()
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := termBody(opLogin, "scratch")
	_, _ = io.WriteString(conn, "POST "+PathOperatorAgentsTerminal+" HTTP/1.1\r\nHost: lever\r\nConnection: Upgrade\r\nUpgrade: lever-term\r\n"+
		"Content-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	eventually(t, "the step", func() bool {
		f.b.term.mu.Lock()
		defer f.b.term.mu.Unlock()
		return f.b.term.total == 1
	})
	closed := make(chan struct{})
	go func() {
		f.b.closeTerminals(5 * time.Second)
		close(closed)
	}()
	select {
	case <-closed:
		t.Fatal("closeTerminals did not wait for the open")
	case <-time.After(100 * time.Millisecond):
	}
	close(gate)
	select {
	case <-closed:
	case <-time.After(6 * time.Second):
		t.Fatal("closeTerminals did not return")
	}
	if f.x.count() != 1 || !f.x.stream(0).wasKilled() {
		t.Fatal("the exec outlived the broker")
	}
	if len(f.b.term.agents) != 0 || f.b.term.total != 0 {
		t.Fatal("a session was registered")
	}
}

// The whole stop: ServeListeners with the operator socket on a Unix
// listener. A session open and typing is told "shutdown", its exec is
// killed and its client hung up, the close line is written, nothing is
// left, and ServeListeners returns within 7 s.
func TestTerminalServeListenersShutdown(t *testing.T) {
	f := termBroker(t)
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "op.sock")
	listen := func() net.Listener {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	opLn, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- f.b.ServeListeners(ctx, listen(), listen(), nil, opLn, nil) }()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	c, code := openOn(t, conn, opLogin, "scratch")
	if c == nil {
		t.Fatalf("open: %d", code)
	}
	c.state(t)
	c.send(t, termframe.Control, `{"type":"take"}`)
	if st := c.state(t); !st.You {
		t.Fatal("take refused")
	}
	start := time.Now()
	cancel()
	if r := c.closed(t); r != termReasonStop {
		t.Fatalf("reason %q", r)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 7*time.Second {
			t.Fatalf("took %v", d)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("ServeListeners did not return within 7 s")
	}
	if !f.x.stream(0).wasKilled() {
		t.Fatal("the exec outlived the broker")
	}
	if h := f.x.hungUp(); len(h) != 1 || h[0] != termCID+" 4321" {
		t.Fatalf("hung up %v", h)
	}
	if !strings.Contains(f.audit.String(), "close scratch") {
		t.Fatalf("no close line:\n%s", f.audit.String())
	}
	f.b.term.mu.Lock()
	left := len(f.b.term.agents) + f.b.term.total
	f.b.term.mu.Unlock()
	if left != 0 {
		t.Fatal("sessions left")
	}
	if c, err := net.DialTimeout("unix", sock, time.Second); err == nil {
		_ = c.Close()
		t.Fatal("the operator socket still accepts")
	}
}
