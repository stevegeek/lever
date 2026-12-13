package broker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

// gatedCapture is a capture the test answers one call at a time: each call
// sends its agent on calls and waits for an answer.
type gatedCapture struct {
	calls    chan string
	answers  chan captureAnswer
	inFlight atomic.Int32
	overlap  atomic.Bool
}

type captureAnswer struct {
	text string
	err  error
}

func newGatedCapture(b *Broker) *gatedCapture {
	g := &gatedCapture{calls: make(chan string, 16), answers: make(chan captureAnswer)}
	b.capturePane = func(ctx context.Context, agent string, rows int) (string, error) {
		if rows != liveRows {
			return "", fmt.Errorf("rows %d", rows)
		}
		if g.inFlight.Add(1) > 1 {
			g.overlap.Store(true)
		}
		defer g.inFlight.Add(-1)
		g.calls <- agent
		select {
		case a := <-g.answers:
			return a.text, a.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return g
}

func (g *gatedCapture) next(t *testing.T) string {
	t.Helper()
	select {
	case a := <-g.calls:
		return a
	case <-time.After(5 * time.Second):
		t.Fatal("no capture")
	}
	return ""
}

func (g *gatedCapture) none(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case a := <-g.calls:
		t.Fatalf("an unexpected capture of %s", a)
	case <-time.After(d):
	}
}

func (g *gatedCapture) answer(text string, err error) { g.answers <- captureAnswer{text, err} }

func frameOf(t *testing.T, ch <-chan PaneFrame) PaneFrame {
	t.Helper()
	select {
	case f, ok := <-ch:
		if !ok {
			t.Fatal("the stream closed")
		}
		return f
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
	return PaneFrame{}
}

func fastPanes(b *Broker) {
	b.panes.busy, b.panes.idle, b.panes.idleAfter = 20*time.Millisecond, 80*time.Millisecond, 60*time.Millisecond
}

func loopStopped(t *testing.T, b *Broker) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		b.panes.mu.Lock()
		running := b.panes.running
		b.panes.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the capture loop still runs")
}

// Two subscribers share one capture loop: one capture serves both, a frame
// is sent only when the text changes, a late subscriber gets the newest
// frame at once, and the loop stops when the last one leaves.
func TestPaneWatchOneLoopForTwo(t *testing.T) {
	f := chatBroker(t)
	b := f.b
	fastPanes(b)
	g := newGatedCapture(b)
	a, leaveA, err := b.watchPane(context.Background(), opLogin, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if got := g.next(t); got != "worker" {
		t.Fatalf("captured %s", got)
	}
	g.answer("one\n", nil)
	if fr := frameOf(t, a); fr.Kind != PaneKindPane || fr.Text != "one\n" || fr.At.IsZero() {
		t.Fatalf("frame %+v", fr)
	}
	bch, leaveB, err := b.watchPane(context.Background(), strings.ToUpper(opLogin), "worker")
	if err != nil {
		t.Fatal(err)
	}
	if fr := frameOf(t, bch); fr.Text != "one\n" {
		t.Fatalf("the late subscriber got %+v", fr)
	}
	// The same text again: no frame. Then a change reaches both.
	g.next(t)
	g.answer("one\n", nil)
	g.next(t)
	g.answer("two\n", nil)
	for _, ch := range []<-chan PaneFrame{a, bch} {
		if fr := frameOf(t, ch); fr.Text != "two\n" {
			t.Fatalf("frame %+v", fr)
		}
	}
	leaveA()
	leaveA() // twice is harmless
	g.next(t)
	g.answer("three\n", nil)
	if fr := frameOf(t, bch); fr.Text != "three\n" {
		t.Fatalf("frame %+v", fr)
	}
	leaveB()
	// A capture in flight may finish; then nothing more.
	select {
	case <-g.calls:
		g.answer("late\n", nil)
	case <-time.After(100 * time.Millisecond):
	}
	loopStopped(t, b)
	g.none(t, 100*time.Millisecond)
	if g.overlap.Load() {
		t.Fatal("two captures ran at once")
	}
}

// The loop runs one capture at a time across agents, and spreads them over
// the period.
func TestPaneWatchOneCaptureAtATime(t *testing.T) {
	f := chatBroker(t)
	b := f.b
	fastPanes(b)
	g := newGatedCapture(b)
	_, l1, _ := b.watchPane(context.Background(), opLogin, "worker")
	_, l2, _ := b.watchPane(context.Background(), opLogin, "scratch")
	_, l3, _ := b.watchPane(context.Background(), opLogin, "assistant")
	defer l1()
	defer l2()
	defer l3()
	seen := map[string]int{}
	for range 9 {
		name := g.next(t)
		seen[name]++
		// While this capture runs no other starts.
		g.none(t, 30*time.Millisecond)
		g.answer("x "+name, nil)
	}
	if seen["worker"] < 2 || seen["scratch"] < 2 || seen["assistant"] < 2 {
		t.Fatalf("captures %v", seen)
	}
	if g.overlap.Load() {
		t.Fatal("two captures ran at once")
	}
}

// The busy rate while the text changes, the idle rate after idleAfter
// without a change.
func TestPaneWatchIdleRate(t *testing.T) {
	var p paneWatch
	now := time.Now()
	if d := p.period(now, now.Add(-9*time.Second)); d != liveBusy {
		t.Fatalf("busy %v", d)
	}
	if d := p.period(now, now.Add(-10*time.Second)); d != liveIdle {
		t.Fatalf("idle %v", d)
	}
	// paneResult: an unchanged text keeps lastChange, so the wait grows.
	b := chatBroker(t).b
	a := &paneAgent{name: "worker", subs: map[*paneSub]struct{}{}}
	b.panes.agents = map[string]*paneAgent{"worker": a}
	b.paneResult(a, "same", nil)
	if d := time.Until(a.due); d < liveBusy-time.Second || d > liveBusy {
		t.Fatalf("after a change: %v", d)
	}
	a.lastChange = time.Now().Add(-11 * time.Second)
	b.paneResult(a, "same", nil)
	if d := time.Until(a.due); d < liveIdle-time.Second || d > liveIdle {
		t.Fatalf("after 11 s still: %v", d)
	}
	b.paneResult(a, "changed", nil)
	if d := time.Until(a.due); d > liveBusy {
		t.Fatalf("after a new change: %v", d)
	}
	// A failed capture waits the idle period and sends nothing.
	sub := &paneSub{login: opLogin, ch: make(chan PaneFrame, 1)}
	a.subs[sub] = struct{}{}
	b.paneResult(a, "", errors.New("tmux said SECRET"))
	if d := time.Until(a.due); d < liveIdle-time.Second || len(sub.ch) != 0 {
		t.Fatalf("a failure: %v, %d frames", d, len(sub.ch))
	}
}

// fakeWatched puts agents in the watch with subscribers of login, and marks
// the loop running so it never captures them.
func fakeWatched(b *Broker, login string, names ...string) {
	b.panes.mu.Lock()
	defer b.panes.mu.Unlock()
	if b.panes.agents == nil {
		b.panes.agents = map[string]*paneAgent{}
		b.panes.wake = make(chan struct{}, 1)
	}
	b.panes.running = true
	for _, n := range names {
		a := b.panes.agents[n]
		if a == nil {
			a = &paneAgent{name: n, subs: map[*paneSub]struct{}{}}
			b.panes.agents[n] = a
		}
		a.subs[&paneSub{login: login, ch: make(chan PaneFrame, 1)}] = struct{}{}
	}
}

// The caps: 2 streams for a login on one agent, 4 agents for a login, 8
// for the instance. Joining an agent already watched passes the instance's.
func TestPaneWatchCaps(t *testing.T) {
	b := chatBroker(t).b
	b.capturePane = func(context.Context, string, int) (string, error) { return "", nil }
	ctx := context.Background()

	fakeWatched(b, opLogin, "worker", "worker")
	if _, _, err := b.watchPane(ctx, opLogin, "worker"); !errors.Is(err, errLiveRate) {
		t.Fatalf("a third stream: %v", err)
	}

	b = chatBroker(t).b
	b.capturePane = func(context.Context, string, int) (string, error) { return "", nil }
	fakeWatched(b, opLogin, "a1", "a2", "a3", "worker")
	if _, _, err := b.watchPane(ctx, opLogin, "scratch"); !errors.Is(err, errLiveRate) {
		t.Fatalf("a fifth agent: %v", err)
	}
	if _, leave, err := b.watchPane(ctx, opLogin, "worker"); err != nil {
		t.Fatalf("a second stream on a watched agent: %v", err)
	} else {
		leave()
	}

	b = chatBroker(t).b
	b.capturePane = func(context.Context, string, int) (string, error) { return "", nil }
	fakeWatched(b, "someone@example.org", "a1", "a2", "a3", "a4")
	fakeWatched(b, "else@example.org", "a5", "a6", "a7", "worker")
	if _, _, err := b.watchPane(ctx, opLogin, "scratch"); !errors.Is(err, errLiveRate) {
		t.Fatalf("a ninth agent: %v", err)
	}
	_, leave, err := b.watchPane(ctx, opLogin, "worker")
	if err != nil {
		t.Fatalf("an agent already watched: %v", err)
	}
	leave()
	rec := callOperator(t, b, http.MethodGet, liveURL(opLogin, "scratch"), "")
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get(ReasonHeader) != ReasonLiveRate {
		t.Fatalf("the route over the cap: %d", rec.Code)
	}
}

func liveURL(login, agent string) string {
	return PathOperatorAgentsLive + "?" + url.Values{"login": {login}, "agent": {agent}}.Encode()
}

// The broker decides the tier and the agent itself: a contact, an unknown
// login, an empty login, and a name that is no agent of this instance are
// refused before any capture.
func TestPaneWatchTier(t *testing.T) {
	b := chatBroker(t).b
	var asked atomic.Int32
	b.capturePane = func(context.Context, string, int) (string, error) { asked.Add(1); return "", nil }
	for _, c := range [][2]string{
		{contactLogin, "scratch"}, {"stranger@example.org", "worker"}, {"", "worker"},
		{opLogin, "nobody"}, {opLogin, "../x"}, {opLogin, ""},
	} {
		if _, _, err := b.watchPane(context.Background(), c[0], c[1]); !errors.Is(err, errLiveNotAllowed) {
			t.Errorf("%v: %v", c, err)
		}
		rec := callOperator(t, b, http.MethodGet, liveURL(c[0], c[1]), "")
		if rec.Code != http.StatusForbidden || rec.Header().Get(ReasonHeader) != ReasonChatNotAllowed {
			t.Errorf("%v: the route answers %d", c, rec.Code)
		}
	}
	if asked.Load() != 0 {
		t.Fatal("a refused request was captured")
	}
	b.capturePane = nil
	if rec := callOperator(t, b, http.MethodGet, liveURL(opLogin, "worker"), ""); rec.Code != http.StatusBadGateway {
		t.Fatalf("no capture wired: %d", rec.Code)
	}
}

// An over-size capture is refused, not cut: a too_large frame with no
// text, whether the exec's limit or the length caught it.
func TestPaneWatchOverSize(t *testing.T) {
	f := chatBroker(t)
	b := f.b
	fastPanes(b)
	g := newGatedCapture(b)
	ch, leave, err := b.watchPane(context.Background(), opLogin, "worker")
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	g.next(t)
	g.answer(strings.Repeat("x", jail.PaneOutputLimit+1), nil)
	if fr := frameOf(t, ch); !fr.TooLarge || fr.Text != "" {
		t.Fatalf("frame too_large %v, %d bytes", fr.TooLarge, len(fr.Text))
	}
	g.next(t)
	g.answer("small\n", nil)
	if fr := frameOf(t, ch); fr.TooLarge || fr.Text != "small\n" {
		t.Fatalf("frame %+v", fr)
	}
	g.next(t)
	g.answer("", fmt.Errorf("capture: %w", proc.ErrOutputLimit))
	if fr := frameOf(t, ch); !fr.TooLarge || fr.Text != "" {
		t.Fatalf("frame %+v", fr)
	}
}

// The route streams ndjson: the pane, then gone when the agent stops, and
// the stream ends; the subscriber is gone with it.
func TestOperatorLiveRoute(t *testing.T) {
	f := chatBroker(t)
	b := f.b
	fastPanes(b)
	n := 0
	b.capturePane = func(context.Context, string, int) (string, error) {
		n++
		if n == 1 {
			return "hello\x1b[31m\n", nil
		}
		return "", fmt.Errorf("capture: %w", jail.ErrNotRunning)
	}
	rec := callOperator(t, b, http.MethodGet, liveURL(opLogin, "worker"), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var kinds []string
	sc := bufio.NewScanner(rec.Body)
	for sc.Scan() {
		var fr PaneFrame
		if err := json.Unmarshal(sc.Bytes(), &fr); err != nil {
			t.Fatal(err)
		}
		if fr.Kind == PaneKindPing {
			continue
		}
		kinds = append(kinds, fr.Kind)
		if fr.Kind == PaneKindPane && fr.Text != "hello\x1b[31m\n" {
			t.Fatalf("text %q", fr.Text)
		}
	}
	if strings.Join(kinds, " ") != "pane gone" {
		t.Fatalf("frames %v", kinds)
	}
	loopStopped(t, b)
	b.panes.mu.Lock()
	defer b.panes.mu.Unlock()
	if len(b.panes.agents) != 0 {
		t.Fatalf("watched after gone: %v", b.panes.agents)
	}
}

// The live route is on the operator socket only, and no longer answers 501.
func TestOperatorLiveRegistered(t *testing.T) {
	for _, r := range laterRoutes {
		if strings.HasSuffix(r, PathOperatorAgentsLive) {
			t.Fatal("the live route is still a later route")
		}
	}
}

// Opening and closing a stream in a loop gets no faster captures: the
// spacing of captures outlives the loop.
func TestPaneWatchReopenKeepsTheRate(t *testing.T) {
	f := chatBroker(t)
	b := f.b
	b.panes.busy = 200 * time.Millisecond
	g := newGatedCapture(b)
	var starts []time.Time
	for range 2 {
		_, leave, err := b.watchPane(context.Background(), opLogin, "worker")
		if err != nil {
			t.Fatal(err)
		}
		g.next(t)
		starts = append(starts, time.Now())
		leave()
		g.answer("x", nil)
		loopStopped(t, b)
	}
	if gap := starts[1].Sub(starts[0]); gap < 150*time.Millisecond {
		t.Fatalf("a reopen captured again after %v", gap)
	}
}
