package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type liveCall struct{ login, agent string }

// liveConfig answers each stream with frames, already queued, and records
// who asked.
func liveConfig(t *testing.T, calls *[]liveCall, err error, frames ...LiveFrame) Config {
	t.Helper()
	cfg := chatConfig(t, nil)
	cfg.Live = func(_ context.Context, login, agent string) (<-chan LiveFrame, error) {
		*calls = append(*calls, liveCall{login, agent})
		if err != nil {
			return nil, err
		}
		ch := make(chan LiveFrame, len(frames))
		for _, f := range frames {
			ch <- f
		}
		close(ch)
		return ch, nil
	}
	return cfg
}

// sseEvents splits an SSE body into (event, data) pairs, comments left out.
func sseEvents(body string) [][2]string {
	var out [][2]string
	for _, block := range strings.Split(body, "\n\n") {
		var ev, data string
		for _, l := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(l, "event: "); ok {
				ev = v
			}
			if v, ok := strings.CutPrefix(l, "data: "); ok {
				data = v
			}
		}
		if ev != "" {
			out = append(out, [2]string{ev, data})
		}
	}
	return out
}

// An operator's stream: every capture is cleaned, a capture whose cleaned
// text did not change is not sent again, a refused capture is tooLarge
// with no text, gone ends the stream, and the audit has an open and a close
// line and never the text.
func TestLiveStream(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	var calls []liveCall
	var lines lockedLines
	cfg := liveConfig(t, &calls, nil,
		LiveFrame{Text: "\x1b[31mSECRETLINE\x1b[0m\n\x1b]8;;https://evil.test\x07link\x1b]8;;\x07‮<b>x</b>\n", At: at},
		LiveFrame{Text: "\x1b[32mSECRETLINE\n\x1b]8;;https://evil.test\x07link\x1b]8;;\x07‮<b>x</b>\n", At: at.Add(time.Second)},
		LiveFrame{TooLarge: true, At: at.Add(2 * time.Second)},
		LiveFrame{Text: strings.Repeat("y", LiveMaxCapture+1), At: at.Add(3 * time.Second)},
		LiveFrame{Text: strings.Repeat("row\n", 500), At: at.Add(4 * time.Second)},
		LiveFrame{Gone: true},
		LiveFrame{Text: "after gone"},
	)
	cfg.Audit = lines.add
	h := newTestHandler(cfg)
	rw := chatDo(h, chatOp, "GET", "/lever/api/agents/w1/live")
	if rw.Code != http.StatusOK || rw.Header().Get("Content-Type") != "text/event-stream" || rw.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("%d %q %s", rw.Code, rw.Header().Get("Content-Type"), rw.Body)
	}
	if len(calls) != 1 || calls[0] != (liveCall{chatOp, "w1"}) {
		t.Fatalf("calls %v", calls)
	}
	if !strings.HasPrefix(rw.Body.String(), "retry: 5000\n\n") {
		t.Fatalf("no retry line first: %q", rw.Body.String()[:min(40, rw.Body.Len())])
	}
	evs := sseEvents(rw.Body.String())
	var kinds []string
	for _, e := range evs {
		kinds = append(kinds, e[0])
	}
	// The second capture differs only in its escapes: not sent. The two
	// refused captures read the same: one event.
	if strings.Join(kinds, " ") != "pane pane pane gone" {
		t.Fatalf("events %v\n%s", kinds, rw.Body)
	}
	var first, big, long liveEvent
	for i, dst := range []*liveEvent{&first, &big, &long} {
		if err := json.Unmarshal([]byte(evs[i][1]), dst); err != nil {
			t.Fatal(err)
		}
	}
	if first.Text != "SECRETLINE\nlink<b>x</b>" || first.Truncated || !first.At.Equal(at) {
		t.Fatalf("first %+v", first)
	}
	if strings.ContainsAny(rw.Body.String(), "\x1b\x07‮") {
		t.Fatalf("a control character reached the page: %q", rw.Body)
	}
	// The page's names are camelCase (plan 4.6).
	if !strings.Contains(evs[1][1], `"tooLarge":true`) {
		t.Fatalf("too large frame %s", evs[1][1])
	}
	if !big.TooLarge || big.Text != "" || big.Truncated {
		t.Fatalf("too large %+v", big)
	}
	if n := strings.Count(long.Text, "\n") + 1; n != activityMaxLines || long.Truncated {
		t.Fatalf("long: %d lines, truncated %v", n, long.Truncated)
	}
	got := lines.all()
	if len(got) != 2 || got[0].Decision != DecisionLive || got[0].Reason != "open" || got[1].Reason != "close" || got[0].Agent != "w1" {
		t.Fatalf("audit %+v", got)
	}
	for _, l := range got {
		if b, _ := json.Marshal(l); strings.Contains(string(b), "SECRETLINE") {
			t.Fatalf("the text reached the audit: %s", b)
		}
	}
}

