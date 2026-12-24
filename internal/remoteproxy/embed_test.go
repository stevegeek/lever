package remoteproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stevegeek/lever/internal/termframe"
)

const testHubOrigin = "https://hub.example:8445"

// embedFiles are every asset a framable document may load.
func embedFiles() map[string]pageAsset {
	out := maps.Clone(terminalAssets)
	maps.Copy(out, embedAssets)
	return out
}

func embedHeaders(extra ...string) []string {
	return append([]string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe"}, extra...)
}

// The framable documents exist only with remote.hub_origins; they name
// exactly those as ancestors, and no other answer may be framed.
func TestEmbedDocuments(t *testing.T) {
	p := newTermProxy(t)
	paths := []string{"/lever/embed/terminal/w1", "/lever/embed/panel/w1"}
	for _, path := range append([]string{"/lever/embed.css", "/lever/embedterm.js", "/lever/embedpanel.js"}, paths...) {
		if rw := chatDo(p.g, chatOp, "GET", path); rw.Code != http.StatusNotFound {
			t.Errorf("%s with no hub_origins: %d", path, rw.Code)
		}
	}
	if rw := chatDo(p.g, chatOp, "GET", paths[0], embedHeaders()...); rw.Code != http.StatusForbidden {
		t.Errorf("a frame with no hub_origins: %d", rw.Code)
	}
	p.g.cfg.HubOrigins = []string{testHubOrigin, "https://two.example"}
	for _, path := range paths {
		rw := chatDo(p.g, chatOp, "GET", path, embedHeaders()...)
		csp := rw.Header().Get("Content-Security-Policy")
		if rw.Code != http.StatusOK || rw.Header().Get("X-Frame-Options") != "" || !strings.Contains(csp, "; frame-ancestors "+testHubOrigin+" https://two.example;") {
			t.Errorf("%s: %d %q %s", path, rw.Code, rw.Header().Get("X-Frame-Options"), csp)
		}
		if strings.Contains(csp, "unsafe-inline") != strings.Contains(path, "terminal") {
			t.Errorf("%s: %s", path, csp)
		}
	}
	// A refusal, a contact's among them, and every other answer.
	for _, tc := range []struct{ login, path string }{{"c@x", paths[0]}, {"nobody@x", paths[0]}, {chatOp, "/lever/embed/terminal/W_1"}, {chatOp, "/lever/embed/chat/w1"},
		{chatOp, chatPagePath}, {chatOp, "/lever/terminal/w1"}, {chatOp, "/lever/go/w1/terminal"}, {chatOp, "/lever/embedterm.js"}} {
		rw := chatDo(p.g, tc.login, "GET", tc.path)
		if !strings.Contains(rw.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || rw.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s as %s (%d) may be framed: %v", tc.path, tc.login, rw.Code, rw.Header())
		}
	}
}

// What another site's page may load into a frame: the two documents, by a
// plain navigation, and nothing else.
func TestEmbedNavigation(t *testing.T) {
	p := newTermProxy(t)
	p.g.cfg.HubOrigins = []string{testHubOrigin}
	with := func(k, v string) []string {
		h := embedHeaders()
		for i := 0; i < len(h); i += 2 {
			if h[i] == k {
				h[i+1] = v
				return h
			}
		}
		return append(h, k, v)
	}
	const doc = "/lever/embed/terminal/w1"
	for name, tc := range map[string]struct {
		method, path string
		h            []string
		want         int
	}{
		"cross-site":       {"GET", doc, embedHeaders(), 200},
		"same-site":        {"GET", doc, with("Sec-Fetch-Site", "same-site"), 200},
		"head":             {"HEAD", doc, embedHeaders(), 200},
		"panel":            {"GET", "/lever/embed/panel/w1", embedHeaders(), 200},
		"post":             {"POST", doc, embedHeaders(), 403},
		"hub's origin":     {"GET", doc, with("Origin", testHubOrigin), 403},
		"origin null":      {"GET", doc, with("Origin", "null"), 403},
		"fetch":            {"GET", doc, with("Sec-Fetch-Mode", "no-cors"), 403},
		"cors":             {"GET", doc, with("Sec-Fetch-Mode", "cors"), 403},
		"a tab":            {"GET", doc, with("Sec-Fetch-Dest", "document"), 403},
		"object":           {"GET", doc, with("Sec-Fetch-Dest", "object"), 403},
		"embed":            {"GET", doc, with("Sec-Fetch-Dest", "embed"), 403},
		"frame":            {"GET", doc, with("Sec-Fetch-Dest", "frame"), 403},
		"no dest":          {"GET", doc, embedHeaders()[:4], 403},
		"unknown site":     {"GET", doc, with("Sec-Fetch-Site", "other"), 403},
		"the chat page":    {"GET", chatPagePath, embedHeaders(), 403},
		"the terminal":     {"GET", "/lever/terminal/w1", embedHeaders(), 403},
		"a link":           {"GET", "/lever/go/w1/terminal", embedHeaders(), 403},
		"the api":          {"GET", "/lever/api/agents/w1/info", embedHeaders(), 403},
		"its script":       {"GET", "/lever/embedterm.js", embedHeaders(), 403},
		"no agent":         {"GET", "/lever/embed/terminal/", embedHeaders(), 403},
		"a longer path":    {"GET", doc + "/x", embedHeaders(), 403},
		"another document": {"GET", "/lever/embed/chat/w1", embedHeaders(), 403},
	} {
		if rw := chatDo(p.g, chatOp, tc.method, tc.path, tc.h...); rw.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, rw.Code, tc.want)
		}
	}
	for _, k := range []string{"Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest"} {
		req := proxyRequest("GET", doc, nil)
		req.Header.Set("Tailscale-User-Login", chatOp)
		h := embedHeaders()
		for i := 0; i < len(h); i += 2 {
			req.Header.Set(h[i], h[i+1])
		}
		req.Header.Add(k, req.Header.Get(k))
		if rw := serve(p.g, req); rw.Code != http.StatusForbidden {
			t.Errorf("two %s headers: %d", k, rw.Code)
		}
	}
	if rw := chatDo(p.g, "c@x", "GET", doc, embedHeaders()...); rw.Code != http.StatusForbidden {
		t.Errorf("a contact: %d", rw.Code)
	}
}

