package remoteproxy

import (
	"net/http"
	"slices"
	"strings"
)

// The framable pages. A hub's page may show an agent of another instance in
// place: that instance serves two small documents that exist only to be
// framed, and only when remote.hub_origins names who may (Config.HubOrigins).
//
//   - /lever/embed/terminal/{agent}: the agent's screen. Its ticket (/watch)
//     opens a socket on which nothing the browser sends reaches the broker
//     (relayTerminal), unless this instance allows typing from those pages
//     (Config.HubTyping).
//   - /lever/embed/panel/{agent}: the agent's state and usage.
//
// A script on the framing page could cover the frame and lead a click into
// it, so without HubTyping neither has a control, only a link to the
// instance's own page in a new tab. The person signs in at this instance as
// on every page of it; the framing page gets no data and no session, and the
// frames read no message, no query and no fragment from it.
//
// The chat page shows this instance's own terminals beside a chat the same
// way: /lever/own/terminal/{agent} is the same document, framed by this
// origin only, with a ticket that may type.
//
// An HTML file of a message is framed by this origin only too, under a policy
// of its own (files.go).
//
// Every other answer keeps frame-ancestors 'none' and X-Frame-Options DENY,
// a refusal of these included.

const (
	embedPrefix       = "/lever/embed/"
	ownTerminalPrefix = "/lever/own/terminal/"
	fileFramePrefix   = "/lever/view/"
)

// What the audit log says of a hub page's ticket and socket: one that only
// watches, and one that may type.
const (
	reasonWatchOnly = "watch-only"
	reasonHubTyping = "hub-typing"
)

// embedDocs are the framable documents, by name, with the scripts each
// loads; the document is chatui/embed<name>.html.
var embedDocs = map[string][]string{
	"terminal": terminalScripts(),
	"panel":    {"/lever/base.js", "/lever/embedpanel.js"},
}

// embedAssets are the details document's own files; the terminal's are
// terminalAssets.
var embedAssets = map[string]pageAsset{
	"/lever/embed.css":     {"chatui/embed.css", "text/css; charset=utf-8"},
	"/lever/embedpanel.js": {"chatui/embedpanel.js", "text/javascript; charset=utf-8"},
}

func embedRows() []route {
	on := func(g *gate, _ string) bool { return len(g.cfg.HubOrigins) > 0 }
	rows := []route{
		{method: "GET", pattern: embedPrefix + "terminal/{agent}", act: ActTerminal, on: on, serve: func(g *gate, c *call) {
			g.serveEmbed(c, "terminal", g.cfg.HubOrigins...)
		}},
		{method: "GET", pattern: embedPrefix + "panel/{agent}", act: ActInfo, on: on, serve: func(g *gate, c *call) {
			g.serveEmbed(c, "panel", g.cfg.HubOrigins...)
		}},
		{method: "POST", pattern: "/lever/api/agents/{agent}/watch", act: ActTerminal, rule: ruleJSON, on: on, serve: func(g *gate, c *call) {
			mark := reasonWatchOnly
			if g.cfg.HubTyping {
				mark = reasonHubTyping
			}
			g.serveTerminalTicket(c.w, c.r, c.line, c.login, c.params["agent"], mark)
		}},
		{method: "GET", pattern: ownTerminalPrefix + "{agent}", act: ActTerminal, serve: func(g *gate, c *call) {
			g.serveEmbed(c, "terminal", "'self'")
		}},
	}
	for p := range embedAssets {
		rows = append(rows, route{method: "GET", pattern: p, act: ActTerminal, on: on, serve: func(g *gate, c *call) {
			g.serveAsset(c.w, c.r, c.line, c.login)
		}})
	}
	return rows
}

// serveEmbed answers a framable document: the one answer that names who may
// frame it.
func (g *gate) serveEmbed(c *call, name string, ancestors ...string) {
	c.line.Agent = c.params["agent"]
	prefix, _ := frontPrefix(c.r)
	// frame-ancestors decides; X-Frame-Options cannot name an origin.
	if slices.Equal(ancestors, []string{"'self'"}) {
		c.w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	} else {
		c.w.Header().Del("X-Frame-Options")
	}
	g.serveFile(c.w, c.r, c.line, g.chat.embeds[name],
		documentCSP(g.cfg.ServeHost, prefix, embedDocs[name], strings.Join(ancestors, " "), name == "terminal"))
}

// embedNavigation admits the load of a framable document into a frame of
// another site's page: a GET with no Origin, Sec-Fetch-Mode navigate and
// Sec-Fetch-Dest iframe exactly. A navigation does not say who frames it:
// the browser enforces that, by the document's frame-ancestors. The
// document's own requests are same-origin and meet the strict rule.
func (g *gate) embedNavigation(r *http.Request) bool {
	one := func(name string, want ...string) bool {
		v := r.Header.Values(name)
		return len(v) == 1 && slices.Contains(want, strings.ToLower(v[0]))
	}
	return (len(g.cfg.HubOrigins) > 0 && embedPage(r.URL.Path) || g.chatFramesOn() && chatFramePage(r.URL.Path)) &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		len(r.Header.Values("Origin")) == 0 &&
		one("Sec-Fetch-Site", "cross-site", "same-site") &&
		one("Sec-Fetch-Mode", "navigate") && one("Sec-Fetch-Dest", "iframe")
}

// embedPage reports the path of a framable document. p is the decoded path.
func embedPage(p string) bool {
	rest, ok := strings.CutPrefix(p, embedPrefix)
	name, agent, _ := strings.Cut(rest, "/")
	_, known := embedDocs[name]
	return ok && known && agentNameRE.MatchString(agent)
}

// frameSources are what the chat page may frame, for its policy: this
// instance's own terminals when it has any, a page file of a message when
// files are on, and the pinned instances whose framable pages it shows.
func (g *gate) frameSources(prefix string) []string {
	var out []string
	own := func(on bool, path string) {
		src := "'self'"
		if cspHost(g.cfg.ServeHost) {
			src = g.cfg.ServeHost + prefix + path
		}
		if on && !slices.Contains(out, src) {
			out = append(out, src)
		}
	}
	own(g.cfg.Terminal != nil, ownTerminalPrefix)
	own(g.cfg.Files != nil, fileFramePrefix)
	return append(out, g.cfg.frameOrigins()...)
}

// frameOrigins are the pinned instances whose framable pages this page may
// show.
func (c Config) frameOrigins() []string {
	var out []string
	for _, p := range c.Peers {
		if p.Frames {
			out = append(out, p.URL)
		}
	}
	return out
}
