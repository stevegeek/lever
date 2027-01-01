package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/broker/rules"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/state"
)

// OrbStack has no web terminal (spike S2 was run on Lima only).
func TestRemoteTerminalOnlyOnLima(t *testing.T) {
	if remoteTerminal(&config.App{Backend: config.BackendOrbstack}, state.State{}) != nil {
		t.Fatal("a terminal on OrbStack")
	}
}

// The client of the broker's terminal route: the ticket step's size, a
// refusal's status and reason, and the upgraded stream.
func TestOperatorTerminalClient(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "op.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+broker.PathOperatorAgentsTerminal, func(w http.ResponseWriter, r *http.Request) {
		var req broker.TerminalRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		if req.Agent == "stopped" {
			w.Header().Set(broker.ReasonHeader, broker.ReasonNotRunning)
			http.Error(w, "not running", http.StatusConflict)
			return
		}
		if r.Header.Get("Upgrade") != broker.TermUpgrade {
			_ = json.NewEncoder(w).Encode(broker.TerminalSize{Cols: 120, Rows: 41})
			return
		}
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: lever-term\r\n\r\n")
		_ = brw.Flush()
		go func() {
			defer conn.Close()
			line, _ := bufio.NewReader(brw).ReadString('\n')
			_, _ = io.WriteString(conn, "echo:"+req.Login+":"+line)
		}()
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	o := operatorTerminal{sock: sock}
	cols, rows, err := o.Ticket(t.Context(), "op@x", "w1")
	if err != nil || cols != 120 || rows != 41 {
		t.Fatalf("ticket %d %d %v", cols, rows, err)
	}
	var te *remoteproxy.TerminalError
	if _, _, err := o.Ticket(t.Context(), "op@x", "stopped"); !errors.As(err, &te) || te.Status != http.StatusConflict || te.Reason != broker.ReasonNotRunning {
		t.Fatalf("refusal %v", err)
	}
	if _, err := o.Open(t.Context(), "op@x", "stopped"); !errors.As(err, &te) || te.Status != http.StatusConflict {
		t.Fatalf("open refusal %v", err)
	}
	rw, err := o.Open(t.Context(), "op@x", "w1")
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	if _, err := io.WriteString(rw, "hi\n"); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rw)
	if !strings.HasPrefix(string(got), "echo:op@x:hi") {
		t.Fatalf("stream %q", got)
	}
}

// History carries the broker's text, and its refusal.
func TestOperatorTerminalHistory(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+broker.PathOperatorAgentsHistory, func(w http.ResponseWriter, r *http.Request) {
		var req broker.TerminalRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Agent != "w1" {
			w.Header().Set(broker.ReasonHeader, "no-agent")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, "old rows for "+req.Login)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	o := operatorTerminal{sock: ln.Addr().String()}
	if b, err := o.History(context.Background(), "op@x", "w1"); err != nil || string(b) != "old rows for op@x" {
		t.Fatalf("%q %v", b, err)
	}
	var te *remoteproxy.TerminalError
	if _, err := o.History(context.Background(), "op@x", "w2"); !errors.As(err, &te) || te.Status != http.StatusNotFound {
		t.Fatalf("no agent: %v", err)
	}
}

// chainCID is the fake container of the chain test.
const chainCID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// The whole chain of spike S5: the gate, operatorTerminal, and the real
// broker's operator handler on a Unix socket, with a fake exec that echoes
// what is typed. A take, a key that arrives in the pane, the pane's output
// back on the WebSocket.
func TestTerminalChainThroughTheOperatorSocket(t *testing.T) {
	kp, err := token.Generate()
	if err != nil {
		t.Fatal(err)
	}
	caInst, err := ca.Generate()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var typed bytes.Buffer
	exec := &broker.TerminalExec{
		Container: func(context.Context, string) (string, error) { return chainCID, nil },
		Size:      func(context.Context, string) (int, int, error) { return 120, 41, nil },
		Attach: func(_ context.Context, _ string, rows, cols int) (*jail.Stream, error) {
			inR, inW := io.Pipe()
			outR, outW := io.Pipe()
			go func() {
				_, _ = io.WriteString(outW, "pid=4321\r\n")
				buf := make([]byte, 256)
				for {
					n, err := inR.Read(buf)
					if n > 0 {
						mu.Lock()
						typed.Write(buf[:n])
						mu.Unlock()
						_, _ = outW.Write([]byte("echo:" + string(buf[:n])))
					}
					if err != nil {
						_ = outW.Close()
						return
					}
				}
			}()
			var once sync.Once
			killed := make(chan struct{})
			kill := func() { once.Do(func() { close(killed); _ = inR.Close(); _ = outW.Close() }) }
			return &jail.Stream{In: inW, Out: outR, Wait: func() error { <-killed; return nil }, Kill: kill}, nil
		},
		Hangup: func(context.Context, string, int) error { return nil },
	}
	b := broker.New(broker.Config{
		Identity: broker.IdentityConfig{Keys: kp, CA: caInst, Tickets: ca.NewTicketStore(), Rules: rules.NewPolicy(),
			Registry: registry.New(), ManagerIdentity: "manager"},
		Dispatch: broker.DispatchConfig{Workers: []broker.WorkerSpec{{Name: "w1"}}, Terminal: exec,
			Rooms: rooms.Config{Manager: "manager", Workers: []string{"w1"}, Operators: []string{"op@x"}}},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "op.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: b.OperatorHandler(), ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	const host = "mac.ts.net"
	gate := remoteproxy.NewHandler(remoteproxy.Config{ServeHost: host, AllowedUsers: []string{"op@x"}, Operators: []string{"op@x"},
		ChatAgent: "manager", Workers: []string{"w1"}, Terminal: operatorTerminal{sock: sock}})
	front := httptest.NewServer(gate)
	t.Cleanup(front.Close)

	req := httptest.NewRequest("POST", "/lever/api/agents/w1/terminal", nil)
	req.Host = host
	for k, v := range map[string]string{"Tailscale-User-Login": "op@x", "Origin": "https://" + host, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	gate.ServeHTTP(rec, req)
	var tk struct {
		Ticket     string
		Cols, Rows int
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tk); rec.Code != http.StatusOK || err != nil || tk.Cols != 120 || tk.Rows != 41 {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body)
	}
	h := http.Header{}
	h.Set("Origin", "https://"+host)
	h.Set("Sec-Fetch-Site", "same-origin")
	h.Set("Tailscale-User-Login", "op@x")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/lever/api/agents/w1/terminal/ws", &websocket.DialOptions{
		Host: host, HTTPHeader: h, Subprotocols: []string{"lever-term.v1", tk.Ticket}, CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	readState := func() map[string]any {
		t.Helper()
		for {
			typ, p, err := c.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if typ == websocket.MessageText {
				var m map[string]any
				_ = json.Unmarshal(p, &m)
				return m
			}
		}
	}
	if m := readState(); m["type"] != "state" || m["you"] != false {
		t.Fatalf("first %v", m)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"take"}`)); err != nil {
		t.Fatal(err)
	}
	if m := readState(); m["you"] != true {
		t.Fatalf("take %v", m)
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	for {
		typ, p, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if typ == websocket.MessageBinary && strings.Contains(string(p), "echo:ls") {
			break
		}
	}
	mu.Lock()
	got := typed.String()
	mu.Unlock()
	if got != "ls\r" {
		t.Fatalf("typed %q", got)
	}
}