// watchTicket runs the ticket step of a framed terminal.
func watchTicket(t *testing.T, g http.Handler) string {
	t.Helper()
	rw := chatDo(g, chatOp, "POST", "/lever/api/agents/w1/watch", "Origin", "https://"+testServeHost, "Sec-Fetch-Site", "same-origin", "Content-Type", "application/json")
	var body struct{ Ticket string }
	if json.Unmarshal(rw.Body.Bytes(), &body) != nil || rw.Code != http.StatusOK || body.Ticket == "" {
		t.Fatalf("watch ticket: %d %s", rw.Code, rw.Body)
	}
	return body.Ticket
}

// On a watch ticket's socket nothing the browser sends reaches the broker,
// while the screen still comes; the audit lines say it only watched.
func TestWatchTicketNeverTypes(t *testing.T) {
	p := newTermProxy(t)
	if rw := chatDo(p.g, chatOp, "POST", "/lever/api/agents/w1/watch", "Origin", "https://"+testServeHost, "Content-Type", "application/json"); rw.Code != http.StatusNotFound {
		t.Fatalf("no hub_origins: %d", rw.Code)
	}
	p.g.cfg.HubOrigins = []string{testHubOrigin}
	c, _, err := p.dial(t, "w1", termHeaders(chatOp), termProtocol, watchTicket(t, p.g))
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	far := p.far(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, m := range []string{`{"type":"take"}`, `{"type":"tmux-keys","on":true}`, `{"type":"active"}`, `{"type":"release"}`} {
		if err := c.Write(ctx, websocket.MessageText, []byte(m)); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Write(ctx, websocket.MessageBinary, []byte("rm -rf /\r")); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		typ, b, err := termframe.Read(far, 0)
		if err == nil {
			got <- string(typ) + " " + string(b)
		}
		close(got)
	}()
	go func() { _ = termframe.Write(far, termframe.Output, []byte("screen")) }()
	if _, msg, err := c.Read(ctx); err != nil || string(msg) != "screen" {
		t.Fatalf("output %q %v", msg, err)
	}
	// The close is handled after everything written before it.
	c.Close(websocket.StatusNormalClosure, "")
	if s, ok := <-got; ok {
		t.Fatalf("the broker got %q", s)
	}
	marked := 0
	for _, l := range p.audit() {
		if l.Reason == reasonWatchOnly {
			marked++
		}
	}
	if marked != 2 {
		t.Errorf("%d audit lines say watch-only, want the ticket's and the socket's", marked)
	}
}

// A framable document's tag changes with the origins its policy names, and
// its 304 may be framed as its 200 may.
func TestEmbedETag(t *testing.T) {
	const doc = "/lever/embed/terminal/w1"
	cfg := newTermProxy(t).g.cfg
	cfg.HubOrigins = []string{testHubOrigin}
	one := newTestHandler(cfg)
	tag := chatDo(one, chatOp, "GET", doc).Header().Get("ETag")
	same := chatDo(one, chatOp, "GET", doc, "If-None-Match", tag)
	if same.Code != http.StatusNotModified || same.Header().Get("X-Frame-Options") != "" ||
		!strings.Contains(same.Header().Get("Content-Security-Policy"), "frame-ancestors "+testHubOrigin+";") {
		t.Errorf("same origins: %d %v", same.Code, same.Header())
	}
	cfg.HubOrigins = []string{"https://two.example"}
	if rw := chatDo(newTestHandler(cfg), chatOp, "GET", doc, "If-None-Match", tag); rw.Code != http.StatusOK {
		t.Errorf("another origin: %d, want the document again", rw.Code)
	}
}

// The chat page's policy names the framed instances, and its tag changes
// with them: a browser keeps a stored policy on a 304.
func TestFrameSources(t *testing.T) {
	cfg := hubConfig(t)
	plain := chatDo(newTestHandler(cfg), chatOp, "GET", chatPagePath)
	cfg.Peers = []Peer{{URL: "https://a.example"}, {URL: "https://b.example:8445", Frames: true}}
	framed := chatDo(newTestHandler(cfg), chatOp, "GET", chatPagePath)
	if csp := plain.Header().Get("Content-Security-Policy"); strings.Contains(csp, "frame-src") {
		t.Errorf("no frames: %s", csp)
	}
	if csp := framed.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "; frame-src https://b.example:8445; ") || strings.Contains(csp, "a.example") {
		t.Errorf("frames: %s", csp)
	}
	if plain.Header().Get("ETag") == framed.Header().Get("ETag") {
		t.Error("the tag is the same under another policy")
	}
	if rw := chatDo(newTestHandler(cfg), chatOp, "GET", "/lever/embed/terminal/w1", embedHeaders()...); rw.Code != http.StatusForbidden {
		t.Errorf("a hub serves a framable page: %d", rw.Code)
	}
}

