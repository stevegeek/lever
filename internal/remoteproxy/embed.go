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
//   - /lever/embed/terminal/{agent}: the agent's screen, watch only. Its
//     ticket (/watch) opens a socket on which nothing the browser sends
//     reaches the broker (relayTerminal).
//   - /lever/embed/panel/{agent}: the agent's state, usage and file names.
//
// Neither has a control: a script on the framing page could cover the frame
// and lead a click into it. Each has one link, to the instance's own page in
// a new tab. The person signs in at this instance as on every page of it; the
// framing page gets no data and no session, and the frames read no message,
// no query and no fragment from it.
//
// Every other answer keeps frame-ancestors 'none' and X-Frame-Options DENY,
// a refusal of these two included.

const embedPrefix = "/lever/embed/"

// reasonWatchOnly marks, in the audit log, a ticket and a socket that only
// watch.
const reasonWatchOnly = "watch-only"

// embedDocs are the framable documents, by name, with the scripts each
// loads; the document is chatui/embed<name>.html.
var embedDocs = map[string][]string{
	"terminal": {"/lever/base.js", "/lever/embedterm.js", "/lever/vendor/xterm/xterm.js"},
	"panel":    {"/lever/base.js", "/lever/embedpanel.js"},
}

// embedAssets are the framable documents' own files.
var embedAssets = map[string]pageAsset{
	"/lever/embed.css":     {"chatui/embed.css", "text/css; charset=utf-8"},
	"/lever/embedterm.js":  {"chatui/embedterm.js", "text/javascript; charset=utf-8"},
	"/lever/embedpanel.js": {"chatui/embedpanel.js", "text/javascript; charset=utf-8"},
}

func embedRows() []route {
	on := func(g *gate, _ string) bool { return len(g.cfg.HubOrigins) > 0 }
	rows := []route{
		{method: "GET", pattern: embedPrefix + "terminal/{agent}", act: ActTerminal, on: on, serve: serveEmbed("terminal")},
		{method: "GET", pattern: embedPrefix + "panel/{agent}", act: ActInfo, on: on, serve: serveEmbed("panel")},
		{method: "POST", pattern: "/lever/api/agents/{agent}/watch", act: ActTerminal, rule: ruleJSON, on: on, serve: func(g *gate, c *call) {
			g.serveTerminalTicket(c.w, c.r, c.line, c.login, c.params["agent"], true)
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
func serveEmbed(name string) func(g *gate, c *call) {
	return func(g *gate, c *call) {
		c.line.Agent = c.params["agent"]
		prefix, _ := frontPrefix(c.r)
		// frame-ancestors decides; X-Frame-Options cannot name an origin.
		c.w.Header().Del("X-Frame-Options")
		g.serveFile(c.w, c.r, c.line, g.chat.embeds[name],
			documentCSP(g.cfg.ServeHost, prefix, embedDocs[name], strings.Join(g.cfg.HubOrigins, " "), name == "terminal"))
	}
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
	return len(g.cfg.HubOrigins) > 0 &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		len(r.Header.Values("Origin")) == 0 &&
		one("Sec-Fetch-Site", "cross-site", "same-site") &&
		one("Sec-Fetch-Mode", "navigate") && one("Sec-Fetch-Dest", "iframe") &&
		embedPage(r.URL.Path)
}

// embedPage reports the path of a framable document. p is the decoded path.
func embedPage(p string) bool {
	rest, ok := strings.CutPrefix(p, embedPrefix)
	name, agent, _ := strings.Cut(rest, "/")
	_, known := embedDocs[name]
	return ok && known && agentNameRE.MatchString(agent)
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
