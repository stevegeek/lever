package remoteproxy

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const (
	testSite   = "https://work.example"
	oneChat    = chatFramePath + "/22222222-2222-4222-8222-222222222222/w1"
	badChat    = chatFramePath + "/22222222-2222-4222-8222-222222222222/W_1"
	badChatTwo = chatFramePath + "/lab/w1"
)

// The framed chat exists only with remote.chat_origins, on an instance and
// on a hub; it names exactly those as ancestors, an operator alone gets it,
// and hub_origins and chat_origins open nothing of each other's.
func TestChatFrameDocuments(t *testing.T) {
	for name, cfg := range map[string]Config{"instance": newTermProxy(t).g.cfg, "hub": hubConfig(t)} {
		off := newTestHandler(cfg)
		for _, path := range []string{chatFramePath, oneChat} {
			if rw := chatDo(off, chatOp, "GET", path); rw.Code != http.StatusNotFound {
				t.Errorf("%s: %s with no chat_origins: %d", name, path, rw.Code)
			}
			if rw := chatDo(off, chatOp, "GET", path, embedHeaders()...); rw.Code != http.StatusForbidden {
				t.Errorf("%s: %s in a frame with no chat_origins: %d", name, path, rw.Code)
			}
		}
		cfg.ChatOrigins = []string{testSite, "https://two.example"}
		on := newTestHandler(cfg)
		for path, up := range map[string]string{chatFramePath: "../", oneChat: "../../../"} {
			rw := chatDo(on, chatOp, "GET", path, embedHeaders()...)
			csp, body := rw.Header().Get("Content-Security-Policy"), rw.Body.String()
			if rw.Code != http.StatusOK || rw.Header().Get("X-Frame-Options") != "" || !strings.Contains(csp, "; frame-ancestors "+testSite+" https://two.example;") || strings.Contains(csp, "frame-src") {
				t.Errorf("%s: %s: %d %q %s", name, path, rw.Code, rw.Header().Get("X-Frame-Options"), csp)
			}
			for _, want := range []string{`<body class="framed">`, `src="` + up + `chat.js"`, `href="` + up + `chat.css"`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s has no %s", path, want)
				}
			}
			for _, not := range []string{"agentpanel.js", "roomadmin.js", `rel="manifest"`, `src="chat`, `href="chat`} {
				if strings.Contains(body, not) {
					t.Errorf("%s has %s", path, not)
				}
			}
			tag := rw.Header().Get("ETag")
			if same := chatDo(on, chatOp, "GET", path, "If-None-Match", tag); same.Code != http.StatusNotModified || same.Header().Get("X-Frame-Options") != "" {
				t.Errorf("%s again: %d %v", path, same.Code, same.Header())
			}
			other := cfg
			other.ChatOrigins = []string{testSite}
			if rw := chatDo(newTestHandler(other), chatOp, "GET", path, "If-None-Match", tag); rw.Code != http.StatusOK {
				t.Errorf("%s for other origins: %d, want the document again", path, rw.Code)
			}
		}
		for _, tc := range []struct{ login, path string }{{"nobody@x", chatFramePath}, {"c@x", chatFramePath}, {"c@x", oneChat}, {chatOp, badChat}, {chatOp, badChatTwo},
			{chatOp, chatFramePath + "/x"}, {chatOp, chatFramePath + "/"}, {chatOp, oneChat + "/x"}, {chatOp, chatPagePath}, {chatOp, "/lever/embed/terminal/w1"}} {
			for _, h := range [][]string{nil, embedHeaders()} {
				rw := chatDo(on, tc.login, "GET", tc.path, h...)
				if (tc.path != chatPagePath || h != nil) && rw.Code == http.StatusOK {
					t.Errorf("%s: %s as %s: %d", name, tc.path, tc.login, rw.Code)
				}
				if !strings.Contains(rw.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || rw.Header().Get("X-Frame-Options") != "DENY" {
					t.Errorf("%s: %s as %s (%d) may be framed: %v", name, tc.path, tc.login, rw.Code, rw.Header())
				}
			}
		}
		for what, h := range map[string][]string{
			"a tab":  {"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"},
			"cors":   {"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty"},
			"origin": embedHeaders("Origin", testSite),
		} {
			if rw := chatDo(on, chatOp, "GET", chatFramePath, h...); rw.Code != http.StatusForbidden {
				t.Errorf("%s: %s from another site: %d", name, what, rw.Code)
			}
		}
	}
	// The listed page may not write or read by itself.
	cfg := hubConfig(t)
	cfg.ChatOrigins, cfg.ChatWriting = []string{testSite}, true
	g := newTestHandler(cfg)
	for _, path := range []string{chatAgentsPath, "/lever/api/rooms", "/lever/api/events"} {
		if rw := chatDo(g, chatOp, "GET", path, "Origin", testSite, "Sec-Fetch-Site", "cross-site"); rw.Code != http.StatusForbidden {
			t.Errorf("%s from the listed page: %d", path, rw.Code)
		}
	}
}

