package host

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

const chatTestInstance = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"

func TestChatServeFlags(t *testing.T) {
	wantSubcommands(t, "chat", "serve", "card")
	good := chatServeOpts{local: true, state: "/s/chat", socket: "/s/chat.sock", instance: chatTestInstance}
	if err := good.check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*chatServeOpts){
		"not local":       func(o *chatServeOpts) { o.local = false },
		"no state":        func(o *chatServeOpts) { o.state = "" },
		"relative state":  func(o *chatServeOpts) { o.state = "chat" },
		"no socket":       func(o *chatServeOpts) { o.socket = "" },
		"relative socket": func(o *chatServeOpts) { o.socket = "chat.sock" },
		"bad instance":    func(o *chatServeOpts) { o.instance = strings.ToUpper(chatTestInstance) },
	} {
		o := good
		change(&o)
		if err := o.check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := (chatServeOpts{config: "/s/chat-server.yaml"}).check(); err != nil {
		t.Fatalf("--config: %v", err)
	}
	if err := (chatServeOpts{config: "/s/chat-server.yaml", local: true}).check(); err == nil {
		t.Fatal("--config with --local accepted")
	}
	c := newChatServeCmd()
	c.SetArgs([]string{"--state", "/s/chat", "--socket", "/s/chat.sock", "--instance", chatTestInstance})
	c.SetOut(io.Discard)
	c.SetErr(io.Discard)
	if err := c.Execute(); err == nil || !strings.Contains(err.Error(), "--local") {
		t.Fatalf("serve without --local = %v", err)
	}
}