// The frames' scripts take nothing from the page around them and send
// nothing but their own reads.
func TestEmbedScriptsReach(t *testing.T) {
	for name, counts := range map[string]map[string]int{
		"embedterm.js":  {`\bfetch\(`: 1, `new WebSocket\(`: 1, `/watch`: 2, `method: 'POST'`: 1},
		"embedpanel.js": {`\bfetch\(`: 1, `new WebSocket\(`: 0, `method:`: 0},
		"farview.js":    {`\bfetch\(`: 0, `new WebSocket\(`: 0, `'iframe'`: 1},
	} {
		js, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if m := regexp.MustCompile(`postMessage|'message'|window\.onmessage|location\.(search|hash)|document\.referrer|window\.(parent|top|opener|name)|localStorage|sessionStorage|cookie|\.send\(|createPolicy`).Find(js); m != nil {
			t.Errorf("%s contains %q", name, m)
		}
		if name == "farview.js" {
			js = bytes.Replace(js, []byte("f.setAttribute('src', want);"), nil, 1)
		}
		if m := chatSinkRE.Find(js); m != nil {
			t.Errorf("%s contains the sink %q", name, m)
		}
		for re, want := range counts {
			if got := len(regexp.MustCompile(re).FindAll(js, -1)); got != want {
				t.Errorf("%s has %d of %s, want %d", name, got, re, want)
			}
		}
	}
}

// TestFramesInChromium runs chatui/farview.browser.mjs: a hub's page that
// frames an instance on another site, both served by real gates, the
// instance with its real ticket, socket and relay before a scripted broker.
// The hub page's API is scripted in the browser.
func TestFramesInChromium(t *testing.T) {
	node, chrome, nodePath := playwright(t)
	p := newTermProxy(t)
	hubLn, farLn := listenLocal(t), listenLocal(t)
	_, farPort, _ := net.SplitHostPort(farLn.Addr().String())
	hub, far := hubLn.Addr().String(), "far.test:"+farPort

	fc := p.g.cfg
	fc.ServeHost = far
	fc.HubOrigins = []string{"https://" + hub}
	fc.AgentInfo = func(context.Context, string, string) (AgentInfo, error) {
		return AgentInfo{Name: "w1", State: "running", Activity: "idle", Model: "model-x"}, nil
	}
	fg := newTestHandler(fc).(*gate)
	t.Cleanup(fg.closeHijacked)
	serveTLSAs(t, farLn, fg)

	hc := hubConfig(t)
	hc.ServeHost = hub
	hc.Peers = []Peer{{Instance: "22222222-2222-4222-8222-222222222222", Name: "lab", URL: "https://" + far, Frames: true}}
	serveTLSAs(t, hubLn, newTestHandler(hc))

	// The broker's end: it draws, and keeps whatever comes from the page.
	typed := make(chan string, 64)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-done:
				return
			case c := <-p.fb.ends:
				go func() { _ = termframe.Write(c, termframe.Output, []byte("hello from w1")) }()
				go func() {
					for {
						_, b, err := termframe.Read(c, 0)
						if err != nil {
							return
						}
						typed <- string(b)
					}
				}()
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "farview.browser.mjs", "https://"+hub, chrome, "https://"+far, os.Getenv("LEVER_PLAYWRIGHT_SHOTS"))
	cmd.Dir = "chatui"
	cmd.Env = append(os.Environ(), "NODE_PATH="+nodePath, "NODE_NO_WARNINGS=1")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("farview.browser.mjs: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	select {
	case s := <-typed:
		t.Errorf("the framed page typed %q", s)
	default:
	}
	p.fb.mu.Lock()
	defer p.fb.mu.Unlock()
	if !slices.Contains(p.fb.opens, chatOp+" w1") {
		t.Errorf("opens %v", p.fb.opens)
	}
}

func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return ln
}

// serveTLSAs serves h on ln, every request with the operator's login.
func serveTLSAs(t *testing.T, ln net.Listener, h http.Handler) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", chatOp)
		h.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
}
