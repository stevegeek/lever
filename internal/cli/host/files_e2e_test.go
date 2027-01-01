package host

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// filesRT is a runtime whose agents all run; it keeps what each is sent.
type filesRT struct {
	broker.WorkerRuntime // nil: the test starts and stops nothing
	agents               []agentrt.Agent

	mu   sync.Mutex
	sent map[string][]string
}

func (r *filesRT) List(context.Context, string) ([]agentrt.Agent, error) { return r.agents, nil }

func (r *filesRT) Message(_ context.Context, o agentrt.MsgOpts) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	to := strings.TrimPrefix(o.To, "agent:")
	r.sent[to] = append(r.sent[to], o.Body)
	return nil
}

func (r *filesRT) sentTo(agent string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.sent[agent]...)
}

// looseDir is a directory a broker's loops may still write in when the test
// ends, which t.TempDir would report.
func looseDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s", what)
		}
	}
}

// filesChatServer runs the chat server for the hub, over its socket, and
// for the instance far, over TCP.
func filesChatServer(t *testing.T, hub, far *identity.Identity) (hc, fc *chatclient.Client) {
	t.Helper()
	d := looseDir(t)
	sock, err := chatserver.BindSocket(filepath.Join(d, "chat.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key, err := identity.NewServerKey()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := chatserver.New(chatserver.Config{Server: key, Local: hub.ID(), SupervisorKey: hub.PublicKey(),
		Store: filepath.Join(d, "store"), Pins: []identity.Pin{far.Pin()}}, chatserver.Listeners{Unix: sock.Listener(), TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if hc, err = chatclient.NewUnix(sock.Path(), key.Pin(), hub); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hc.Close)
	if fc, err = chatclient.NewCentral("https://"+tcp.Addr().String(), key.Pin(), far); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fc.Close)
	return hc, fc
}

