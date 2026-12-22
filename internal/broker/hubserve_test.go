package broker

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// hubWorld is a hub's broker (NewHub) over a fake central chat server and
// a fake admin socket, with two operators and a pinned peer instance.
type hubWorld struct {
	b               *Broker
	chat            *fakeChat
	admin           *fakeRoomsAdmin
	srv, self, peer string
}

func hubChat(t *testing.T, w *hubWorld) ChatConfig {
	return ChatConfig{Server: w.chat, Identity: testID, Central: true, RoomsAdmin: w.admin,
		RoomBookDir: filepath.Join(t.TempDir(), "rooms")}
}

func hubRoomsConfig(w *hubWorld) rooms.Config {
	return rooms.Config{NoManager: true, Operators: []string{opLogin, op2Login}, Handles: map[string]string{opLogin: "op"},
		SharedServer: w.srv, Pins: map[string]string{w.peer: peerFingerprint}}
}

func newHubWorld(t *testing.T) *hubWorld {
	t.Helper()
	testIdentity(t)
	w := &hubWorld{srv: newPeerIdentity(t).ID(), self: testID.ID(), peer: newPeerIdentity(t).ID(), chat: newFakeChat(t)}
	w.admin = newFakeRoomsAdmin(w.srv, w.chat)
	w.admin.names[w.self], w.admin.names[w.peer] = "hub", "acme"
	b, err := NewHub(HubConfig{Chat: hubChat(t, w), Rooms: hubRoomsConfig(w)})
	if err != nil {
		t.Fatal(err)
	}
	w.b = b
	t.Cleanup(func() {
		settle(b)
		close(b.sweepStop)
		b.sweepJob.Wait()
	})
	return w
}

// call serves one request; a stream (chat events) ends after a moment.
func (w *hubWorld) call(method, path, body string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	w.b.HubOperatorHandler().ServeHTTP(rec, req)
	return rec
}

func (w *hubWorld) post(t *testing.T, path string, v any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return w.call(http.MethodPost, path, string(raw))
}

// The hub's socket serves its thirteen routes and nothing else: no note,
// worker, agent, terminal, live, info or health route, no admin route, no
// /llm proxy and no capability or tool route.
func TestHubMuxAllowlist(t *testing.T) {
	w := newHubWorld(t)
	want := []string{
		"GET /operator/chat/rooms", "POST /operator/chat/send", "GET /operator/chat/history", "POST /operator/chat/read",
		"GET /operator/chat/events", "GET /operator/chat/dropped", "POST /operator/rooms/create", "POST /operator/rooms/add",
		"POST /operator/rooms/remove", "POST /operator/rooms/delete", "POST /operator/rooms/rename", "GET /operator/rooms/candidates",
		"GET /operator/rooms/instances",
	}
	if !slices.Equal(HubRoutes, want) {
		t.Fatalf("HubRoutes = %q", HubRoutes)
	}
	for _, route := range HubRoutes {
		method, path, _ := strings.Cut(route, " ")
		// An unknown login is refused by the handler, never by the mux.
		if rec := w.call(method, path+"?login=nobody@example.com", "{}"); rec.Code == http.StatusNotFound && rec.Header().Get(ReasonHeader) == "" {
			t.Errorf("%s: 404 from the mux", route)
		}
	}
	// Every route the instance's handlers register, read from their source
	// so a route added later is covered, and a few no handler has: all are
	// 404 (or 405 on a hub path) on the hub's socket.
	others := registeredRoutes(t)
	for _, route := range HubRoutes {
		if !slices.Contains(others["OperatorHandler"], route) {
			t.Errorf("hub route %s is not one of OperatorHandler's", route)
		}
	}
	var refused []string
	for _, h := range []string{"OperatorHandler", "JailHandler", "AdminHandler"} {
		for _, route := range others[h] {
			if !slices.Contains(HubRoutes, route) {
				refused = append(refused, route)
			}
		}
	}
	if len(refused) < 60 {
		t.Fatalf("only %d routes read from the handlers: %q", len(refused), refused)
	}
	refused = append(refused, "POST /llm/v1/messages", "POST /mcp/lever-capability/", "GET /a/route/added/later")
	for _, route := range refused {
		method, path, ok := strings.Cut(route, " ")
		if !ok {
			method, path = http.MethodGet, route
		}
		if strings.HasSuffix(path, "/") {
			path += "x"
		}
		if rec := w.call(method, path, "{}"); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d, want 404", route, rec.Code)
		}
	}
}

