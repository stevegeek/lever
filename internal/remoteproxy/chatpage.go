package remoteproxy

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/config"
)

// The chat page. The proxy serves its own page under /lever/ and sends "/"
// there (routes.go):
//
//   - It reads and sends chats through the broker's message store
//     (chatapi.go, Config.Chat), which decides every request. Nothing here
//     signs, records or delivers a message.
//   - Everything is answered only for a verified login that passed the gate,
//     built server-side from its tier and lists (agents.go): a contact never
//     learns of an agent outside its lists.
//   - lever serves only fixed bytes: embedded files, a manifest per tier and
//     the agent list (config, agent states reduced to fixed words, cleaned
//     labels). The page writes agent data as text only, and its CSP allows
//     no inline script.
//
// The whole /lever/ prefix is lever's and nothing is forwarded: an unknown
// path under it is a 404. The service worker exists only with remote.push
// and is push-only (no fetch handler, no cache), so it cannot serve a stale
// page.

//go:generate go run chaticons_gen.go
//go:embed chatui/chat.html chatui/chat.css chatui/base.js chatui/chat.js chatui/chatcore.js chatui/agentpanel.js chatui/roomadmin.js chatui/sw.js chatui/*.png
//go:embed chatui/terminal.html chatui/terminal.css chatui/terminal.js
//go:embed chatui/vendor/xterm/xterm.js chatui/vendor/xterm/xterm.css chatui/vendor/xterm/LICENSE
var chatUI embed.FS

const (
	chatPrefix       = "/lever/"
	chatPagePath     = "/lever/chat"
	chatAgentsPath   = "/lever/api/agents"
	chatManifestPath = "/lever/manifest.webmanifest"
)

// chatCSPFor is the page's policy: script, style and manifest only from
// lever's own /lever/ path, connections only to its own origin, nothing
// inline, no frame, no form target. The path keeps the policy to the page's
// own files whatever else the origin ever serves. A serveHost the policy cannot name (cspHost)
// falls back to 'self'. Opened under any name but base_url's host, the page's
// own files are blocked; those names are not for a browser.
//
// A front may serve lever under a path prefix it strips (base.js), which no
// path here can name. So the documents add a nonce (withNonce), and img-src
// and manifest-src, which take none and load no code, name the whole host.
//
// With push on, worker-src names /lever/ and Trusted Types allows exactly
// lever-sw, whose only output is the literal worker URL, because
// serviceWorker.register is a script-URL sink.
func chatCSPFor(serveHost string, push bool) string {
	own, img := "'self'", "'self'"
	if cspHost(serveHost) {
		own, img = serveHost+chatPrefix, serveHost
	}
	worker, tt := "", "'none'"
	if push {
		worker, tt = "worker-src "+own+"; ", chatSWPolicy
	}
	// Trusted Types with no policy allowed makes every markup or script sink
	// throw: a second guard on the same rule.
	return "default-src 'none'; script-src " + own + "; style-src " + own + "; connect-src 'self'; " +
		"img-src " + img + "; manifest-src " + img + "; " + worker + "base-uri 'none'; form-action 'none'; frame-ancestors 'none'; " +
		"require-trusted-types-for 'script'; trusted-types " + tt
}

// terminalCSPFor is the terminal document's policy (4.4, and spike S1 in
// the plan's section 15): the chat page's with push off, and two changes.
// style-src adds 'unsafe-inline', because xterm.js draws its colours and
// cell sizes with style elements and inline styles, and so names the whole
// host (a nonce would switch 'unsafe-inline' off); script-src is the chat
// page's, and Trusted Types still allows no policy, so no markup or script
// sink works. connect-src names wss://<serve host> as well as 'self'.
func terminalCSPFor(serveHost string) string {
	own, img, connect := "'self'", "'self'", "'self'"
	if cspHost(serveHost) {
		own, img, connect = serveHost+chatPrefix, serveHost, "'self' wss://"+serveHost
	}
	return "default-src 'none'; script-src " + own + "; style-src " + img + " 'unsafe-inline'; connect-src " + connect + "; " +
		"img-src " + img + "; manifest-src " + img + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; " +
		"require-trusted-types-for 'script'; trusted-types 'none'"
}

// nonceMark stands for the nonce in the embedded documents.
const nonceMark = "@nonce@"