// Files between an operator on a hub's page and the agents of another
// instance: two brokers, each with its own loops, one chat server, and the
// hub's page API in front of the hub's broker.
func TestFilesBetweenAHubsPageAndAnotherInstance(t *testing.T) {
	const boss = "boss@example.com"
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := writeNoJailHub(t, "  files:\n    enabled: true\n    extensions: [png, csv, html, json]\n")
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	st := state.ForConfig(dir)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	hub, far := newTestIdentityIn(t, st.Dir), newTestIdentity(t)
	hubChat, farChat := filesChatServer(t, hub, far)

	// The hub's broker on its socket. What the other instance offers is on
	// file from an earlier run, so the test need not wait for its next offer.
	recs := looseDir(t)
	offers, _ := json.Marshal(map[string]any{far.ID(): map[string]any{"at": time.Now().UTC(), "offer": chatserver.Offer{
		Agents: []chatserver.AgentOffer{{Name: "open", State: chatserver.AgentIdle}, {Name: "shut", State: chatserver.AgentIdle}}}}})
	if err := os.WriteFile(filepath.Join(recs, "offers.json"), offers, 0o600); err != nil {
		t.Fatal(err)
	}
	hb, err := broker.NewHub(broker.HubConfig{
		Chat: broker.ChatConfig{Server: hubChat, Identity: hub, Central: true, Records: &broker.ChatRecords{
			Dir: recs, Server: hubChat, Pins: []identity.Pin{far.Pin()}, PinNames: map[string]string{far.ID(): "far"}}},
		Rooms: rooms.Config{NoManager: true, Operators: []string{boss}, Handles: map[string]string{boss: "boss"}},
		Files: brokerctl.Files(app), Log: quiet,
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() { _ = hb.ServeHub(ctx, ln); close(served) }()
	t.Cleanup(func() { cancel(); <-served })
	if err := st.SaveRemoteGrants(remoteGrants(app)); err != nil {
		t.Fatal(err)
	}
	page := remoteproxy.NewHandler(hubRemoteConfig(app, st, nil, nil))
	call := func(method, path, ctype string, body io.Reader, hdr ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, body)
		r.Host = "hub.example.com"
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		r.Header.Set("Tailscale-User-Login", boss)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if ctype != "" {
			r.Header.Set("Content-Type", ctype)
			r.Header.Set("Origin", "https://hub.example.com")
		}
		w := httptest.NewRecorder()
		page.ServeHTTP(w, r)
		return w
	}
	post := func(path string, body, out any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		w := call("POST", path, "application/json", bytes.NewReader(raw))
		if w.Code/100 != 2 || out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	var room remoteproxy.AdminRoom
	post("/lever/api/rooms", remoteproxy.RoomCreate{Name: "joint", Shared: []remoteproxy.RoomInstance{
		{Instance: far.ID(), Agents: []string{"open", "shut"}}}}, &room)
	base := "/lever/api/rooms/" + room.ID

	// The other instance: it takes no .json, and its agent shut has closed
	// egress.
	tree, state := looseDir(t), looseDir(t)
	rt := &filesRT{sent: map[string][]string{}, agents: []agentrt.Agent{{Slug: "boss", Phase: agentrt.PhaseRunning},
		{Slug: "open", Phase: agentrt.PhaseRunning}, {Slug: "shut", Phase: agentrt.PhaseRunning}}}
	fb := broker.New(broker.Config{
		Identity: broker.IdentityConfig{ManagerIdentity: "manager", ManagerSlug: "boss", Registry: registry.New()},
		Dispatch: broker.DispatchConfig{Runtime: rt, InstanceProject: "p", Tree: tree,
			Workers: []broker.WorkerSpec{{Name: "open", Image: "i", WorkspaceSubdir: "w/open"}, {Name: "shut", Image: "i", WorkspaceSubdir: "w/shut", EgressClosed: true}},
			Rooms:   rooms.Config{Manager: "boss", Workers: []string{"open", "shut"}}},
		Chat: broker.ChatConfig{Server: farChat, Identity: far, Central: true, UsedPath: filepath.Join(state, "used"),
			SentLedgerDir: filepath.Join(state, "sent"), OperatorSeenPath: filepath.Join(state, "seen"),
			Records: &broker.ChatRecords{Dir: filepath.Join(state, "recs"), Server: farChat,
				Fingerprints: map[string]string{hub.ID(): identity.Fingerprint(hub.ID(), hub.PublicKey())},
				PinNames:     map[string]string{hub.ID(): "relay"},
				Joins:        map[string]broker.JoinPolicy{hub.ID(): {Agents: []string{"open", "shut"}, Operators: []string{boss}, MaxRooms: 4}}}},
		Files: broker.FilesConfig{Enabled: true, Tree: tree, MaxBytes: 1 << 20, Extensions: []string{"png", "csv", "html"},
			Workspaces: map[string]string{"open": "w/open", "shut": "w/shut"}},
		Log: quiet,
	})
	for _, d := range []string{"w/open", "w/shut"} {
		if err := os.MkdirAll(filepath.Join(tree, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fb.Start()
	asAgent := func(cn, path string, req, out any) {
		t.Helper()
		raw, _ := json.Marshal(req)
		r := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		r.TLS = &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{Subject: pkix.Name{CommonName: cn}, NotAfter: time.Now().Add(time.Hour)}}}
		w := httptest.NewRecorder()
		fb.JailHandler().ServeHTTP(w, r)
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}

	// Nothing from before it joined reaches an agent.
	waitUntil(t, "joined room", func() bool {
		var rs json.RawMessage
		asAgent("open", wire.PathChatRooms, struct{}{}, &rs)
		return strings.Contains(string(rs), room.ID)
	})

	// The operator sends an image, and a file the other instance refuses.
	upload := func(name, content string) string {
		t.Helper()
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		part, _ := mw.CreateFormFile("file", name)
		_, _ = io.WriteString(part, content)
		_ = mw.Close()
		w := call("POST", base+"/files", mw.FormDataContentType(), &b, "X-Lever-Upload", "1")
		var up struct{ ID string }
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &up) != nil {
			t.Fatalf("upload: %d %s", w.Code, w.Body)
		}
		return up.ID
	}
	png := "\x89PNG\r\n\x1a\nrest"
	post(base+"/messages", map[string]any{"text": "@open look at this", "key": strings.Repeat("a", 32),
		"files": []string{upload("shot.png", png), upload("data.json", "{}")}}, nil)
	waitUntil(t, "message for the agent", func() bool { return len(rt.sentTo("open")) > 0 })
	body := rt.sentTo("open")[0]
	if !strings.Contains(body, "look at this") || !strings.Contains(body, `"data.json" (2 bytes) was not received: `) {
		t.Fatalf("%q", body)
	}
	ref := regexp.MustCompile(` ref=([0-9a-f]{32})\n`).FindStringSubmatch(body)
	if ref == nil {
		t.Fatalf("no ref in %q", body)
	}
	var v wire.MessageVerifyResponse
	asAgent("open", wire.PathMessageVerify, wire.MessageVerifyRequest{Ref: ref[1]}, &v)
	if len(v.Messages) != 1 || len(v.Messages[0].Files) != 2 {
		t.Fatalf("%+v", v)
	}
	img, refused := v.Messages[0].Files[0], v.Messages[0].Files[1]
	sum := sha256.Sum256([]byte(png))
	have, err := os.ReadFile(filepath.Join(tree, "w/open", strings.TrimPrefix(img.Path, "/workspace/")))
	if err != nil || string(have) != png || img.SHA256 != hex.EncodeToString(sum[:]) || refused.Path != "" || refused.Refused == "" {
		t.Fatalf("%q %v %+v %+v", have, err, img, refused)
	}

	// Both agents answer with files.
	html := "<!doctype html><title>t</title><p>done"
	for name, content := range map[string]string{"w/open/r.csv": "a,b", "w/open/p.html": html, "w/shut/p.html": html} {
		if err := os.WriteFile(filepath.Join(tree, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct {
		cn    string
		files []string
	}{{"open", []string{"r.csv", "p.html"}}, {"shut", []string{"p.html"}}} {
		var r wire.ChatSendResponse
		asAgent(s.cn, wire.PathChatSend, wire.ChatSendRequest{Room: room.ID, Text: "done", Files: s.files}, &r)
		if !r.OK {
			t.Fatalf("%s: %+v", s.cn, r)
		}
	}
	var h struct{ Messages []remoteproxy.ChatMessage }
	w := call("GET", base+"/messages", "", nil)
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &h) != nil || len(h.Messages) != 3 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	open, shut := h.Messages[1], h.Messages[2]
	if len(open.Files) != 2 || open.PreviewsOff || !open.Files[0].Preview || open.Files[1].Kind != "page" || !open.Files[1].Preview {
		t.Fatalf("%+v", open)
	}
	if len(shut.Files) != 1 || !shut.PreviewsOff || shut.Files[0].Preview {
		t.Fatalf("a closed agent's file has a preview: %+v", shut)
	}
	iframe := []string{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe"}
	frame := "/lever/view/" + room.ID + "/"
	for _, x := range []struct {
		path string
		hdr  []string
		code int
		body string
	}{
		{base + "/messages/" + open.ID + "/files/0", nil, 200, "a,b"},
		{base + "/messages/" + open.ID + "/files/0/view", nil, 200, "a,b"},
		{base + "/messages/" + open.ID + "/files/1", nil, 200, html},
		{base + "/messages/" + h.Messages[0].ID + "/files/0/view", nil, 200, png},
		{frame + open.ID + "/1", iframe, 200, html},
		{frame + open.ID + "/1", []string{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, 403, ""},
		{base + "/messages/" + shut.ID + "/files/0", nil, 200, html},
		{base + "/messages/" + shut.ID + "/files/0/view", nil, 403, ""},
		{frame + shut.ID + "/0", iframe, 403, ""},
	} {
		w := call("GET", x.path, "", nil, x.hdr...)
		if w.Code != x.code || x.code == 200 && w.Body.String() != x.body {
			t.Errorf("%s %v: %d %q", x.path, x.hdr, w.Code, w.Body)
		}
		if x.code != 200 && strings.Contains(w.Body.String(), html) {
			t.Errorf("%s: the refusal holds the file", x.path)
		}
	}
}
