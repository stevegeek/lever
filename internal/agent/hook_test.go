package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// statusSink is a fake gateway that records each status post.
type statusSink struct {
	mu    sync.Mutex
	posts []wire.StatusReport
	paths []string
}

func newStatusSink(t *testing.T) (*statusSink, *httptest.Server) {
	t.Helper()
	s := &statusSink{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep wire.StatusReport
		_ = json.NewDecoder(r.Body).Decode(&rep)
		s.mu.Lock()
		s.posts, s.paths = append(s.posts, rep), append(s.paths, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	return s, srv
}

func (s *statusSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.posts)
}

func TestHookPostsTheEvent(t *testing.T) {
	sink, srv := newStatusSink(t)
	for _, ev := range wire.StatusEvents {
		if err := Hook(context.Background(), ev, strings.NewReader(`{"source":"startup"}`), "%3", srv.URL); err != nil {
			t.Fatalf("%s: %v", ev, err)
		}
	}
	if sink.count() != len(wire.StatusEvents) {
		t.Fatalf("posts = %v", sink.posts)
	}
	for i, ev := range wire.StatusEvents {
		if sink.posts[i] != (wire.StatusReport{Event: ev}) || sink.paths[i] != "POST "+wire.PathAgentStatus {
			t.Errorf("post %d = %+v at %s", i, sink.posts[i], sink.paths[i])
		}
	}
}

func TestHookOutsideAPanePostsNothing(t *testing.T) {
	sink, srv := newStatusSink(t)
	for _, pane := range []string{"", "x3", "%", "%12345678901"} {
		_ = Hook(context.Background(), wire.StatusEventPrompt, nil, pane, srv.URL)
	}
	_ = Hook(context.Background(), "made_up", nil, "%1", srv.URL)
	if n := sink.count(); n != 0 {
		t.Fatalf("posted %d times", n)
	}
}

func TestHookAfterACompactionPostsNothing(t *testing.T) {
	sink, srv := newStatusSink(t)
	_ = Hook(context.Background(), wire.StatusEventSessionStart, strings.NewReader(`{"hook_event_name":"SessionStart","source":"compact"}`), "%1", srv.URL)
	if n := sink.count(); n != 0 {
		t.Fatalf("posted %d times after a compaction", n)
	}
	// Other events never read the input.
	_ = Hook(context.Background(), wire.StatusEventStop, strings.NewReader(`{"source":"compact"}`), "%1", srv.URL)
	if n := sink.count(); n != 1 {
		t.Fatalf("stop posted %d times", n)
	}
}

// Input over the cap is not parsed: its source is unknown, so the session
// start is posted.
func TestHookIgnoresStdinOverTheCap(t *testing.T) {
	sink, srv := newStatusSink(t)
	big := `{"source":"compact","pad":"` + strings.Repeat("x", hookStdinCap) + `"}`
	if err := Hook(context.Background(), wire.StatusEventSessionStart, strings.NewReader(big), "%1", srv.URL); err != nil {
		t.Fatal(err)
	}
	if n := sink.count(); n != 1 {
		t.Fatalf("posted %d times", n)
	}
}

// blockingReader never returns: a hook input that is never closed.
type blockingReader struct{ done chan struct{} }

func (b blockingReader) Read([]byte) (int, error) { <-b.done; return 0, io.EOF }

func TestHookDeadGatewayReturnsWithinTheBound(t *testing.T) {
	// A listener that accepts and never answers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	done := make(chan struct{})
	defer close(done)
	start := time.Now()
	err = Hook(context.Background(), wire.StatusEventSessionStart, blockingReader{done}, "%1", "http://"+ln.Addr().String())
	if el := time.Since(start); el > hookTimeout+500*time.Millisecond {
		t.Fatalf("took %v", el)
	}
	if err == nil || errors.Is(err, errHookSkipped) {
		t.Fatalf("err = %v, want a timeout", err)
	}
}