// withNonce is csp for one answer whose own script and style tags carry
// nonce. A module's imports inherit it. The listed paths stay beside it.
func withNonce(csp, nonce string) string {
	csp = strings.Replace(csp, "script-src ", "script-src 'nonce-"+nonce+"' ", 1)
	if strings.Contains(csp, "'unsafe-inline'") {
		return csp // the terminal's style-src, which a nonce would break
	}
	return strings.Replace(csp, "style-src ", "style-src 'nonce-"+nonce+"' ", 1)
}

// chatSWPolicy only turns the literal "/lever/sw.js" into a script URL
// (TestChatPageHasNoMarkupSink pins it).
const chatSWPolicy = "lever-sw"

// cspHost reports whether host can be written into a CSP source as is. An
// IPv6 literal cannot: the grammar has no brackets, and a browser drops a
// source it cannot parse, leaving the page with no script.
func cspHost(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	for _, c := range []byte(host) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == ':':
		default:
			return false
		}
	}
	// At most one colon, before a port: "name:8445", never "fd7a::1" or "https:".
	if name, port, found := strings.Cut(host, ":"); found {
		if name == "" || port == "" || strings.Contains(port, ":") {
			return false
		}
		for _, c := range []byte(port) {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

type chatFile struct {
	contentType string
	body        []byte
	etag        string
}

type chatPage struct {
	csp   string
	files map[string]chatFile
	// terminal is the terminal document, the same bytes for every agent,
	// and termCSP its policy.
	terminal chatFile
	termCSP  string
	// manifests is per tier: a contact's is generic so it names no agent.
	manifests map[string]chatFile

	mu      sync.Mutex
	answers map[string]cachedAnswer // login → its last agent list (agentsAnswerTTL)
	nowFn   func() time.Time
}

// newChatPage panics on a missing embedded file: that is a build fault.
func newChatPage(cfg Config) *chatPage {
	p := &chatPage{csp: chatCSPFor(cfg.ServeHost, cfg.Push != nil), termCSP: terminalCSPFor(cfg.ServeHost),
		files: map[string]chatFile{}, manifests: map[string]chatFile{}}
	file := func(contentType string, body []byte) chatFile {
		sum := sha256.Sum256(body)
		return chatFile{contentType: contentType, body: body, etag: `"` + hex.EncodeToString(sum[:16]) + `"`}
	}
	add := func(route, contentType string, body []byte) { p.files[route] = file(contentType, body) }
	for _, assets := range []map[string]pageAsset{chatAssets, terminalAssets} {
		for route, f := range assets {
			body, err := chatUI.ReadFile(f.name)
			if err != nil {
				panic("remoteproxy: embedded chat page file: " + err.Error())
			}
			add(route, f.contentType, body)
		}
	}
	doc, err := chatUI.ReadFile(terminalDocument)
	if err != nil {
		panic("remoteproxy: embedded terminal document: " + err.Error())
	}
	p.terminal = file("text/html; charset=utf-8", doc)
	if cfg.Push != nil {
		body, err := chatUI.ReadFile("chatui/sw.js")
		if err != nil {
			panic("remoteproxy: embedded service worker: " + err.Error())
		}
		add(chatSWPath, "text/javascript; charset=utf-8", body)
	}
	for tier, name := range map[string]string{config.TierOperator: cmp.Or(cfg.ChatAgent, cfg.Hub), config.TierContact: contactAppName} {
		manifest, err := json.Marshal(chatManifestFor(name))
		if err != nil {
			panic("remoteproxy: chat page manifest: " + err.Error())
		}
		p.manifests[tier] = file("application/manifest+json", manifest)
	}
	return p
}

// contactAppName is generic: the manager may be outside a contact's lists.
const contactAppName = "Chat"

type chatManifest struct {
	Name            string             `json:"name"`
	ShortName       string             `json:"short_name"`
	StartURL        string             `json:"start_url"`
	Scope           string             `json:"scope"`
	Display         string             `json:"display"`
	BackgroundColor string             `json:"background_color"`
	ThemeColor      string             `json:"theme_color"`
	Icons           []chatManifestIcon `json:"icons"`
}

type chatManifestIcon struct {
	Src     string `json:"src"`
	Sizes   string `json:"sizes"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
}

// chatManifestFor names the app after the instance (a config-validated
// [a-z0-9-] token). Colours are chat.css's light ones; chat.html sets the
// dark bar colour, since a manifest has one. Its addresses are relative to
// the manifest's own, so they hold under a front's path prefix. It has no id:
// the default is start_url's address.
func chatManifestFor(instance string) chatManifest {
	short := instance
	if r := []rune(short); len(r) > 12 {
		short = string(r[:12])
	}
	icon := func(src, sizes, purpose string) chatManifestIcon {
		return chatManifestIcon{Src: src, Sizes: sizes, Type: "image/png", Purpose: purpose}
	}
	return chatManifest{
		Name: instance + " · lever", ShortName: short,
		StartURL: "chat", Scope: "./", Display: "standalone",
		BackgroundColor: "#f6f6f4", ThemeColor: "#ffffff",
		Icons: []chatManifestIcon{
			icon("icon-192.png", "192x192", "any"),
			icon("icon-512.png", "512x512", "any"),
			icon("icon-maskable-512.png", "512x512", "maskable"),
		},
	}
}

// serveAsset answers one of the page's own files, or the manifest of the
// login's tier. The route table has already matched the path.
func (g *gate) serveAsset(w http.ResponseWriter, r *http.Request, line *AuditLine, login string) {
	p := r.URL.Path
	f, ok := g.chat.files[p]
	if p == chatManifestPath {
		f, ok = g.chat.manifests[g.tierFor(login)]
	}
	if !ok {
		g.answerChat(w, line, DecisionAllow, http.StatusNotFound, nil, []byte("not found\n"), r)
		return
	}
	if p == chatPagePath {
		g.serveDocument(w, r, line, f, g.chat.csp)
		return
	}
	if _, ok := terminalAssets[p]; ok {
		// No other site may load the terminal's files.
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	}
	g.serveFile(w, r, line, f)
}

// serveTerminal answers the terminal document under its own policy. The
// route has checked the agent's name; the document is the same for every
// agent, and its script reads the name from the URL. An agent that does not
// exist or is not running is refused by the ticket route.
func (g *gate) serveTerminal(w http.ResponseWriter, r *http.Request, line *AuditLine) {
	// A page that opened this one keeps no handle on it.
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	g.serveDocument(w, r, line, g.chat.terminal, g.chat.termCSP)
}

// serveDocument answers an embedded document with a fresh nonce. It has no
// ETag: a 304 would put a new policy on a stored body with the old nonce.
func (g *gate) serveDocument(w http.ResponseWriter, r *http.Request, line *AuditLine, f chatFile, csp string) {
	nonce := rand.Text()
	g.answerChat(w, line, DecisionAllow, http.StatusOK, func() {
		w.Header().Set("Content-Security-Policy", withNonce(csp, nonce))
		w.Header().Set("Content-Type", f.contentType)
		w.Header().Set("Cache-Control", "private, no-cache")
	}, bytes.ReplaceAll(f.body, []byte(nonceMark), []byte(nonce)), r)
}

// serveFile answers one embedded file, or 304 for its ETag.
func (g *gate) serveFile(w http.ResponseWriter, r *http.Request, line *AuditLine, f chatFile) {
	hdr := func() {
		w.Header().Set("Content-Type", f.contentType)
		w.Header().Set("ETag", f.etag)
		// private: the manifest differs per tier. No Vary: the login comes
		// from the front's identity header, and each tier's manifest has
		// its own ETag, so a changed login never gets a stale 304.
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	if etagMatches(r.Header.Get("If-None-Match"), f.etag) {
		g.answerChat(w, line, DecisionAllow, http.StatusNotModified, hdr, nil, r)
		return
	}
	g.answerChat(w, line, DecisionAllow, http.StatusOK, hdr, f.body, r)
}

// etagMatches accepts weak tags: a compressing front weakens the tag.
func etagMatches(header, etag string) bool {
	for _, v := range strings.Split(header, ",") {
		v = strings.TrimSpace(v)
		if v == "*" || strings.TrimPrefix(v, "W/") == etag {
			return true
		}
	}
	return false
}

// answerChat audits and writes one of the proxy's own answers. Every answer
// carries the page's CSP (or, with no page, one that allows nothing), so
// even a 404 text is inert.
func (g *gate) answerChat(w http.ResponseWriter, line *AuditLine, decision Decision, status int, headers func(), body []byte, r *http.Request) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	csp := "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	if g.chat != nil {
		csp = g.chat.csp
	}
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	if headers != nil {
		headers()
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
