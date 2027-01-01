package remoteproxy

import (
	"regexp"
	"slices"
	"strings"
)

// The framed chat: the chat page as another site may show it in a frame,
// for an operator, when remote.chat_origins names that site.
//
//   - /lever/embed/chat: the room list and the rooms.
//   - /lever/embed/chat/{instance}/{agent}: the login's chat with that agent
//     alone. The other site knows the agent, not the room.
//
// It is chat.html without the scripts that make rooms and act on agents, and
// chat.js drops the rest by its address: files to send, dictation,
// notifications, this instance's own terminals, and, unless
// remote.chat_writing is on, the message box. A terminal of another instance
// shows in the framed list and rooms as on the chat page; that instance's
// remote.hub_origins must then name every page around it, the other site too,
// since the browser asks for each of them. That choice is the page's: a request from it is one from the
// chat page. The other site gets no message, no query and no session from the
// frame, and cannot read it. It could cover the frame and lead a click or a
// key into it, which is why writing is a setting of its own.

const (
	chatFramePath = embedPrefix + "chat"
	// unreadPath is the unread signal: an empty page for a hidden frame of
	// the same sites. Its script tells the site around it whether the login
	// has an unread message, and nothing else, by postMessage to the sites of
	// remote.chat_origins alone.
	unreadPath   = embedPrefix + "unread"
	unreadScript = "/lever/embedunread.js"
)

var unreadAssets = map[string]pageAsset{
	unreadScript: {"chatui/embedunread.js", "text/javascript; charset=utf-8"},
}

func (g *gate) chatFramesOn() bool { return len(g.cfg.ChatOrigins) > 0 }

func chatFrameRows() []route {
	on := func(g *gate, _ string) bool { return g.chatFramesOn() }
	return []route{
		{method: "GET", pattern: chatFramePath, act: ActFrame, on: on, serve: func(g *gate, c *call) {
			g.serveChatFrame(c, g.chat.framedAll, g.cfg.frameOrigins()...)
		}},
		{method: "GET", pattern: chatFramePath + "/{instance}/{member}", act: ActFrame, on: on, serve: func(g *gate, c *call) {
			g.serveChatFrame(c, g.chat.framedOne)
		}},
		{method: "GET", pattern: unreadPath, act: ActFrame, on: on, serve: func(g *gate, c *call) {
			prefix, _ := frontPrefix(c.r)
			c.w.Header().Del("X-Frame-Options")
			g.serveFile(c.w, c.r, c.line, g.chat.unread,
				documentCSP(g.cfg.ServeHost, prefix, []string{"/lever/base.js", unreadScript}, strings.Join(g.cfg.ChatOrigins, " "), false))
		}},
		{method: "GET", pattern: unreadScript, act: ActFrame, on: on, serve: func(g *gate, c *call) {
			g.serveAsset(c.w, c.r, c.line, c.login)
		}},
	}
}

// frames are what the page may frame in turn: other instances' terminals.
func (g *gate) serveChatFrame(c *call, f chatFile, frames ...string) {
	prefix, _ := frontPrefix(c.r)
	// frame-ancestors decides; X-Frame-Options cannot name an origin.
	c.w.Header().Del("X-Frame-Options")
	g.serveFile(c.w, c.r, c.line, f, chatCSP(g.cfg.ServeHost, prefix, false, strings.Join(g.cfg.ChatOrigins, " "), frames...))
}

// chatFramePage reports the path of a framed chat or of the unread signal. p
// is the decoded path.
func chatFramePage(p string) bool {
	return p != unreadScript && slices.ContainsFunc(chatFrameRows(), func(r route) bool {
		_, _, ok := matchPattern(r.pattern, p)
		return ok
	})
}

var (
	framedDrops = regexp.MustCompile(`(?m)^<(?:link rel="manifest"|script type="module" src="(?:agentpanel|roomadmin)\.js").*\n`)
	framedFiles = regexp.MustCompile(`(<(?:link|script)[^>]* (?:href|src)=")([a-z0-9.-]+")`)
)

// framedChat is the framed chat's document: page, chat.html, for an address
// up leads from to /lever/. tag is what its policy names.
func framedChat(page []byte, up, tag string) chatFile {
	s := framedDrops.ReplaceAllString(string(page), "")
	s = framedFiles.ReplaceAllString(s, "${1}"+up+"${2}")
	s = strings.Replace(s, "<body>", `<body class="framed">`, 1)
	f := newChatFile("text/html; charset=utf-8", []byte(s))
	f.etag = etagOf([]byte(f.etag + tag))
	return f
}

// frameInfo tells the page of an operator how it may be framed.
type frameInfo struct {
	// Sites are the origins that may frame it: a link to one of them opens in
	// the whole window.
	Sites []string `json:"sites"`
	Write bool     `json:"write,omitempty"`
}
