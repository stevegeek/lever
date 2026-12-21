package chatserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
)

type webFix struct {
	srv   *Server
	base  string
	host  string
	token string
	dir   string
	a, b  *identity.Identity
}

func startWeb(t *testing.T) *webFix {
	t.Helper()
	self, a, b := newIdentity(t), newIdentity(t), newIdentity(t)
	dir := t.TempDir()
	srv, err := Listen(Config{StateDir: dir, Listen: "127.0.0.1:0", Server: self, Pins: []identity.Pin{a.Pin(), b.Pin()},
		Requests: true, AdminListen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	tok, err := ReadAdminToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	host := srv.AdminWebAddr().String()
	return &webFix{srv: srv, base: "http://" + host, host: host, token: tok, dir: dir, a: a, b: b}
}

func (w *webFix) req(t *testing.T, method, path string, body any, mod func(*http.Request)) (int, http.Header, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	r, _ := http.NewRequest(method, w.base+path, rd)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if mod != nil {
		mod(r)
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

func (w *webFix) auth(r *http.Request) { r.Header.Set("Authorization", "Bearer "+w.token) }

func TestAdminWebPageAndToken(t *testing.T) {
	w := startWeb(t)
	// The page and its script are served without a token, with a strict policy.
	for _, p := range []string{"/", "/app.js", "/app.css"} {
		code, h, b := w.req(t, "GET", p, nil, nil)
		if code != 200 || len(b) == 0 || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %d %v", p, code, h)
		}
	}
	// The page script never writes markup.
	_, _, js := w.req(t, "GET", "/app.js", nil, nil)
	for _, bad := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "new Function"} {
		if strings.Contains(string(js), bad) {
			t.Errorf("app.js uses %s", bad)
		}
	}
	if code, _, _ := w.req(t, "POST", "/", nil, nil); code != 405 {
		t.Errorf("POST /: %d", code)
	}
	// The API needs the token: none, a wrong one, another scheme.
	for name, mod := range map[string]func(*http.Request){
		"none":  nil,
		"wrong": func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.Repeat("0", 64)) },
		"basic": func(r *http.Request) { r.Header.Set("Authorization", "Basic "+w.token) },
		"query": func(r *http.Request) { r.URL.RawQuery = "token=" + w.token },
	} {
		if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, mod); code != 401 {
			t.Errorf("%s: %d", name, code)
		}
	}
	var st AdminState
	code, _, b := w.req(t, "GET", "/admin/v1/state", nil, w.auth)
	if code != 200 || json.Unmarshal(b, &st) != nil || len(st.Members) != 2 || len(st.Activity) != 2 || st.AdminWeb != w.host {
		t.Fatalf("state: %d %s", code, b)
	}
	// A page of another site, or another name for this host, is refused.
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, func(r *http.Request) { w.auth(r); r.Header.Set("Origin", "http://evil.example") }); code != 403 {
		t.Errorf("another origin: %d", code)
	}
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, func(r *http.Request) { w.auth(r); r.Host = "evil.example:80" }); code != 403 {
		t.Errorf("another host: %d", code)
	}
	if code, _, _ := w.req(t, "GET", "/", nil, func(r *http.Request) { r.Host = "rebind.example:80" }); code != 403 {
		t.Errorf("the page under another host: %d", code)
	}
	// The token file is private, and a restart keeps the token.
	fi, err := os.Stat(AdminTokenPath(w.dir))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file: %v %v", fi, err)
	}
	if again, err := ensureAdminToken(w.dir); err != nil || again != w.token {
		t.Fatalf("a restart changed the token: %v", err)
	}
}

