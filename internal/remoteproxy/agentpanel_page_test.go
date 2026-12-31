package remoteproxy

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAgentPanelInChromium runs chatui/agentpanel.browser.mjs: the chat
// page's live panel, info modal and a lifecycle button in Playwright's
// Chromium, the page served by the real gate with its real policy and the
// API scripted in the browser. It needs what TestTerminalPageInChromium
// needs (`make test-browser`).
func TestAgentPanelInChromium(t *testing.T) { runPageInChromium(t, "agentpanel.browser.mjs") }

// TestRoomAdminInChromium runs chatui/roomadmin.browser.mjs, the room and
// agent dialogs, the same way.
func TestRoomAdminInChromium(t *testing.T) { runPageInChromium(t, "roomadmin.browser.mjs") }

// TestChatLinksInChromium runs chatui/links.browser.mjs: an address in a
// message opens only through the "leaves Lever" dialog.
func TestChatLinksInChromium(t *testing.T) { runPageInChromium(t, "links.browser.mjs") }

// TestChatNotesInChromium runs chatui/notes.browser.mjs: the links a chat
// hook adds to messages.
func TestChatNotesInChromium(t *testing.T) { runPageInChromium(t, "notes.browser.mjs") }

// TestChatReconnectInChromium runs chatui/reconnect.browser.mjs: the chat
// page loses its server, reconnects and sends a kept message once.
func TestChatReconnectInChromium(t *testing.T) { runPageInChromium(t, "reconnect.browser.mjs") }

// TestChatOnAPhoneInChromium runs chatui/phone.browser.mjs: the message box
// on a phone's screen, with the keyboard up and without.
func TestChatOnAPhoneInChromium(t *testing.T) { runPageInChromium(t, "phone.browser.mjs") }

// TestAskingAgentInChromium runs chatui/asking.browser.mjs: an agent that
// waits for an answer in its terminal, in the list, the header and the bar.
func TestAskingAgentInChromium(t *testing.T) { runPageInChromium(t, "asking.browser.mjs") }

// TestHiddenCharactersInChromium runs chatui/hidden.browser.mjs: a message
// with characters nobody sees is shown without them before it is sent.
func TestHiddenCharactersInChromium(t *testing.T) { runPageInChromium(t, "hidden.browser.mjs") }

// TestChatFilesInChromium runs chatui/files.browser.mjs: files put in the
// message box, shown in the conversation and opened.
func TestChatFilesInChromium(t *testing.T) { runPageInChromium(t, "files.browser.mjs") }

// TestPagesUnderAPrefixInChromium runs chatui/prefix.browser.mjs: the chat
// and terminal pages behind a front that serves lever under a path prefix.
func TestPagesUnderAPrefixInChromium(t *testing.T) { runPageInChromium(t, "prefix.browser.mjs") }

// playwright finds node, Playwright's Chromium and playwright-core, or
// skips the test.
func playwright(t *testing.T) (node, chrome, nodePath string) {
	t.Helper()
	nodePath = os.Getenv("LEVER_PLAYWRIGHT_NODE_PATH")
	if nodePath == "" {
		t.Skip("LEVER_PLAYWRIGHT_NODE_PATH is not set")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome = os.Getenv("LEVER_PLAYWRIGHT_CHROME")
	if chrome == "" {
		dir := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
		if dir == "" {
			dir = "/opt/ms-playwright"
		}
		found, _ := filepath.Glob(filepath.Join(dir, "chromium-*", "chrome-linux*", "chrome"))
		if len(found) == 0 {
			t.Skip("no Playwright Chromium under " + dir)
		}
		chrome = found[len(found)-1]
	}
	return node, chrome, nodePath
}

func runPageInChromium(t *testing.T, script string) {
	node, chrome, nodePath := playwright(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := chatConfig(t, nil)
	cfg.ServeHost = ln.Addr().String()
	cfg.Files = &FilesConfig{} // the page may frame a page file
	gate := newTestHandler(cfg)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Tailscale-User-Login", chatOp)
		// A front that strips any prefix, checks nothing about it and sends
		// it, but for two prefixes it is set up badly for: /s/bare sends no
		// header and /s/wrong another prefix.
		prefix := strings.TrimSuffix(r.URL.Path, "/")
		if i := strings.Index(r.URL.Path, "/lever/"); i >= 0 {
			prefix = r.URL.Path[:i]
		}
		if prefix != "" {
			r.URL.Path, r.URL.RawPath = strings.TrimPrefix(r.URL.Path, prefix), ""
			r.Header.Set(prefixHeader, prefix)
		}
		switch prefix {
		case "/s/bare":
			r.Header.Del(prefixHeader)
		case "/s/wrong":
			r.Header.Set(prefixHeader, "/s/one")
		}
		gate.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cmd := exec.Command(node, script, "https://"+cfg.ServeHost, chrome, os.Getenv("LEVER_PLAYWRIGHT_SHOTS"))
	cmd.Dir = "chatui"
	cmd.Env = append(os.Environ(), "NODE_PATH="+nodePath, "NODE_NO_WARNINGS=1")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", script, err, out)
	}
	t.Logf("%s", out)
}
