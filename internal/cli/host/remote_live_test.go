package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
)

// The proxy's live client passes the login and agent, hands on pane and
// gone frames (pings and unknown kinds skipped), and turns a refusal into a
// LiveError with the broker's status and reason.
func TestLiveClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorAgentsLive {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("login") {
		case "busy@x":
			w.Header().Set(broker.ReasonHeader, broker.ReasonLiveRate)
			http.Error(w, "too many", http.StatusTooManyRequests)
			return
		case "op@x":
		default:
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("agent") != "w1" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"kind":"ping"}` + "\n" +
			`{"kind":"pane","text":"hello\u001b[31m","at":"2026-12-13T12:00:00Z"}` + "\n" +
			`not json` + "\n" +
			`{"kind":"other","text":"x"}` + "\n" +
			`{"kind":"pane","too_large":true,"at":"2026-12-13T12:00:02Z"}` + "\n" +
			`{"kind":"pane","text":"hello","stale":true,"at":"2026-12-13T12:00:03Z"}` + "\n" +
			`{"kind":"gone","at":"2026-12-13T12:00:04Z"}` + "\n" +
			`{"kind":"pane","text":"after"}` + "\n"))
	}))
	defer srv.Close()
	live := liveClient(srv.Client(), srv.URL, time.Minute)
	ch, err := live(context.Background(), "op@x", "w1")
	if err != nil {
		t.Fatal(err)
	}
	var got []remoteproxy.LiveFrame
	for f := range ch {
		got = append(got, f)
	}
	if len(got) != 4 || got[0].Text != "hello\x1b[31m" || !got[1].TooLarge || !got[2].Stale || got[2].Text != "hello" || !got[3].Gone {
		t.Fatalf("frames %+v", got)
	}
	_, err = live(context.Background(), "busy@x", "w1")
	var le *remoteproxy.LiveError
	if !errors.As(err, &le) || le.Status != http.StatusTooManyRequests || le.Reason != broker.ReasonLiveRate {
		t.Fatalf("over the cap: %v", err)
	}
	if _, err = live(context.Background(), "c@x", "w1"); !errors.As(err, &le) || le.Status != http.StatusForbidden {
		t.Fatalf("refused: %v", err)
	}
	dead := liveClient(srv.Client(), "http://127.0.0.1:1", time.Minute)
	if _, err = dead(context.Background(), "op@x", "w1"); !errors.As(err, &le) || le.Status != http.StatusServiceUnavailable {
		t.Fatalf("no broker: %v", err)
	}
}

// A silent broker stream ends after the idle time.
func TestLiveClientIdle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ch, err := liveClient(srv.Client(), srv.URL, 50*time.Millisecond)(context.Background(), "op@x", "w1")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-ch:
		if open {
			t.Fatal("a frame from a silent stream")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a silent stream did not end")
	}
}

// The line buffer fits the largest frame the broker sends, its worst-case
// escaping included, and no more: well below the 1 MiB exec limit times
// six. The proxy refuses at the same size.
func TestMaxLiveLine(t *testing.T) {
	if remoteproxy.LiveMaxCapture != broker.LiveCaptureLimit {
		t.Fatalf("proxy %d, broker %d", remoteproxy.LiveMaxCapture, broker.LiveCaptureLimit)
	}
	b, err := json.Marshal(broker.PaneFrame{Kind: broker.PaneKindPane, Text: strings.Repeat("\x01", broker.LiveCaptureLimit), Stale: true, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxLiveLine || maxLiveLine > 2<<20 {
		t.Fatalf("a frame of %d bytes, a buffer of %d", len(b), maxLiveLine)
	}
}
