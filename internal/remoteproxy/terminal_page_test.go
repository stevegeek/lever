package remoteproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The vendored xterm.js: @xterm/xterm 6.0.0 from the npm tarball, unmodified
// (its integrity is the registry's sha512-TQwDdQGtwwDt+2cgKDLn0IRaSxYu1tSUjgK
// arSDkUM0ZNiSRXFpjxEsvc/Zgc5kq5omJ+V0a8/kIM2WD3sMOYg==). An upgrade is a
// deliberate change of these lines, of NOTICE and of the files.
const xtermVersion = "6.0.0"

var xtermPins = map[string]string{
	"chatui/vendor/xterm/xterm.js":  "14903579ff54664cd72f8e8699e6961a6272c21863ec1c3b118cdc8af5d4a972",
	"chatui/vendor/xterm/xterm.css": "854a7c0fb70e8b1a083c16797ab827299fb18744f5ad34f227b48337e33293c6",
	"chatui/vendor/xterm/LICENSE":   "b569f629d00f2626a8100df2a1798210535621e42164dfd426a6fe5aac7b0ccd",
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestTerminalVendoredFiles(t *testing.T) {
	for name, want := range xtermPins {
		b, err := chatUI.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := sha256Hex(b); got != want {
			t.Errorf("%s: sha256 %s, want %s (xterm.js %s, unmodified)", name, got, want, xtermVersion)
		}
	}
	lic, _ := chatUI.ReadFile("chatui/vendor/xterm/LICENSE")
	if !strings.Contains(string(lic), "Permission is hereby granted, free of charge") || !strings.Contains(string(lic), "The xterm.js authors") {
		t.Error("the vendored LICENSE is not xterm.js's MIT licence")
	}
	notice, err := os.ReadFile("../../NOTICE")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(notice), "@xterm/xterm "+xtermVersion) {
		t.Errorf("NOTICE does not name @xterm/xterm %s", xtermVersion)
	}
}

