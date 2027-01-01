package remoteproxy

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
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
//go:embed chatui/chat.html chatui/chat.css chatui/base.js chatui/chat.js chatui/chatcore.js chatui/sidecol.js chatui/agentpanel.js chatui/roomadmin.js chatui/sw.js chatui/*.png
//go:embed chatui/attach.js chatui/fileview.js chatui/file.html chatui/file.js
//go:embed chatui/farview.js chatui/embedterminal.html chatui/embedpanel.html chatui/embedpanel.js chatui/embed.css chatui/embedunread.html chatui/embedunread.js
//go:embed chatui/terminal.html chatui/terminal.css chatui/terminal.js
//go:embed chatui/vendor/xterm/xterm.js chatui/vendor/xterm/xterm.css chatui/vendor/xterm/LICENSE
var chatUI embed.FS

const (
	chatPrefix       = "/lever/"
	chatPagePath     = "/lever/chat"
	chatAgentsPath   = "/lever/api/agents"
	chatManifestPath = "/lever/manifest.webmanifest"
)

// chatCSPFor is the page's policy: scripts only by the names of the page's
// own files, style and manifest only from lever's own /lever/ path,
// connections only to its own origin, nothing inline, no frame, no form
// target. So no answer of /lever/api/, a download among them, can be loaded
// as a script, whatever its type. A serveHost the policy cannot name (cspHost)
// falls back to 'self'. Opened under any name but base_url's host, the page's
// own files are blocked; those names are not for a browser.
//
// prefix is the front's (frontPrefix), "" for none: the page's files are then
// at <prefix>/lever/ and nowhere else.
//
// With push on, worker-src names the worker's file and Trusted Types allows exactly
// lever-sw, whose only output is the literal worker URL, because
// serviceWorker.register is a script-URL sink.
//
// frames are the sources the page may show in a frame (frameSources); with
// none it may frame nothing.
func chatCSPFor(serveHost, prefix string, push bool, frames ...string) string {
	return chatCSP(serveHost, prefix, push, "'none'", frames...)
}

// chatCSP is chatCSPFor's policy for a page that ancestors may frame.
func chatCSP(serveHost, prefix string, push bool, ancestors string, frames ...string) string {
	own, img := "'self'", "'self'"
	if cspHost(serveHost) {
		own, img = serveHost+prefix+chatPrefix, serveHost+prefix+chatPrefix
	}
	worker, tt, frame := "", "'none'", ""
	if len(frames) > 0 {
		frame = "frame-src " + strings.Join(frames, " ") + "; "
	}
	if push {
		worker, tt = "worker-src "+scriptSources(serveHost, prefix, chatSWPath)+"; ", chatSWPolicy
	}
	// Trusted Types with no policy allowed makes every markup or script sink
	// throw: a second guard on the same rule.
	return "default-src 'none'; script-src " + scriptSources(serveHost, prefix, scriptPaths(chatAssets)...) + "; style-src " + own + "; connect-src 'self'; " +
		"img-src " + img + "; manifest-src " + own + "; " + frame + worker + "base-uri 'none'; form-action 'none'; frame-ancestors " + ancestors + "; " +
		"require-trusted-types-for 'script'; trusted-types " + tt
}

// terminalCSPFor is the terminal document's policy (4.4, and spike S1 in
// the plan's section 15): the chat page's with push off, and three changes.
// style-src adds 'unsafe-inline', because xterm.js draws its colours and
// cell sizes with style elements and inline styles; script-src names the
// terminal's scripts and not the chat page's; Trusted Types still allows no policy, so no markup or script
// sink works. connect-src names wss://<serve host> as well as 'self'.
func terminalCSPFor(serveHost, prefix string) string {
	return documentCSP(serveHost, prefix, terminalScripts(), "'none'", true)
}

// documentCSP is terminalCSPFor's policy for a document of these scripts that
// ancestors may frame; inline allows xterm.js its inline styles.
func documentCSP(serveHost, prefix string, scripts []string, ancestors string, inline bool) string {
	style := ""
	if inline {
		style = " 'unsafe-inline'"
	}
	own, img, connect := "'self'", "'self'", "'self'"
	if cspHost(serveHost) {
		own, img, connect = serveHost+prefix+chatPrefix, serveHost+prefix+chatPrefix, "'self' wss://"+serveHost
	}
	return "default-src 'none'; script-src " + scriptSources(serveHost, prefix, scripts...) + "; style-src " + own + style + "; connect-src " + connect + "; " +
		"img-src " + img + "; manifest-src " + own + "; base-uri 'none'; form-action 'none'; frame-ancestors " + ancestors + "; " +
		"require-trusted-types-for 'script'; trusted-types 'none'"
}