// The unread signal is there, and framed, as the framed chat is; its document
// names the sites it may tell.
func TestUnreadSignalDocument(t *testing.T) {
	for name, cfg := range map[string]Config{"instance": newTermProxy(t).g.cfg, "hub": hubConfig(t)} {
		for _, path := range []string{unreadPath, unreadScript} {
			if rw := chatDo(newTestHandler(cfg), chatOp, "GET", path); rw.Code != http.StatusNotFound {
				t.Errorf("%s: %s with no chat_origins: %d", name, path, rw.Code)
			}
		}
		cfg.ChatOrigins = []string{testSite, "https://two.example"}
		on := newTestHandler(cfg)
		rw := chatDo(on, chatOp, "GET", unreadPath, embedHeaders()...)
		csp := rw.Header().Get("Content-Security-Policy")
		if rw.Code != http.StatusOK || rw.Header().Get("X-Frame-Options") != "" || !strings.Contains(csp, "; frame-ancestors "+testSite+" https://two.example;") || !strings.Contains(csp, unreadScript) || strings.Contains(csp, "chat.js") {
			t.Errorf("%s: %d %s", name, rw.Code, csp)
		}
		if want := `<meta name="sites" content="` + testSite + ` https://two.example">`; !strings.Contains(rw.Body.String(), want) {
			t.Errorf("%s: no %s in %s", name, want, rw.Body)
		}
		if rw := chatDo(on, chatOp, "GET", unreadScript); rw.Code != http.StatusOK {
			t.Errorf("%s: its script: %d", name, rw.Code)
		}
		for _, tc := range []struct{ login, path string }{{"nobody@x", unreadPath}, {"c@x", unreadPath}, {chatOp, unreadPath + "/x"}, {chatOp, unreadScript}} {
			if rw := chatDo(on, tc.login, "GET", tc.path, embedHeaders()...); rw.Code == http.StatusOK || rw.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("%s: %s as %s in a frame: %d", name, tc.path, tc.login, rw.Code)
			}
		}
		other := cfg
		other.ChatOrigins = []string{testSite}
		if rw := chatDo(newTestHandler(other), chatOp, "GET", unreadPath, "If-None-Match", rw.Header().Get("ETag")); rw.Code != http.StatusOK {
			t.Errorf("%s: for other sites: %d, want the document again", name, rw.Code)
		}
	}
}

// The agent list tells an operator's page, and no contact's, how it may be
// framed.
func TestChatFrameInfo(t *testing.T) {
	cfg := newTermProxy(t).g.cfg
	if rw := chatDo(newTestHandler(cfg), chatOp, "GET", chatAgentsPath); strings.Contains(rw.Body.String(), `"frame"`) {
		t.Errorf("off: %s", rw.Body)
	}
	cfg.ChatOrigins = []string{testSite}
	if rw := chatDo(newTestHandler(cfg), chatOp, "GET", chatAgentsPath); !strings.Contains(rw.Body.String(), `"frame":{"sites":["`+testSite+`"]}`) {
		t.Errorf("read only: %s", rw.Body)
	}
	cfg.ChatWriting = true
	g := newTestHandler(cfg)
	if rw := chatDo(g, chatOp, "GET", chatAgentsPath); !strings.Contains(rw.Body.String(), `"frame":{"sites":["`+testSite+`"],"write":true}`) {
		t.Errorf("writing: %s", rw.Body)
	}
	if rw := chatDo(g, "c@x", "GET", chatAgentsPath); rw.Code != http.StatusOK || strings.Contains(rw.Body.String(), `"frame"`) {
		t.Errorf("a contact: %d %s", rw.Code, rw.Body)
	}
}