// TestPageAssetsNameNoOutsideURL: nothing the page serves names an http: or
// https: URL, so nothing points at another host. The vendored xterm files are
// exempt by their exact hash (the plan's section 15, S1): as published they
// hold XML namespace names (www.w3.org), a documentation link in an error
// message, URLs in CSS comments and the licence's copyright lines, none of
// them fetched. xterm.js's last line names a source map (xterm.js.map) that
// is not vendored: a browser asks for it only with its developer tools open,
// and gets a 404.
func TestPageAssetsNameNoOutsideURL(t *testing.T) {
	outside := regexp.MustCompile(`(?i)https?:`)
	n := 0
	err := fs.WalkDir(chatUI, "chatui", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(name, ".png") {
			return err
		}
		n++
		b, err := chatUI.ReadFile(name)
		if err != nil {
			return err
		}
		if pin, ok := xtermPins[name]; ok && sha256Hex(b) == pin {
			return nil
		}
		if m := outside.Find(b); m != nil {
			t.Errorf("%s names %q: a page asset names no outside URL", name, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 10 {
		t.Fatalf("walked %d files", n)
	}
}

func TestTerminalCSP(t *testing.T) {
	want := "default-src 'none'; script-src mac.ts.net/lever/base.js mac.ts.net/lever/terminal.js mac.ts.net/lever/vendor/xterm/xterm.js; style-src mac.ts.net/lever/ 'unsafe-inline'; connect-src 'self' wss://mac.ts.net; " +
		"img-src mac.ts.net/lever/; manifest-src mac.ts.net/lever/; base-uri 'none'; form-action 'none'; " +
		"frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
	if got := terminalCSPFor("mac.ts.net", ""); got != want {
		t.Errorf("terminal CSP\n got %s\nwant %s", got, want)
	}
	// It differs from the chat page's only in style-src, connect-src and the
	// names of its own scripts.
	chat := chatCSPFor("mac.ts.net", "", false)
	_, chatRest, _ := strings.Cut(chat, "; style-src")
	_, rest, _ := strings.Cut(want, "; style-src")
	if strings.Replace(strings.Replace(rest, " 'unsafe-inline'", "", 1), " wss://mac.ts.net", "", 1) != chatRest {
		t.Errorf("the terminal's policy differs from the chat page's beyond its scripts, style-src and connect-src:\n%s\n%s", want, chat)
	}
	for _, odd := range []string{"", "[::1]:8445", "a;script-src *", "*.ts.net"} {
		got := terminalCSPFor(odd, "")
		if !strings.Contains(got, "script-src 'self';") || !strings.Contains(got, "connect-src 'self';") || (odd != "" && strings.Contains(got, odd)) {
			t.Errorf("terminalCSPFor(%q) = %s, want the 'self' fallback", odd, got)
		}
	}
}

func TestTerminalDocument(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	doc, _ := chatUI.ReadFile(terminalDocument)
	for _, agent := range []string{"w1", "boss", "no-such-agent"} {
		rw := chatDo(h, chatOp, "GET", "/lever/terminal/"+agent)
		if rw.Code != http.StatusOK || rw.Header().Get("Content-Type") != "text/html; charset=utf-8" || rw.Body.String() != string(doc) {
			t.Errorf("%s: %d %q, want the document", agent, rw.Code, rw.Header().Get("Content-Type"))
		}
		if got := rw.Header().Get("Content-Security-Policy"); got != terminalCSPFor(testServeHost, "") {
			t.Errorf("%s: CSP %q", agent, got)
		}
		for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer",
			"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin"} {
			if got := rw.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", agent, k, got, want)
			}
		}
		if again := chatDo(h, chatOp, "GET", "/lever/terminal/"+agent, "If-None-Match", rw.Header().Get("ETag")); again.Code != http.StatusNotModified ||
			again.Header().Get("Content-Security-Policy") != terminalCSPFor(testServeHost, "") {
			t.Errorf("%s: revalidation %d, CSP %q", agent, again.Code, again.Header().Get("Content-Security-Policy"))
		}
	}
	for _, p := range []string{"/lever/terminal/W1", "/lever/terminal/-x", "/lever/terminal/w1/", "/lever/terminal/w1/x", "/lever/terminal", "/lever/terminal/"} {
		if rw := chatDo(h, chatOp, "GET", p); rw.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, rw.Code)
		}
	}
	files := map[string]string{"/lever/terminal.js": "chatui/terminal.js", "/lever/terminal.css": "chatui/terminal.css",
		"/lever/vendor/xterm/xterm.js": "chatui/vendor/xterm/xterm.js", "/lever/vendor/xterm/xterm.css": "chatui/vendor/xterm/xterm.css",
		"/lever/vendor/xterm/LICENSE": "chatui/vendor/xterm/LICENSE"}
	for p, name := range files {
		want, _ := chatUI.ReadFile(name)
		rw := chatDo(h, chatOp, "GET", p)
		if rw.Code != http.StatusOK || rw.Body.String() != string(want) || rw.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s: %d, want the file", p, rw.Code)
		}
		if got := rw.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
			t.Errorf("GET %s: Cross-Origin-Resource-Policy %q, want same-origin", p, got)
		}
	}
	// A contact has no terminal: neither the document nor its files.
	for _, p := range []string{"/lever/terminal/w1", "/lever/terminal.js", "/lever/vendor/xterm/xterm.js"} {
		if rw := chatDo(h, "c@x", "GET", p); rw.Code != http.StatusForbidden {
			t.Errorf("contact GET %s: %d, want 403", p, rw.Code)
		}
	}
	// With no terminal here (no Config.Terminal), the ticket and the socket
	// answer 501 after every check.
	if rw := chatDo(h, chatOp, "POST", "/lever/api/agents/w1/terminal", "Origin", "https://"+testServeHost); rw.Code != http.StatusNotImplemented {
		t.Errorf("ticket route: %d, want 501", rw.Code)
	}
	if rw := chatDo(h, chatOp, "GET", "/lever/api/agents/w1/terminal/ws", "Origin", "https://"+testServeHost); rw.Code != http.StatusNotImplemented {
		t.Errorf("socket route: %d, want 501", rw.Code)
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was asked: %v", got)
	}
}