// scriptPaths are the scripts among assets, sorted. A script a page loads or
// imports is served, so a new one is in the policy without another edit.
func scriptPaths(assets map[string]pageAsset) []string {
	var out []string
	for p, a := range assets {
		if strings.HasPrefix(a.contentType, "text/javascript") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// terminalScripts are the terminal document's scripts: its own files, and
// base.js, which it shares with the chat page and imports.
func terminalScripts() []string {
	out := append(scriptPaths(terminalAssets), "/lever/base.js")
	slices.Sort(out)
	return out
}

// scriptSources names each path on serveHost, under the front's prefix, as a CSP source: a source with
// no trailing slash matches that file only.
func scriptSources(serveHost, prefix string, paths ...string) string {
	if !cspHost(serveHost) {
		return "'self'"
	}
	var out []string
	for _, p := range paths {
		out = append(out, serveHost+prefix+p)
	}
	return strings.Join(out, " ")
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
	files map[string]chatFile
	// terminal is the terminal document, the same bytes for every agent.
	terminal chatFile
	// filePage is the page of one file (files.go).
	filePage chatFile
	// embeds are the framable documents by name (embed.go).
	embeds map[string]chatFile
	// framedAll and framedOne are the framed chat's documents (embedchat.go).
	framedAll, framedOne chatFile
	// unread is the unread signal's document (embedchat.go).
	unread chatFile

	mu      sync.Mutex
	answers map[string]cachedAnswer // login → its last agent list (agentsAnswerTTL)
	nowFn   func() time.Time
}

// newChatPage panics on a missing embedded file: that is a build fault.
func newChatPage(cfg Config) *chatPage {
	p := &chatPage{files: map[string]chatFile{}}
	add := func(route, contentType string, body []byte) { p.files[route] = newChatFile(contentType, body) }
	for _, assets := range []map[string]pageAsset{chatAssets, filePageAssets, terminalAssets, embedAssets, unreadAssets} {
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
	// A browser keeps a stored answer's policy on a 304, so what the policy
	// names is in the tag.
	if frames := cfg.frameOrigins(); len(frames) > 0 || cfg.Terminal != nil || cfg.Files != nil {
		f := p.files[chatPagePath]
		f.etag = etagOf([]byte(fmt.Sprint(f.etag, cfg.Terminal != nil, cfg.Files != nil, frames)))
		p.files[chatPagePath] = f
	}
	p.terminal = newChatFile("text/html; charset=utf-8", doc)
	if doc, err := chatUI.ReadFile(fileDocument); err == nil {
		p.filePage = newChatFile("text/html; charset=utf-8", doc)
	}
	p.embeds = map[string]chatFile{}
	for name := range embedDocs {
		body, err := chatUI.ReadFile("chatui/embed" + name + ".html")
		if err != nil {
			panic("remoteproxy: embedded frame document: " + err.Error())
		}
		f := newChatFile("text/html; charset=utf-8", body)
		f.etag = etagOf([]byte(f.etag + strings.Join(cfg.HubOrigins, " ")))
		p.embeds[name] = f
	}
	tag := strings.Join(cfg.ChatOrigins, " ")
	p.framedAll, p.framedOne = framedChat(p.files[chatPagePath].body, "../", fmt.Sprint(tag, cfg.frameOrigins())), framedChat(p.files[chatPagePath].body, "../../../", tag)
	signal, err := chatUI.ReadFile("chatui/embedunread.html")
	if err != nil {
		panic("remoteproxy: embedded unread document: " + err.Error())
	}
	p.unread = newChatFile("text/html; charset=utf-8", bytes.Replace(signal, []byte("SITES"), []byte(html.EscapeString(tag)), 1))
	if cfg.Push != nil {
		body, err := chatUI.ReadFile("chatui/sw.js")
		if err != nil {
			panic("remoteproxy: embedded service worker: " + err.Error())
		}
		add(chatSWPath, "text/javascript; charset=utf-8", body)
	}
	return p
}

func newChatFile(contentType string, body []byte) chatFile {
	return chatFile{contentType: contentType, body: body, etag: etagOf(body)}
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// contactAppName is generic: the manager may be outside a contact's lists.
const contactAppName = "Chat"

type chatManifest struct {
	Name            string             `json:"name"`
	ShortName       string             `json:"short_name"`
	ID              string             `json:"id"`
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
// dark bar colour, since a manifest has one. Under a front's prefix the app is
// that prefix's own.
func chatManifestFor(instance, prefix string) chatManifest {
	short := instance
	if r := []rune(short); len(r) > 12 {
		short = string(r[:12])
	}
	icon := func(src, sizes, purpose string) chatManifestIcon {
		return chatManifestIcon{Src: prefix + chatPrefix + src, Sizes: sizes, Type: "image/png", Purpose: purpose}
	}
	return chatManifest{
		Name: instance + " · lever", ShortName: short,
		ID: prefix + chatPagePath, StartURL: prefix + chatPagePath, Scope: prefix + chatPrefix, Display: "standalone",
		BackgroundColor: "#12383b", ThemeColor: "#12383b",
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
		// A contact's is generic, so it names no agent.
		name := contactAppName
		if g.tierFor(login) == config.TierOperator {
			name = cmp.Or(g.cfg.ChatAgent, g.cfg.Hub)
		}
		prefix, _ := frontPrefix(r)
		body, err := json.Marshal(chatManifestFor(name, prefix))
		f, ok = newChatFile("application/manifest+json", body), err == nil
	}
	if !ok {
		g.answerChat(w, line, DecisionAllow, http.StatusNotFound, nil, []byte("not found\n"), r)
		return
	}
	g.serveFile(w, r, line, f, "")
}

// serveTerminal answers the terminal document under its own policy. The
// route has checked the agent's name; the document is the same for every
// agent, and its script reads the name from the URL. An agent that does not
// exist or is not running is refused by the ticket route.
func (g *gate) serveTerminal(w http.ResponseWriter, r *http.Request, line *AuditLine) {
	// A page that opened this one keeps no handle on it.
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	prefix, _ := frontPrefix(r)
	g.serveFile(w, r, line, g.chat.terminal, terminalCSPFor(g.cfg.ServeHost, prefix))
}

// serveFile answers one embedded file, or 304 for its ETag. csp, when set,
// replaces the chat page's policy. The policy names the front's prefix, so
// the ETag does too: a stored answer is never confirmed under another policy.
func (g *gate) serveFile(w http.ResponseWriter, r *http.Request, line *AuditLine, f chatFile, csp string) {
	etag := f.etag
	if prefix, _ := frontPrefix(r); prefix != "" {
		etag = etagOf([]byte(etag + prefix))
	}
	hdr := func() {
		if csp != "" {
			w.Header().Set("Content-Security-Policy", csp)
		}
		w.Header().Set("Content-Type", f.contentType)
		w.Header().Set("ETag", etag)
		// private: the manifest differs per tier. No Vary: the login comes
		// from the front's identity header, and each tier's manifest has
		// its own ETag, so a changed login never gets a stale 304.
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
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

// setPolicy sets the policy of an answer to r: the chat page's, or with no
// page one that allows nothing. There is no push under a front's prefix, so
// that policy names no worker. Vary is set only with a prefix.
func (g *gate) setPolicy(h http.Header, r *http.Request) {
	csp := inertCSP
	if g.chat != nil {
		prefix, _ := frontPrefix(r)
		csp = chatCSPFor(g.cfg.ServeHost, prefix, g.cfg.Push != nil && prefix == "", g.frameSources(prefix)...)
		if prefix != "" {
			h.Set("Vary", prefixHeader)
		}
	}
	h.Set("Content-Security-Policy", csp)
}

// answerChat audits and writes one of the proxy's own answers. Every answer
// carries the page's CSP (or, with no page, one that allows nothing) and
// hardenHeaders' others, so even a 404 text is inert.
func (g *gate) answerChat(w http.ResponseWriter, line *AuditLine, decision Decision, status int, headers func(), body []byte, r *http.Request) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	g.setPolicy(h, r)
	if headers != nil {
		headers()
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
