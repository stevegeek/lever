package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	registry "github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/wire"
)

func TestJailHandlerGatewayDeniesNoCert(t *testing.T) {
	var reached bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	defer up.Close()

	b := New(testConfig(t))
	// Gateways are bound when JailHandler() is called, so register first.
	if err := b.reg.Register(regTool("db", up.URL, "read")); err != nil {
		t.Fatal(err)
	}

	h := b.JailHandler()

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"table":"A","_capability":"fake"}}}`
	r := httptest.NewRequest("POST", "/mcp/db/", bytes.NewReader([]byte(body)))
	// Deliberately no r.TLS set → no client cert.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (no client cert must deny)", w.Code)
	}
	if reached {
		t.Fatal("SECURITY: backend reached despite missing client cert")
	}
}

func TestAdminHandlerRegisterAddsTool(t *testing.T) {
	b := New(testConfig(t))
	// Pre-load the config envelope for "calendar" (config-authoritative: tool
	// cannot register unless the host config already knows about it).
	_ = b.reg.Register(registry.Tool{
		Name: "calendar", Backend: "http://127.0.0.1:3203",
		Operations: map[string]registry.Operation{"list": {Name: "list"}},
	})
	h := b.AdminHandler()

	body, _ := json.Marshal(wire.RegisterRequest{
		Name:       "calendar",
		Backend:    "http://127.0.0.1:3203",
		Operations: []wire.OperationSpec{{Name: "list"}},
	})
	r := httptest.NewRequest("POST", "/register", bytes.NewReader(body))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if !b.reg.HasOperation("calendar", "list") {
		t.Fatal("calendar.list should be registered after POST /register")
	}
}

// The jail listener serves no ticket-minting route: a ticket handed to the
// manager would let a compromised manager enrol as any declared worker.
// /provision answers 404, whoever asks.
func TestJailHandlerDoesNotServeProvision(t *testing.T) {
	b := New(testConfig(t))
	h := b.JailHandler()
	r := httptest.NewRequest("POST", "/provision", bytes.NewReader([]byte(`{"worker":"worker"}`)))
	r.TLS = leafFor(t, b, "manager")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("/provision on the jail handler returned %d, want 404", w.Code)
	}
	// Nor the host-side mint: that is admin/loopback only.
	r = httptest.NewRequest("POST", wire.PathWorkerTicket, bytes.NewReader([]byte(`{"worker":"worker"}`)))
	r.TLS = leafFor(t, b, "manager")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("%s on the jail handler returned %d, want 404", wire.PathWorkerTicket, w.Code)
	}
}

func TestAdminHandlerDoesNotExposeProvision(t *testing.T) {
	b := New(testConfig(t))
	h := b.AdminHandler()

	r := httptest.NewRequest("POST", "/provision", bytes.NewReader([]byte(`{}`)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)

	if w.Code != http.StatusNotFound {
		t.Fatalf("/provision on admin handler returned %d, want 404 (should not be exposed)", w.Code)
	}
}

func TestServeListenersRejectsNonLoopbackAdmin(t *testing.T) {
	b := New(testConfig(t))
	jailLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	// Bind admin on a non-loopback-guaranteed wildcard address (0.0.0.0).
	adminLn, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	certSrc, err := b.ca.NewServerCertSource("host.orb.internal", []string{"host.orb.internal"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	errc := make(chan error, 1)
	go func() { errc <- b.ServeListeners(context.Background(), jailLn, adminLn, nil, nil, certSrc) }()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("ServeListeners must reject a non-loopback admin listener")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeListeners did not fail closed on a non-loopback admin listener")
	}
}

// Every jail JSON route is POST-only and /tools is GET-only: a wrong method
// 405s at the mux before any handler (and so before any audit line) runs.
// The admin mux follows the same pattern.
func TestRoutesRejectWrongMethod(t *testing.T) {
	b := New(testConfig(t))
	jail := b.JailHandler()
	admin := b.AdminHandler()
	cases := []struct {
		h      http.Handler
		method string
		path   string
	}{
		{jail, http.MethodGet, wire.PathWorkerStart},
		{jail, http.MethodGet, wire.PathWorkerList},
		{jail, http.MethodGet, wire.PathMsgSend},
		{jail, http.MethodGet, wire.PathMsgList},
		{jail, http.MethodGet, wire.PathDirectiveConsume},
		{jail, http.MethodGet, wire.PathDirectiveCheck},
		{jail, http.MethodGet, wire.PathDirectivePreview},
		{jail, http.MethodGet, wire.PathEnrol},
		{jail, http.MethodGet, wire.PathRenew},
		{jail, http.MethodGet, wire.PathRequest},
		{jail, http.MethodPost, wire.PathTools},
		{admin, http.MethodGet, wire.PathRegister},
		{admin, http.MethodPost, wire.PathEpoch},
		{admin, http.MethodGet, wire.PathBumpEpoch},
		{admin, http.MethodGet, wire.PathRevoke},
		{admin, http.MethodGet, wire.PathBootstrap},
		{admin, http.MethodGet, wire.PathWorkerTicket},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(tc.method, tc.path, bytes.NewReader([]byte(`{}`)))
		r.TLS = leafFor(t, b, "manager")
		w := httptest.NewRecorder()
		tc.h.ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s %s: status = %d, want 405", tc.method, tc.path, w.Code)
		}
	}
}

// TestEpochReportsTheInstanceID: /epoch carries the instance id for lever on
// the host, and stays a wire.EpochResponse for the tools that read only the
// epoch.
func TestEpochReportsTheInstanceID(t *testing.T) {
	cfg := testConfig(t)
	cfg.Version, cfg.ConfigHash, cfg.InstanceID = "v1", "h1", "0123456789abcdef0123456789abcdef"
	b := New(cfg)
	w := httptest.NewRecorder()
	b.AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, wire.PathEpoch, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	var got EpochAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.InstanceID != cfg.InstanceID || got.Version != "v1" || got.ConfigHash != "h1" {
		t.Fatalf("answer = %+v", got)
	}
	var tool wire.EpochResponse
	if err := json.Unmarshal(w.Body.Bytes(), &tool); err != nil || tool.Version != "v1" {
		t.Fatalf("a tool's decode = %+v, %v", tool, err)
	}
	// A broker with no id reports none, which callers treat as not theirs.
	cfg.InstanceID = ""
	w = httptest.NewRecorder()
	New(cfg).AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, wire.PathEpoch, nil))
	if strings.Contains(w.Body.String(), "instance_id") {
		t.Fatalf("empty id serialized: %s", w.Body.String())
	}
}

// The jail server carries the lapse wiring: ConnContext records each accept
// time, the handshake is bounded well below the lapse grace, and LapseGate
// fronts every route, the certless ones included.
func TestJailServerCarriesTheLapseGate(t *testing.T) {
	b := New(testConfig(t))
	reported := make(chan string, 1)
	srv := b.jailServer(nil, func(cn string) { reported <- cn })
	if srv.ConnContext == nil {
		t.Fatal("jail server has no ConnContext: lapses would be refused but never healed")
	}
	if srv.ReadHeaderTimeout <= 0 || srv.ReadHeaderTimeout > ca.LapseGrace/2 {
		t.Fatalf("jail handshake bound %v must be positive and well below the lapse grace %v", srv.ReadHeaderTimeout, ca.LapseGrace)
	}
	ctx := srv.ConnContext(context.Background(), nil)
	for _, path := range []string{wire.PathEnrol, wire.PathVersion, wire.PathRenew} {
		method := "POST"
		if path == wire.PathVersion {
			method = "GET"
		}
		r := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{
			Subject: pkix.Name{CommonName: "scratch"}, NotAfter: time.Now().Add(-time.Hour),
		}}}
		w := httptest.NewRecorder()
		srv.Handler.ServeHTTP(w, r)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s with a lapsed leaf: got %d, want 503 from the gate", path, w.Code)
		}
		select {
		case cn := <-reported:
			if cn != "scratch" {
				t.Fatalf("reported %q, want scratch", cn)
			}
		default:
			t.Fatalf("%s: the lapse was not reported", path)
		}
	}
}