// registeredRoutes reads server.go and returns, by handler, the pattern of
// every mux.Handle and mux.HandleFunc in JailHandler, AdminHandler and
// OperatorHandler, with the broker's and wire's path constants put in and
// any other name (a loop's tool name) as "x".
func registeredRoutes(t *testing.T) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	consts := map[string]ast.Expr{} // "PathX" in broker, "wire.PathX" in wire
	var server *ast.File
	for _, pkg := range []struct{ dir, prefix string }{{".", ""}, {"../wire", "wire."}} {
		files, err := filepath.Glob(filepath.Join(pkg.dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			if pkg.prefix == "" && filepath.Base(name) == "server.go" {
				server = f
			}
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							consts[pkg.prefix+n.Name] = vs.Values[i]
						}
					}
				}
			}
		}
	}
	var eval func(e ast.Expr, pkg string) string
	eval = func(e ast.Expr, pkg string) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			v, err := strconv.Unquote(e.Value)
			if err != nil {
				t.Fatalf("pattern literal %s: %v", e.Value, err)
			}
			return v
		case *ast.ParenExpr:
			return eval(e.X, pkg)
		case *ast.BinaryExpr:
			return eval(e.X, pkg) + eval(e.Y, pkg)
		case *ast.Ident:
			if c, ok := consts[pkg+e.Name]; ok {
				return eval(c, pkg)
			}
			return "x"
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok {
				if c, ok := consts[x.Name+"."+e.Sel.Name]; ok {
					return eval(c, x.Name+".")
				}
			}
		}
		t.Fatalf("pattern expression %T at %s is not read", e, fset.Position(e.Pos()))
		return ""
	}
	out := map[string][]string{}
	for _, d := range server.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv == nil || !slices.Contains([]string{"JailHandler", "AdminHandler", "OperatorHandler"}, fd.Name.Name) {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "mux" {
				return true
			}
			out[fd.Name.Name] = append(out[fd.Name.Name], eval(call.Args[0], ""))
			return true
		})
	}
	if len(out) != 3 {
		t.Fatalf("server.go: handlers read: %v", slices.Collect(maps.Keys(out)))
	}
	return out
}

// No agent is known to a hub's broker, the empty name above all, and none
// can be put in a room or offered as a candidate.
func TestHubKnowsNoAgent(t *testing.T) {
	w := newHubWorld(t)
	for _, name := range []string{"", "assistant", "manager"} {
		if _, _, _, ok := w.b.identity(name); ok {
			t.Errorf("identity(%q) is known", name)
		}
		if _, ok := w.b.party(name); ok {
			t.Errorf("party(%q) is known", name)
		}
		if _, word := w.b.bookMember(rooms.Agent(name)); word != ReasonRoomBadMember {
			t.Errorf("bookMember(%q) = %q", name, word)
		}
	}
	if k := w.b.ledgerKind(rooms.Agent(""), ""); k == "manager" {
		t.Errorf("ledgerKind of an empty agent = %q", k)
	}
	rec := w.call(http.MethodGet, PathOperatorRoomsCands+"?login="+opLogin, "")
	var out RoomCandidatesResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("candidates: %d %s", rec.Code, rec.Body)
	}
	if len(out.Agents) != 0 || len(out.People) != 2 {
		t.Fatalf("candidates %+v", out)
	}
	for _, agents := range [][]string{{""}, {"assistant"}} {
		rec := w.post(t, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "local", Agents: agents})
		if rec.Code == http.StatusCreated {
			t.Errorf("a room with agent %q was made", agents)
		}
	}
}