// TestFramedChatInChromium runs chatui/framed.browser.mjs: other sites' pages
// that frame the chat, served by a real gate with its real policy. The other
// sites and the API are scripted in the browser.
func TestFramedChatInChromium(t *testing.T) {
	node, chrome, nodePath := playwright(t)
	ln := listenLocal(t)
	cfg := newTermProxy(t).g.cfg
	cfg.ServeHost = ln.Addr().String()
	cfg.ChatOrigins = []string{testSite}
	cfg.Files = &FilesConfig{}
	// Two instances whose terminals the chat shows: one lets the chat and the
	// site around it frame them and type there, the other only the chat.
	base := "https://" + cfg.ServeHost
	var farURLs []string
	var typed <-chan string
	for _, origins := range [][]string{{base, testSite}, {base}} {
		fln := listenLocal(t)
		p := newTermProxy(t)
		far := p.g.cfg
		far.ServeHost, far.HubOrigins, far.HubTyping = fln.Addr().String(), origins, true
		fg := newTestHandler(far).(*gate)
		t.Cleanup(fg.closeHijacked)
		serveTLSAs(t, fln, fg)
		if typed == nil {
			typed = drawnBroker(t, p.fb.ends)
		}
		farURLs = append(farURLs, "https://"+far.ServeHost)
		cfg.Peers = append(cfg.Peers, Peer{Instance: fmt.Sprintf("%d2222222-2222-4222-8222-222222222222", 2+len(cfg.Peers)), URL: "https://" + far.ServeHost, Frames: true})
	}
	serveTLSAs(t, ln, newTestHandler(cfg))
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "framed.browser.mjs", base, chrome, testSite, farURLs[0], farURLs[1], os.Getenv("LEVER_PLAYWRIGHT_SHOTS"))
	cmd.Dir = "chatui"
	cmd.Env = append(os.Environ(), "NODE_PATH="+nodePath, "NODE_NO_WARNINGS=1")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("framed.browser.mjs: %v\n%s", err, out)
	}
	t.Logf("%s", out)
	var all string
	for len(typed) > 0 {
		all += <-typed
	}
	if !strings.Contains(all, `{"type":"take"}`) || !strings.Contains(all, "typed-in-two-frames") || !strings.Contains(all, `{"type":"release"}`) {
		t.Errorf("the terminal in the framed chat got %q", all)
	}
}

// A browser keeps a stored page's policy on a 304: a change of what the framed
// chat may frame changes its tag. The frame of one chat may frame nothing.
func TestFramedChatTagFollowsItsPolicy(t *testing.T) {
	get := func(peers []Peer, path string) (tag, csp string) {
		cfg := newTermProxy(t).g.cfg
		cfg.ChatOrigins, cfg.Peers = []string{testSite}, peers
		h := chatDo(newTestHandler(cfg), chatOp, "GET", path).Header()
		return h.Get("ETag"), h.Get("Content-Security-Policy")
	}
	peers := []Peer{{Instance: "22222222-2222-4222-8222-222222222222", URL: "https://lab.example", Frames: true}}
	t0, p0 := get(nil, chatFramePath)
	t1, p1 := get(peers, chatFramePath)
	if t0 == "" || t0 == t1 || strings.Contains(p0, "frame-src") || !strings.Contains(p1, "frame-src https://lab.example;") {
		t.Errorf("tags %s %s, policies\n%s\n%s", t0, t1, p0, p1)
	}
	if _, p := get(peers, oneChat); p == "" || strings.Contains(p, "frame-src") {
		t.Errorf("the frame of one chat: %q", p)
	}
}