// TestChatServeStopsOnStdinClose: the local server answers until its
// standard input closes, then stops and removes its socket.
func TestChatServeStopsOnStdinClose(t *testing.T) {
	d, err := os.MkdirTemp("", "chat")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	o := chatServeOpts{local: true, state: filepath.Join(d, "chat"), socket: filepath.Join(d, "chat.sock"), instance: chatTestInstance}
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- runChatServe(context.Background(), r, o) }()
	c := chatclient.NewLocal(o.socket)
	defer c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h, err := c.Hello(context.Background())
		if err == nil {
			if h.Caller != chatTestInstance {
				t.Fatalf("caller = %q", h.Caller)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server outlived its standard input")
	}
	if _, err := os.Lstat(o.socket); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

// TestCentralChatServe: chat-server.yaml makes a central server with the
// server's own identity (made once, kept), the pinned instances and their
// quotas, and the card command prints the same card the server serves.
func TestCentralChatServe(t *testing.T) {
	dir := t.TempDir()
	inst := newHostIdentity(t)
	card := inst.Card(identity.KindInstance, "home-lab", "")
	if err := os.WriteFile(filepath.Join(dir, "home.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "chat-server.yaml")
	body := "listen: 127.0.0.1:17443\nstate: " + stateDir + "\nname: relay\ninstances:\n  - card: home.card.json\n    fingerprint: \"" +
		card.Fingerprint() + "\"\n    quota: {posts: 5}\nshared: {store_mib: 3}\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, release, err := centralChatServer(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := centralChatServer(cfgPath); err == nil {
		t.Fatal("a second server on the same state directory")
	}
	q := cfg.Quotas[inst.ID()]
	if len(cfg.Pins) != 1 || !cfg.Pins[0].Equal(inst.Pin()) || q.Posts != 5 || q.Conns != chatserver.DefaultQuota.Conns ||
		cfg.SharedStore != 3<<20 {
		t.Fatalf("config %+v", cfg)
	}
	fp := cfg.Server.Fingerprint()
	// The card prints while the server holds the identity lock.
	defer release()
	var out, errOut strings.Builder
	c := newChatCardCmd()
	c.SetArgs([]string{"--config", cfgPath})
	c.SetOut(&out)
	c.SetErr(&errOut)
	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}
	got, err := identity.ParseCard([]byte(strings.TrimSpace(out.String())))
	if err != nil || got.Kind != identity.KindServer || got.Fingerprint() != fp || got.Name != "relay" ||
		!strings.Contains(errOut.String(), fp) {
		t.Fatalf("card %+v %v %q", got, err, errOut.String())
	}
}

func newHostIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	dir := t.TempDir()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// `lever chat admin` lists and answers the requests of a running central
// server over its admin socket; the printer cleans hostile text.
func TestChatAdminCommands(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "chat-server.yaml")
	if err := os.WriteFile(cfgPath, []byte("listen: 127.0.0.1:17446\nstate: "+stateDir+"\nname: relay\nrequests: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		c := newChatAdminCmd()
		c.SetArgs(append(args, "--config", cfgPath))
		c.SetOut(&out)
		c.SetErr(&out)
		err := c.Execute()
		return out.String(), err
	}
	if _, err := run("list"); err == nil {
		t.Fatal("list answered with no server running")
	}
	cfg, release, err := centralChatServer(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = release
	cfg.Listen = "127.0.0.1:0"
	srv, err := chatserver.Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	defer func() { stop(); <-done }()

	inst := newHostIdentity(t)
	card := inst.Card(identity.KindInstance, "home lab", "the first")
	client, err := chatclient.NewCentral("https://"+srv.Addr().String(), cfg.Server.Pin(), inst)
	if err != nil {
		t.Skipf("no central client constructor: %v", err)
	}
	if _, err := client.Connect(context.Background(), card.Marshal()); err != nil {
		t.Fatal(err)
	}
	out, err := run("list")
	if err != nil || !strings.Contains(out, card.ID) || !strings.Contains(out, card.Fingerprint()) {
		t.Fatalf("list: %v\n%q", err, out)
	}
	if _, err := run("approve", card.ID, "0000"); err == nil {
		t.Fatal("approved with a wrong fingerprint")
	}
	if out, err := run("approve", card.ID, card.Fingerprint()); err != nil || !strings.Contains(out, "approved") {
		t.Fatalf("approve: %v %q", err, out)
	}
	if out, _ := run("list"); !strings.Contains(out, "no requests waiting") || !strings.Contains(out, "1 instance(s) served") {
		t.Fatalf("after approval: %q", out)
	}
	out, err = run("room", "create", "ops")
	if err != nil || !strings.Contains(out, "created room") {
		t.Fatalf("room create: %v %q", err, out)
	}
	roomID := strings.Fields(out)[2]
	if out, err := run("room", "add", roomID, card.ID, "planner", "coder"); err != nil || !strings.Contains(out, "set") {
		t.Fatalf("room add: %v %q", err, out)
	}
	if out, _ := run("list"); !strings.Contains(out, "1 shared room(s)") || !strings.Contains(out, "planner, coder") {
		t.Fatalf("list shows the room: %q", out)
	}
	if _, err := run("room", "remove", roomID, card.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := run("room", "delete", roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := run("revoke", card.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPrintAdminStateCleansText(t *testing.T) {
	var out strings.Builder
	printAdminState(&out, chatserver.AdminState{
		Pending: []chatserver.AdminPending{{ID: "i", Name: "evil\x1b[31mname", Description: "bell\x07", Addr: "a", Fingerprint: "f"}},
		Members: []chatserver.AdminMember{{ID: "m", Name: "n\x1b[2J"}},
	})
	if strings.ContainsAny(out.String(), "\x1b\x07") {
		t.Fatalf("control bytes reached the terminal: %q", out.String())
	}
}

// The list shows a request's fingerprint to compare, but its approve line
// never carries it: the operator types the one sent by another channel.
func TestPrintAdminStateApproveLineHasNoFingerprint(t *testing.T) {
	var out strings.Builder
	fp := "SHA256:abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	printAdminState(&out, chatserver.AdminState{Pending: []chatserver.AdminPending{{ID: "req1", Name: "n", Addr: "a", Fingerprint: fp}}})
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "approve") && strings.Contains(line, fp) {
			t.Fatalf("approve line carries the request's fingerprint: %q", line)
		}
	}
	if !strings.Contains(out.String(), "approve req1 \"<the fingerprint its operator sent you>\"") || !strings.Contains(out.String(), "fingerprint "+fp) {
		t.Fatalf("list: %q", out.String())
	}
}

func TestChatAdminWebPrintsTheLink(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "chat-server.yaml")
	body := "listen: 127.0.0.1:17449\nstate: " + stateDir + "\nrequests: true\n"
	run := func() (string, error) {
		var out strings.Builder
		c := newChatAdminCmd()
		c.SetArgs([]string{"web", "--config", cfgPath})
		c.SetOut(&out)
		c.SetErr(&out)
		err := c.Execute()
		return out.String(), err
	}
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); err == nil {
		t.Fatal("web without admin_listen")
	}
	if err := os.WriteFile(cfgPath, []byte(body+"admin_listen: 127.0.0.1:17450\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(); err == nil {
		t.Fatal("web before the server made a token")
	}
	cfg, release, err := centralChatServer(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = release
	cfg.Listen = "127.0.0.1:0"
	srv, err := chatserver.Listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	out, err := run()
	tok, _ := chatserver.ReadAdminToken(stateDir)
	stop()
	<-done
	if err != nil || strings.TrimSpace(out) != "http://127.0.0.1:17450/#"+tok || len(tok) != 64 {
		t.Fatalf("web: %v %q", err, out)
	}
	// With the server down, a page that copies the public parts (status,
	// title, a CSP header) on its port gets no link: the admin socket does
	// not answer for it.
	ln, err := net.Listen("tcp", "127.0.0.1:17450")
	if err != nil {
		t.Fatal(err)
	}
	squat := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		_, _ = io.WriteString(w, "<title>Chat server admin</title>")
	})}
	go func() { _ = squat.Serve(ln) }()
	defer squat.Close()
	if out, err := run(); err == nil || strings.Contains(out, tok) {
		t.Fatalf("link printed for a squatter: %v %q", err, out)
	}
}

func TestSameTCPAddr(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"127.0.0.1:7444", "127.0.0.1:7444", true},
		{"[::1]:7444", "[0:0:0:0:0:0:0:1]:7444", true},
		{"127.0.0.1:7444", "127.0.0.1:7445", false},
		{"127.0.0.1:7444", "127.0.0.2:7444", false},
		{"127.0.0.1:0", "127.0.0.1:0", false},
		{"", "127.0.0.1:7444", false},
		{"localhost:7444", "localhost:7444", false},
	} {
		if got := sameTCPAddr(c.a, c.b); got != c.want {
			t.Errorf("sameTCPAddr(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