// A hub makes a shared page room on the server (itself with no agents, the
// peer with its agents), a person's post in it is signed with the hub's
// key, and a delete removes the server's room.
func TestHubSharedRoom(t *testing.T) {
	w := newHubWorld(t)
	rec := w.post(t, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "launch", People: []string{op2Login},
		Shared: []RoomInstance{{Instance: w.peer, Agents: []string{"planner"}}}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var cr ChatRoom
	if err := json.Unmarshal(rec.Body.Bytes(), &cr); err != nil {
		t.Fatal(err)
	}
	w.admin.mu.Lock()
	ms := w.admin.rooms[cr.ID].members
	w.admin.mu.Unlock()
	if len(ms) != 2 || ms[0].Instance != w.self || len(ms[0].Agents) != 0 || ms[1].Instance != w.peer {
		t.Fatalf("server members %+v", ms)
	}
	key, ok := w.b.roomKey(cr.ID, w.b.rooms.AllRooms())
	if !ok {
		t.Fatalf("no room %s", cr.ID)
	}
	if _, err := w.b.sharedDirectory(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, ref := w.b.postRoom(context.Background(), rooms.User(opLogin), key, "ship it", "k1", postOpts{wholeRoom: true})
	settle(w.b)
	if ref != nil {
		t.Fatalf("post refused: %+v", ref)
	}
	var m msgstore.Message
	for _, got := range w.chat.all(t, cr.ID) {
		if got.ID == res.Msg.ID {
			m = got
		}
	}
	pl := "agent:" + ids.Agent(w.peer, "planner")
	if m.ID == "" || m.From != "user:"+ids.Person(w.self, opLogin) || !slices.Equal(m.To, []string{pl}) {
		t.Fatalf("stored %+v", m)
	}
	if !identity.VerifyMessage(testID.PublicKey(), identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
		t.Fatal("the hub did not sign it")
	}
	if rec := w.post(t, PathOperatorRoomsDelete, RoomDeleteRequest{Login: opLogin, Room: cr.ID}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if w.admin.has(cr.ID) {
		t.Fatal("the server's room was not deleted")
	}
}

// NewHub and ServeHub refuse a hub with chat off, so lever hub serve exits
// non-zero; NewHub refuses a rooms table with a manager.
func TestHubChatOffIsAnError(t *testing.T) {
	testIdentity(t)
	w := &hubWorld{srv: newPeerIdentity(t).ID(), self: testID.ID(), peer: newPeerIdentity(t).ID(), chat: newFakeChat(t)}
	for name, tc := range map[string]struct {
		edit func(*HubConfig)
		want string
	}{
		"no server":   {func(c *HubConfig) { c.Chat.Server = nil }, "chat is off"},
		"no identity": {func(c *HubConfig) { c.Chat.Identity = nil }, "chat is off"},
		"local chat":  {func(c *HubConfig) { c.Chat.Central = false }, "central chat server"},
		"a manager":   {func(c *HubConfig) { c.Rooms.NoManager, c.Rooms.Manager = false, "assistant" }, "not a hub's"},
		"manager too": {func(c *HubConfig) { c.Rooms.Manager = "assistant" }, "not a hub's"},
	} {
		c := HubConfig{Chat: hubChat(t, w), Rooms: hubRoomsConfig(w)}
		tc.edit(&c)
		if b, err := NewHub(c); err == nil || b != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
	}
	// A hub broker whose chat went off is refused by ServeHub too.
	hw := newHubWorld(t)
	hw.b.chat = nil
	if err := hw.b.ServeHub(context.Background(), unixListener(t)); err == nil || !strings.Contains(err.Error(), "chat is off") {
		t.Fatalf("ServeHub with chat off: %v", err)
	}
}

func unixListener(t *testing.T) net.Listener {
	t.Helper()
	dir, err := os.MkdirTemp("", "hub")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "operator.sock"))
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// ServeHub serves the hub's routes on a unix socket until its context ends;
// it refuses a TCP listener and a broker that is not a hub's, and
// ServeListeners refuses a hub's broker.
func TestServeHub(t *testing.T) {
	w := newHubWorld(t)
	ln := unixListener(t)
	sock := ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.b.ServeHub(ctx, ln) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 5 * time.Second}
	get := func(path string) int {
		resp, err := client.Get("http://hub" + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := get(PathOperatorRoomsCands + "?login=" + opLogin); code != http.StatusOK {
		t.Fatalf("candidates over the socket: %d", code)
	}
	if code := get(PathOperatorHealth); code != http.StatusNotFound {
		t.Fatalf("health over the socket: %d", code)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHub: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ServeHub did not stop")
	}

	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.b.ServeHub(context.Background(), tcp); err == nil || !strings.Contains(err.Error(), "unix socket") {
		t.Fatalf("ServeHub on TCP: %v", err)
	}
	// An ordinary broker is not served as a hub.
	f := chatBroker(t)
	if err := f.b.ServeHub(context.Background(), unixListener(t)); err == nil || !strings.Contains(err.Error(), "only a hub's broker") {
		t.Fatalf("ServeHub of an instance's broker: %v", err)
	}
	// And a hub's broker has no jail or admin listener.
	jl, _ := net.Listen("tcp", "127.0.0.1:0")
	al, _ := net.Listen("tcp", "127.0.0.1:0")
	if err := w.b.ServeListeners(context.Background(), jl, al, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "ServeHub") {
		t.Fatalf("ServeListeners of a hub: %v", err)
	}
}

// The hub's socket closes a connection from another user before a byte is
// read: every route takes the login from the request.
func TestServeHubRefusesAnotherUser(t *testing.T) {
	w := newHubWorld(t)
	hubPeerUID = func(*net.UnixConn) (int, error) { return os.Geteuid() + 1, nil }
	t.Cleanup(func() { hubPeerUID = chatserver.PeerUID })
	ln := unixListener(t)
	sock := ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.b.ServeHub(ctx, ln) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}, Timeout: 5 * time.Second}
	if resp, err := client.Get("http://hub" + PathOperatorRoomsCands + "?login=" + opLogin); err == nil {
		resp.Body.Close()
		t.Errorf("another user's request answered %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A hub puts in a room only the instances chat.instances pins.
func TestHubRefusesAnUnpinnedInstance(t *testing.T) {
	w := newHubWorld(t)
	other := newPeerIdentity(t).ID()
	w.admin.names[other] = "other"
	rec := w.post(t, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "launch",
		Shared: []RoomInstance{{Instance: other, Agents: []string{"planner"}}}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "pins") {
		t.Fatalf("create with an unpinned instance: %d %s", rec.Code, rec.Body)
	}
	w.admin.mu.Lock()
	n := len(w.admin.rooms)
	w.admin.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d rooms made on the server", n)
	}
}
