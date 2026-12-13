package host

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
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