// The terminal's script writes text only, as the chat page's does; it
// builds no element but the stand-in for one a frame's document lacks, and
// requests only its own routes.
func TestTerminalPageHasNoMarkupSink(t *testing.T) {
	js, err := chatUI.ReadFile("chatui/terminal.js")
	if err != nil {
		t.Fatal(err)
	}
	if m := chatSinkRE.Find(js); m != nil {
		t.Errorf("terminal.js contains %q: it writes text only", m)
	}
	for re, want := range map[string]int{
		`createElement`: 1,
		`document\.getElementById\(id\) \|\| document\.createElement\('span'\)`: 1,
		`createPolicy|trustedTypes`: 0,
		`setAttribute\(`:            3,
		`el\.open\.setAttribute\('href', under\(hub \? '/lever/go/' \+ agent \+ '/terminal' : '/lever/terminal/' \+ agent\)\)`: 1,
		`setAttribute\('aria-pressed', `:                                 1,
		`setAttribute\('href', under\('/lever/chat#agent=' \+ agent\)\)`: 1,
		`\bfetch\(`: 2,
		`fetch\(under\('/lever/api/agents/' \+ agent \+ \(hub \? '/watch' : '/terminal'\)\), `: 1,
		`fetch\(under\('/lever/api/agents/' \+ agent \+ '/terminal/history'\), `:               1,
		// It takes nothing from a page that frames it, and sends it nothing.
		`postMessage|'message'|location\.(search|hash)|document\.referrer|window\.(parent|top|opener|name)|sessionStorage`: 0,
		`new WebSocket\(`: 1,
		`new WebSocket\('wss://' \+ location\.host \+ under\('/lever/api/agents/' \+ agent \+ '/terminal/ws'\), \[PROTOCOL, ticket\]\)`: 1,
		`\.\s*open\s*\(`:      2, // term.open and past.open, xterm.js's
		`\.input\(`:           1, // the key bar, through xterm.js
		`\.paste\(`:           1, // a cleaned paste, through xterm.js
		`\.write\(`:           2, // the pane's output and its history, into xterm.js
		`textContent\s*=`:     13,
		`localStorage|cookie`: 0,
	} {
		if got := len(regexp.MustCompile(re).FindAll(js, -1)); got != want {
			t.Errorf("terminal.js has %d of %s, want %d: review what the new one writes or requests", got, re, want)
		}
	}
	page, _ := chatUI.ReadFile(terminalDocument)
	for _, re := range []string{`(?i)<script(?:\s[^>]*)?>\s*[^<\s]`, `(?i)\son[a-z]+\s*=`, `(?i)\sstyle\s*=`, `(?i)<style`, `(?i)<iframe|<object|<embed|<base`,
		`(?i)(?:src|href)\s*=\s*["']?(?:https?:)?//`} {
		if m := regexp.MustCompile(re).FindString(string(page)); m != "" {
			t.Errorf("terminal.html matches %s (%q): no inline code, no inline style, no other origin", re, m)
		}
	}
	// It loads exactly xterm.js and its own script, its own two styles.
	for lit, want := range map[string]int{`<script `: 2, `<script src="../vendor/xterm/xterm.js" defer></script>`: 1,
		`<script type="module" src="../terminal.js"></script>`: 1, `<link rel="stylesheet" `: 2,
		`<link rel="stylesheet" href="../vendor/xterm/xterm.css">`: 1, `<link rel="stylesheet" href="../terminal.css">`: 1} {
		if got := strings.Count(string(page), lit); got != want {
			t.Errorf("terminal.html: %d of %q, want %d", got, lit, want)
		}
	}
	css, _ := chatUI.ReadFile("chatui/terminal.css")
	if m := regexp.MustCompile(`(?i)url\s*\(|@import|expression\s*\(`).Find(css); m != nil {
		t.Errorf("terminal.css contains %q: it loads nothing", m)
	}
}

// TestTerminalPageInChromium loads the terminal document, served by the real
// gate under its real policy over TLS, in Playwright's Chromium (and no other
// browser), and drives it on a desktop and an emulated phone
// (chatui/terminal.browser.mjs). The ticket route and the WebSocket are
// scripted in the browser. It runs only when LEVER_PLAYWRIGHT_NODE_PATH names
// a node_modules directory holding playwright-core whose Chromium build is
// installed under PLAYWRIGHT_BROWSERS_PATH (default /opt/ms-playwright), and
// LEVER_PLAYWRIGHT_CHROME names that build's chrome binary when it is not the
// one found there.
// make test-browser runs it; the Makefile says how to install playwright-core.
func TestTerminalPageInChromium(t *testing.T) {
	nodePath := os.Getenv("LEVER_PLAYWRIGHT_NODE_PATH")
	if nodePath == "" {
		t.Skip("LEVER_PLAYWRIGHT_NODE_PATH is not set")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := os.Getenv("LEVER_PLAYWRIGHT_CHROME")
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
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := chatConfig(t, nil)
	cfg.ServeHost = ln.Addr().String()
	gate := newTestHandler(cfg)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The front's identity header, as Tailscale Serve adds it.
		r.Header.Set("Tailscale-User-Login", chatOp)
		gate.ServeHTTP(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the browser's first handshakes refuse the test certificate
	srv.StartTLS()
	t.Cleanup(srv.Close)
	cmd := exec.Command(node, "terminal.browser.mjs", "https://"+cfg.ServeHost, chrome, os.Getenv("LEVER_PLAYWRIGHT_SHOTS"))
	cmd.Dir = "chatui"
	cmd.Env = append(os.Environ(), "NODE_PATH="+nodePath, "NODE_NO_WARNINGS=1")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("terminal.browser.mjs: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