func TestAdminWebActsAndRateLimits(t *testing.T) {
	w := startWeb(t)
	code, _, b := w.req(t, "POST", "/admin/v1/rooms/create", AdminRoomAction{Name: "ops"}, w.auth)
	var made AdminRoomCreated
	if code != 200 || json.Unmarshal(b, &made) != nil || made.Room.ID == "" {
		t.Fatalf("create: %d %s", code, b)
	}
	if code, _, b := w.req(t, "POST", "/admin/v1/rooms/member", AdminRoomAction{Room: made.Room.ID, Instance: w.a.ID(), Agents: []string{"planner"}}, w.auth); code != 200 {
		t.Fatalf("member: %d %s", code, b)
	}
	// The operator reads the room's messages: post one as the member.
	planner := agentOf(w.a, "planner")
	m := msgstore.Message{ID: msgID(w.a.ID(), 1), Room: made.Room.ID, From: planner, Kind: msgstore.KindMsg, Text: "hello <b>there</b>", Time: t0}
	m.Sig = w.a.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Text: m.Text})
	if r := do(t, w.srv, &Caller{Instance: w.a.ID(), Key: w.a.PublicKey()}, "POST", postPath(made.Room.ID), m); r.code != 200 {
		t.Fatalf("post: %d %s", r.code, r.body)
	}
	var pg Page
	code, _, b = w.req(t, "GET", "/admin/v1/rooms/messages?room="+made.Room.ID+"&limit=10", nil, w.auth)
	if code != 200 || json.Unmarshal(b, &pg) != nil || len(pg.Messages) != 1 || pg.Messages[0].Text != "hello <b>there</b>" {
		t.Fatalf("messages: %d %s", code, b)
	}
	for _, bad := range []string{"/admin/v1/rooms/messages?room=nope", "/admin/v1/rooms/messages?room=" + made.Room.ID + "&x=1",
		"/admin/v1/rooms/messages?room=" + w.srv.serverID + ".r00000000000000000000000000000000"} {
		if code, _, _ := w.req(t, "GET", bad, nil, w.auth); code == 200 {
			t.Errorf("%s answered", bad)
		}
	}
	// Requests with no token count for nothing, so another site cannot lock
	// the operator out; wrong tokens are counted and refused past the limit,
	// and the right token always passes.
	for i := 0; i < 3*maxTokenFails; i++ {
		w.req(t, "GET", "/admin/v1/state", nil, nil)
	}
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, w.auth); code != 200 {
		t.Fatalf("after requests with no token: %d", code)
	}
	var last int
	for i := 0; i < maxTokenFails+2; i++ {
		last, _, _ = w.req(t, "GET", "/admin/v1/state", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") })
	}
	if last != 429 {
		t.Fatalf("wrong tokens past the limit: %d", last)
	}
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, w.auth); code != 200 {
		t.Fatalf("the right token during a lockout: %d", code)
	}
}

func TestAdminWebIsLoopbackOnly(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:7444", "192.0.2.1:7444", "localhost:7444", ":7444", "127.0.0.1", "[::]:7444"} {
		if err := loopbackAddr(addr); err == nil {
			t.Errorf("%s was accepted", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:7444", "[::1]:7444", "127.0.0.2:0"} {
		if err := loopbackAddr(addr); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	self := newIdentity(t)
	if _, err := Listen(Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: self, Requests: true, AdminListen: "0.0.0.0:0"}); err == nil {
		t.Fatal("a non-loopback admin listener started")
	}
}

func TestAdminWebHostOriginVariantsAndTokenFile(t *testing.T) {
	w := startWeb(t)
	for name, mod := range map[string]func(*http.Request){
		"origin null":  func(r *http.Request) { w.auth(r); r.Header.Set("Origin", "null") },
		"https origin": func(r *http.Request) { w.auth(r); r.Header.Set("Origin", "https://"+w.host) },
		"host dot":     func(r *http.Request) { w.auth(r); r.Host = "127.0.0.1.:" + w.host[strings.LastIndex(w.host, ":")+1:] },
		"host no port": func(r *http.Request) { w.auth(r); r.Host = "127.0.0.1" },
		"host upper":   func(r *http.Request) { w.auth(r); r.Host = "LOCALHOST:" + w.host[strings.LastIndex(w.host, ":")+1:] },
	} {
		if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, mod); code != 403 {
			t.Errorf("%s: %d", name, code)
		}
	}
	// The same origin and the name localhost are fine.
	port := w.host[strings.LastIndex(w.host, ":")+1:]
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, func(r *http.Request) { w.auth(r); r.Header.Set("Origin", "http://"+w.host) }); code != 200 {
		t.Errorf("own origin: %d", code)
	}
	if code, _, _ := w.req(t, "GET", "/admin/v1/state", nil, func(r *http.Request) { w.auth(r); r.Host = "localhost:" + port }); code != 200 {
		t.Errorf("localhost: %d", code)
	}
	// A token file another user could read is not trusted.
	dir := t.TempDir()
	if _, err := ensureAdminToken(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(AdminTokenPath(dir), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureAdminToken(dir); err == nil {
		t.Fatal("a group-readable token file was used")
	}
	if err := os.WriteFile(AdminTokenPath(dir), []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAdminToken(dir); err == nil {
		t.Fatal("a short token was accepted")
	}
}