// A contact may not watch, even an agent of its list: refused before the
// backend. A refusal of the broker passes as a fixed word.
func TestLiveRefusals(t *testing.T) {
	var calls []liveCall
	h := newTestHandler(liveConfig(t, &calls, nil))
	for _, agent := range []string{"w1", "w2", "boss"} {
		if rw := chatDo(h, "c@x", "GET", "/lever/api/agents/"+agent+"/live"); rw.Code != http.StatusForbidden {
			t.Errorf("a contact on %s: %d", agent, rw.Code)
		}
	}
	if rw := chatDo(h, "stranger@x", "GET", "/lever/api/agents/w1/live"); rw.Code == http.StatusOK {
		t.Errorf("a stranger: %d", rw.Code)
	}
	if len(calls) != 0 {
		t.Fatalf("a refused login reached the broker: %v", calls)
	}
	for _, c := range []struct {
		err  error
		code int
		word string
	}{
		{&LiveError{Status: http.StatusTooManyRequests, Reason: "rate"}, http.StatusTooManyRequests, "rate"},
		{&LiveError{Status: http.StatusForbidden, Reason: "not-allowed"}, http.StatusForbidden, "not-allowed"},
		{&LiveError{Status: http.StatusBadGateway, Reason: "runtime-unavailable SECRET"}, http.StatusServiceUnavailable, "unavailable"},
		{errors.New("dial SECRET"), http.StatusServiceUnavailable, "unavailable"},
	} {
		var calls []liveCall
		h := newTestHandler(liveConfig(t, &calls, c.err))
		rw := chatDo(h, chatOp, "GET", "/lever/api/agents/w1/live")
		if rw.Code != c.code || strings.TrimSpace(rw.Body.String()) != `{"error":"`+c.word+`"}` {
			t.Errorf("%v: %d %s", c.err, rw.Code, rw.Body)
		}
	}
	cfg := chatConfig(t, nil)
	if rw := chatDo(newTestHandler(cfg), chatOp, "GET", "/lever/api/agents/w1/live"); rw.Code != http.StatusServiceUnavailable {
		t.Fatalf("no backend: %d", rw.Code)
	}
	if rw := chatDo(newTestHandler(liveConfig(t, &calls, nil)), chatOp, "HEAD", "/lever/api/agents/w1/live"); rw.Code != http.StatusMethodNotAllowed {
		t.Fatalf("HEAD: %d", rw.Code)
	}
}

// The stream ends when its context does (a revoked login, the 30-minute
// limit), with a close line.
func TestLiveStreamEndsWithContext(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.Audit = lines.add
	cfg.Live = func(ctx context.Context, _, _ string) (<-chan LiveFrame, error) {
		return make(chan LiveFrame), nil // never sends, never closes
	}
	h := newTestHandler(cfg)
	req := proxyRequest("GET", "/lever/api/agents/w1/live", nil)
	req.Header.Set("Tailscale-User-Login", chatOp)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	h.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
	got := lines.all()
	if len(got) != 2 || got[1].Reason != "close" {
		t.Fatalf("audit %+v", got)
	}
}

// A stale frame passes as stale with the last text, and the next good one
// clears it even when the text is the same.
func TestLiveStale(t *testing.T) {
	var calls []liveCall
	h := newTestHandler(liveConfig(t, &calls, nil,
		LiveFrame{Text: "a"}, LiveFrame{Text: "a", Stale: true}, LiveFrame{Text: "a", Stale: true}, LiveFrame{Text: "a"}))
	rw := chatDo(h, chatOp, "GET", "/lever/api/agents/w1/live")
	var stale []bool
	for _, e := range sseEvents(rw.Body.String()) {
		var ev liveEvent
		if err := json.Unmarshal([]byte(e[1]), &ev); err != nil || ev.Text != "a" {
			t.Fatalf("%v %+v", err, ev)
		}
		stale = append(stale, ev.Stale)
	}
	if fmt.Sprint(stale) != "[false true false]" {
		t.Fatalf("stale marks %v", stale)
	}
}

// A login revoked while its live stream is open loses the stream
// (gate.track), though the broker would keep sending.
func TestLiveRevokedLoginStreamCloses(t *testing.T) {
	rev := &revocation{}
	cfg := chatConfig(t, nil)
	cfg.LoginCurrent = rev.current
	opened := make(chan struct{})
	cfg.Live = func(ctx context.Context, _, _ string) (<-chan LiveFrame, error) {
		close(opened)
		return make(chan LiveFrame), nil // never sends, never closes
	}
	g := newTestHandler(cfg).(*gate)
	g.revokeEvery = 20 * time.Millisecond
	done := make(chan struct{})
	go func() {
		chatDo(g, chatOp, "GET", "/lever/api/agents/w1/live")
		close(done)
	}()
	select {
	case <-opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never opened")
	}
	rev.revoke(chatOp)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived the revocation")
	}
}
