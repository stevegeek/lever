package remoteproxy

import (
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// The route table. Every /lever/ route of the web side is one row here, with
// its action and its write rule, and nothing else is served: "/" redirects
// to the chat page, any other path outside /lever/ and any /lever/ path that
// is not a row is a 404. Every row has a handler (TestRouteTable).
//
// One function decides who may take a route, authorize(login, action,
// agent): it reads lever.yaml (AllowedUsers and Contacts) and denies by
// default. One function decides whether a request that changes something is
// well formed, checkWrite. TestRouteTable fails on a row without an action,
// an action without a rule, or a write that skips a check.

// Action is what a route does, as authorize judges it.
type Action string

const (
	ActPage      Action = "page"        // the page, its assets, the manifest, the stable agent links
	ActChat      Action = "chat"        // rooms, messages, read marks, events, the agent list: the broker decides
	ActFrame     Action = "chat-frame"  // the chat page in another site's frame
	ActLive      Action = "live"        // an agent's live output
	ActInfo      Action = "info"        // an agent's info
	ActTerminal  Action = "terminal"    // the web terminal: watch and type
	ActLifecycle Action = "lifecycle"   // start, suspend, restart, stop, new conversation
	ActRoomEdit  Action = "rooms-admin" // make a room, add or remove a member, delete a room, clear its history
	ActSpawn     Action = "spawn"       // the template list, start an agent
	ActFiles     Action = "files"       // the files of messages: the broker decides
	ActVoice     Action = "voice"       // dictation and read-aloud
	ActPush      Action = "push"        // Web Push subscriptions
	ActWake      Action = "wake"        // resume a sleeping worker
	ActAudit     Action = "audit"       // the audit log (no route reads it yet)
)

// actionRule is which tiers may take an action. listedAgent: a contact may
// take it only for an agent in its agents: list.
type actionRule struct {
	operator, contact, listedAgent bool
}

// actionRules holds every Action. A missing one is denied (and fails
// TestRouteTable).
var actionRules = map[Action]actionRule{
	ActPage:      {operator: true, contact: true},
	ActChat:      {operator: true, contact: true},
	ActFiles:     {operator: true, contact: true},
	ActVoice:     {operator: true, contact: true},
	ActPush:      {operator: true, contact: true},
	ActWake:      {operator: true, contact: true, listedAgent: true},
	ActFrame:     {operator: true},
	ActLive:      {operator: true},
	ActInfo:      {operator: true},
	ActTerminal:  {operator: true},
	ActLifecycle: {operator: true},
	ActRoomEdit:  {operator: true},
	ActSpawn:     {operator: true},
	ActAudit:     {operator: true},
}

// authorize reports whether login may take act, on agent when one is named.
// It is the only place a route's tier is decided. A login outside
// AllowedUsers, a login of neither tier (Operators, Contacts), an unknown
// action and an empty login are refused: no route falls back to an unnamed
// or default operator. A contact's listedAgent action needs a named agent of
// its list. The broker decides again on every route that reaches it.
func (g *gate) authorize(login string, act Action, agent string) bool {
	if login == "" || !slices.Contains(g.cfg.AllowedUsers, login) {
		return false
	}
	rule, ok := actionRules[act]
	if !ok {
		return false
	}
	switch g.tierFor(login) {
	case config.TierOperator:
		return rule.operator
	case config.TierContact:
		if !rule.contact {
			return false
		}
		return !rule.listedAgent || agent != "" && slices.Contains(g.cfg.Contacts[login], agent)
	}
	return false
}

// writeRule is how a route may change something.
type writeRule int

const (
	// ruleRead: GET (and HEAD); changes nothing.
	ruleRead writeRule = iota
	// ruleJSON: POST or DELETE, sameOriginWrite, and a body, when there is
	// one, of application/json within the row's maxBody (defaultWriteBody).
	ruleJSON
	// ruleUpload: a file for a message. POST and sameOriginWrite here;
	// the handler checks its multipart body, its size and its own header.
	ruleUpload
	// ruleAudio: a dictation clip. POST and sameOriginWrite here; the
	// handler checks its audio type, its size and its own header.
	ruleAudio
	// ruleSocket: the terminal's WebSocket, the one GET with an effect.
	// Exactly one Origin, the serve origin, and Sec-Fetch-Site same-origin
	// when sent; its handler adds the ticket (4.4).
	ruleSocket
)

// defaultWriteBody bounds a JSON body.
const defaultWriteBody = 64 << 10

// route is one row. A pattern is split on "/": a segment in braces is a
// wildcard checked by segmentOK, every other segment is literal.
type route struct {
	method  string // GET (HEAD too), POST or DELETE
	pattern string
	act     Action
	rule    writeRule
	// maxBody overrides defaultWriteBody for a ruleJSON row.
	maxBody int64
	// chatRead marks a read the broker answers from the rooms: the login's
	// chat read limits apply (limits.go).
	chatRead bool
	// on, when set, says whether the feature behind the row is on; off, the
	// row is a 404.
	on func(g *gate, login string) bool
	// serve answers the request. Every row has one (TestRouteTable).
	serve func(g *gate, c *call)
	// denied, when set, answers authorize's refusal in the handler's own
	// words, so a refused agent reads as one that does not exist.
	denied func(g *gate, c *call)
}

// call is one request that passed every check.
type call struct {
	w     http.ResponseWriter
	r     *http.Request
	line  *AuditLine
	login string
	// params are the wildcard values, by name without braces.
	params map[string]string
	// framed: a checked load of an HTML file into its frame (files.go).
	framed bool
}

func (c *call) viewer(g *gate) viewer { return g.viewerFor(c.r.Context(), c.login) }

// pageAsset is one embedded file and its type.
type pageAsset struct{ name, contentType string }

// chatAssets are the page's embedded files by route.
var chatAssets = map[string]pageAsset{
	chatPagePath:                   {"chatui/chat.html", "text/html; charset=utf-8"},
	"/lever/attach.js":             {"chatui/attach.js", "text/javascript; charset=utf-8"},
	"/lever/fileview.js":           {"chatui/fileview.js", "text/javascript; charset=utf-8"},
	"/lever/sidecol.js":            {"chatui/sidecol.js", "text/javascript; charset=utf-8"},
	"/lever/chat.css":              {"chatui/chat.css", "text/css; charset=utf-8"},
	"/lever/base.js":               {"chatui/base.js", "text/javascript; charset=utf-8"},
	"/lever/chat.js":               {"chatui/chat.js", "text/javascript; charset=utf-8"},
	"/lever/chatcore.js":           {"chatui/chatcore.js", "text/javascript; charset=utf-8"},
	"/lever/farview.js":            {"chatui/farview.js", "text/javascript; charset=utf-8"},
	"/lever/agentpanel.js":         {"chatui/agentpanel.js", "text/javascript; charset=utf-8"},
	"/lever/roomadmin.js":          {"chatui/roomadmin.js", "text/javascript; charset=utf-8"},
	"/lever/icon-192.png":          {"chatui/icon-192.png", "image/png"},
	"/lever/icon-512.png":          {"chatui/icon-512.png", "image/png"},
	"/lever/icon-maskable-512.png": {"chatui/icon-maskable-512.png", "image/png"},
	"/lever/apple-touch-icon.png":  {"chatui/apple-touch-icon.png", "image/png"},
}

// filePageAssets are the own files of the page of one file
// (chatui/file.html); the rest it loads is the chat page's.
var filePageAssets = map[string]pageAsset{
	"/lever/file.js": {"chatui/file.js", "text/javascript; charset=utf-8"},
}

// terminalDocument is the terminal page, served at terminalPrefix + agent.
const (
	terminalDocument = "chatui/terminal.html"
	terminalPrefix   = "/lever/terminal/"
)

// terminalAssets are the terminal document's files by route: its own script
// and style, and the vendored xterm.js (@xterm/xterm 6.0.0, unmodified, MIT;
// TestTerminalVendoredFiles pins it). They are an operator's only, as the
// terminal is.
var terminalAssets = map[string]pageAsset{
	"/lever/terminal.js":            {"chatui/terminal.js", "text/javascript; charset=utf-8"},
	"/lever/terminal.css":           {"chatui/terminal.css", "text/css; charset=utf-8"},
	"/lever/vendor/xterm/xterm.js":  {"chatui/vendor/xterm/xterm.js", "text/javascript; charset=utf-8"},
	"/lever/vendor/xterm/xterm.css": {"chatui/vendor/xterm/xterm.css", "text/css; charset=utf-8"},
	"/lever/vendor/xterm/LICENSE":   {"chatui/vendor/xterm/LICENSE", "text/plain; charset=utf-8"},
}

// routeRows is every /lever/ route of the web side.
func routeRows() []route {
	asset := func(g *gate, c *call) { g.serveAsset(c.w, c.r, c.line, c.login) }
	pushOn := func(g *gate, _ string) bool { return g.push != nil }
	rows := []route{
		{method: "GET", pattern: chatManifestPath, act: ActPage, serve: asset},
		{method: "GET", pattern: chatSWPath, act: ActPage, on: pushOn, serve: asset},
		{method: "GET", pattern: "/lever/go/{name}/chat", act: ActPage, serve: func(g *gate, c *call) {
			g.serveGo(c.w, c.r, c.line, c.viewer(g), c.params["name"], "chat")
		}},
		{method: "GET", pattern: "/lever/go/{name}/terminal", act: ActPage, serve: func(g *gate, c *call) {
			g.serveGo(c.w, c.r, c.line, c.viewer(g), c.params["name"], "terminal")
		}},

		// Chat. The broker decides who reads and posts where.
		{method: "GET", pattern: chatAgentsPath, act: ActChat, serve: func(g *gate, c *call) {
			g.serveAgents(c.w, c.r, c.line, c.viewer(g))
		}},
		{method: "GET", pattern: chatEventsPath, act: ActChat, serve: func(g *gate, c *call) {
			g.serveEvents(c.w, c.r, c.line, c.viewer(g))
		}},
		{method: "GET", pattern: "/lever/api/rooms", act: ActChat, chatRead: true, serve: (*gate).serveRooms},
		{method: "GET", pattern: "/lever/api/rooms/{room}/messages", act: ActChat, chatRead: true, serve: (*gate).serveRoomHistory},
		{method: "GET", pattern: "/lever/api/rooms/{room}/notes", act: ActChat, chatRead: true, on: (*gate).hooksOn, serve: (*gate).serveRoomNotes},
		{method: "POST", pattern: "/lever/api/rooms/{room}/messages", act: ActChat, rule: ruleJSON, maxBody: chatPostLimit, serve: (*gate).serveRoomPost},
		{method: "POST", pattern: "/lever/api/rooms/{room}/read", act: ActChat, rule: ruleJSON, serve: (*gate).serveRoomRead},

		// Rooms made on the page.
		{method: "POST", pattern: "/lever/api/rooms", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomCreate},
		{method: "GET", pattern: "/lever/api/rooms/candidates", act: ActRoomEdit, serve: serveRoomCandidates},
		{method: "GET", pattern: "/lever/api/rooms/instances", act: ActRoomEdit, serve: serveRoomInstances},
		{method: "POST", pattern: "/lever/api/rooms/{room}/members", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomMember(true)},
		{method: "POST", pattern: "/lever/api/rooms/{room}/members/remove", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomMember(false)},
		{method: "POST", pattern: "/lever/api/rooms/{room}/name", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomRename},
		{method: "POST", pattern: "/lever/api/rooms/{room}/clear", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomClear},
		{method: "DELETE", pattern: "/lever/api/rooms/{room}", act: ActRoomEdit, rule: ruleJSON, serve: serveRoomDelete},

		// Starting an agent from a template.
		{method: "GET", pattern: "/lever/api/templates", act: ActSpawn, serve: serveTemplates},
		{method: "POST", pattern: chatAgentsPath, act: ActSpawn, rule: ruleJSON, maxBody: spawnBodyLimit, serve: serveSpawn},

		// One agent.
		{method: "POST", pattern: "/lever/api/agents/{agent}/wake", act: ActWake, rule: ruleJSON, serve: func(g *gate, c *call) {
			g.serveWake(c.w, c.r, c.line, c.viewer(g), c.params["agent"])
		}, denied: func(g *gate, c *call) {
			c.line.Reason = "not-allowed"
			g.answerWakeJSON(c.w, c.r, c.line, DecisionDenyWake, http.StatusForbidden, map[string]string{"error": "not-allowed"})
		}},
		{method: "GET", pattern: "/lever/api/agents/{agent}/info", act: ActInfo, serve: func(g *gate, c *call) {
			g.serveInfo(c.w, c.r, c.line, c.viewer(g), c.params["agent"])
		}},
		{method: "GET", pattern: "/lever/api/agents/{agent}/live", act: ActLive, serve: func(g *gate, c *call) {
			g.serveLive(c.w, c.r, c.line, c.login, c.params["agent"])
		}},
		{method: "POST", pattern: "/lever/api/agents/{agent}/terminal", act: ActTerminal, rule: ruleJSON, serve: func(g *gate, c *call) {
			g.serveTerminalTicket(c.w, c.r, c.line, c.login, c.params["agent"], "")
		}},
		{method: "GET", pattern: "/lever/api/agents/{agent}/terminal/history", act: ActTerminal, serve: func(g *gate, c *call) {
			g.serveTerminalHistory(c.w, c.r, c.line, c.login, c.params["agent"])
		}},
		{method: "GET", pattern: "/lever/api/agents/{agent}/terminal/ws", act: ActTerminal, rule: ruleSocket, serve: func(g *gate, c *call) {
			g.serveTerminalSocket(c.w, c.r, c.line, c.login, c.params["agent"])
		}},
		{method: "GET", pattern: terminalPrefix + "{agent}", act: ActTerminal, serve: func(g *gate, c *call) {
			g.serveTerminal(c.w, c.r, c.line)
		}},
		// The status of a run the lifecycle and new-conversation rows start
		// (4.5, 4.6), polled with the run's id: the manager's status route
		// under its new name.
		{method: "POST", pattern: "/lever/api/agents/{agent}/status", act: ActLifecycle, rule: ruleJSON, serve: func(g *gate, c *call) {
			g.serveLifecycleStatus(c.w, c.r, c.line, c.viewer(g), c.params["agent"], DecisionLifecycleStatus)
		}},

		// The files of messages. Each handler answers "off" itself.
		{method: "POST", pattern: "/lever/api/rooms/{room}/files", act: ActFiles, rule: ruleUpload, serve: (*gate).serveUpload},
		{method: "DELETE", pattern: "/lever/api/rooms/{room}/files/{file}", act: ActFiles, rule: ruleJSON, serve: (*gate).serveUploadDrop},
		{method: "GET", pattern: "/lever/api/rooms/{room}/messages/{message}/files/{n}", act: ActFiles, serve: (*gate).serveDownload},
		{method: "GET", pattern: "/lever/api/rooms/{room}/messages/{message}/files/{n}/view", act: ActFiles, serve: (*gate).serveView},
		{method: "GET", pattern: fileFramePrefix + "{room}/{message}/{n}", act: ActFiles, serve: (*gate).serveFrame},
		{method: "GET", pattern: "/lever/file/{room}/{message}/{n}", act: ActFiles, serve: (*gate).serveFilePage},

		// Voice and push, each behind its switch.
		{method: "POST", pattern: voicePath, act: ActVoice, rule: ruleAudio, on: func(g *gate, _ string) bool { return g.voice != nil },
			serve: func(g *gate, c *call) { g.serveVoice(c.w, c.r, c.line, c.viewer(g)) }},
		{method: "POST", pattern: speakPath, act: ActVoice, rule: ruleJSON, on: func(g *gate, _ string) bool { return g.speak != nil },
			serve: func(g *gate, c *call) { g.serveSpeak(c.w, c.r, c.line, c.viewer(g)) }},
		{method: "GET", pattern: pushKeyPath, act: ActPush, on: pushOn, serve: push(pushKeyPath)},
		{method: "POST", pattern: pushSubsPath, act: ActPush, rule: ruleJSON, on: pushOn, serve: push(pushSubsPath)},
		{method: "DELETE", pattern: pushSubsPath, act: ActPush, rule: ruleJSON, on: pushOn, serve: push(pushSubsPath)},
	}
	for _, verb := range []string{"start", "suspend", "restart", "stop", "new-conversation"} {
		rows = append(rows, route{method: "POST", pattern: "/lever/api/agents/{agent}/" + verb, act: ActLifecycle, rule: ruleJSON, serve: lifecycle(verb)})
	}
	rows = append(rows, embedRows()...)
	rows = append(rows, chatFrameRows()...)
	for p := range chatAssets {
		rows = append(rows, route{method: "GET", pattern: p, act: ActPage, serve: asset})
	}
	for p := range filePageAssets {
		rows = append(rows, route{method: "GET", pattern: p, act: ActPage, serve: asset})
	}
	for p := range terminalAssets {
		rows = append(rows, route{method: "GET", pattern: p, act: ActTerminal, serve: asset})
	}
	return rows
}

func lifecycle(verb string) func(g *gate, c *call) {
	return func(g *gate, c *call) {
		g.serveLifecycle(c.w, c.r, c.line, c.viewer(g), c.params["agent"], verb)
	}
}

func push(p string) func(g *gate, c *call) {
	return func(g *gate, c *call) { g.servePush(c.w, c.r, c.line, c.viewer(g), p) }
}

type routeTable struct{ rows []route }

// newRouteTable is every row, or for a hub only the rows hubRow keeps: the
// others do not exist on a hub, so their paths are a 404.
func newRouteTable(hub bool) *routeTable {
	rows := routeRows()
	if hub {
		rows = slices.DeleteFunc(rows, func(r route) bool { return !hubRow(r) })
	}
	return &routeTable{rows: rows}
}

// uploadIDRE is the id of a file put aside.
var uploadIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// segmentOK checks one wildcard value. Names are agent names; a room is
// checked by its own package, so here it is only bounded to printable ASCII.
func segmentOK(name, v string) bool {
	switch name {
	case "instance":
		return ids.ValidInstance(v)
	case "agent", "name", "member":
		return agentNameRE.MatchString(v)
	case "file":
		return uploadIDRE.MatchString(v)
	case "message":
		return ids.ValidMessage(v)
	case "n":
		return len(v) == 1 && v[0] >= '0' && v[0] < '0'+msgstore.MaxFiles
	case "room":
		// The room's package checks the id; here it is bounded, and a
		// character a URL or a log could read two ways is refused. The
		// words of the candidates and instances routes are never a room.
		if v == "" || len(v) > maxRoomSegment || config.IsReservedRoomName(v) {
			return false
		}
		for _, c := range []byte(v) {
			if c <= ' ' || c >= 0x7f || strings.IndexByte(`"#%&'/<>?\`+"`", c) >= 0 {
				return false
			}
		}
		return true
	}
	return false
}

// maxRoomSegment bounds a room id taken from a path.
const maxRoomSegment = 256

// matchPattern reports whether p fits pattern, and its wildcard values, and
// how many literal segments the pattern has (a literal beats a wildcard).
func matchPattern(pattern, p string) (map[string]string, int, bool) {
	ps, xs := strings.Split(pattern, "/"), strings.Split(p, "/")
	if len(ps) != len(xs) {
		return nil, 0, false
	}
	var params map[string]string
	literal := 0
	for i, seg := range ps {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			name = strings.TrimSuffix(name, "}")
			if !segmentOK(name, xs[i]) {
				return nil, 0, false
			}
			if params == nil {
				params = map[string]string{}
			}
			params[name] = xs[i]
			continue
		}
		if seg != xs[i] {
			return nil, 0, false
		}
		literal++
	}
	return params, literal, true
}

func methodMatches(rowMethod, method string) bool {
	return rowMethod == method || rowMethod == http.MethodGet && method == http.MethodHead
}

// match finds the row for method and p among the rows visible says are on.
// With no row for the method but one for the path, allow lists the path's
// methods (a 405).
func (t *routeTable) match(method, p string, visible func(*route) bool) (row *route, params map[string]string, allow []string) {
	best := -1
	for i := range t.rows {
		rp, literal, ok := matchPattern(t.rows[i].pattern, p)
		if !ok || visible != nil && !visible(&t.rows[i]) {
			continue
		}
		if !methodMatches(t.rows[i].method, method) {
			if !slices.Contains(allow, t.rows[i].method) {
				allow = append(allow, t.rows[i].method)
			}
			continue
		}
		if literal > best {
			best, row, params = literal, &t.rows[i], rp
		}
	}
	if row != nil {
		return row, params, nil
	}
	if slices.Contains(allow, http.MethodGet) {
		allow = append(allow, http.MethodHead)
	}
	slices.Sort(allow)
	return nil, nil, allow
}

// rowMatch is a row whose pattern fits a path, with its wildcard values.
type rowMatch struct {
	row    *route
	params map[string]string
}

// forPath is every row whose pattern fits p, whatever its method or feature.
func (t *routeTable) forPath(p string) []rowMatch {
	var out []rowMatch
	for i := range t.rows {
		if params, _, ok := matchPattern(t.rows[i].pattern, p); ok {
			out = append(out, rowMatch{&t.rows[i], params})
		}
	}
	return out
}

// dispatch answers a request that passed admit.
func (g *gate) dispatch(w http.ResponseWriter, r *http.Request, line *AuditLine, login string) {
	p := r.URL.Path
	if p == "/" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			g.answerPlain(w, r, line, DecisionDenyWrite, http.StatusMethodNotAllowed, "method")
			return
		}
		// A fixed target: nothing of the request goes into Location but the
		// front's checked prefix.
		prefix, _ := frontPrefix(r)
		g.answerPlainWith(w, r, line, DecisionAllow, http.StatusFound, func() { w.Header().Set("Location", prefix+chatPagePath) }, "")
		return
	}
	if !strings.HasPrefix(p, chatPrefix) {
		g.answerPlain(w, r, line, DecisionNotFound, http.StatusNotFound, "not found")
		return
	}
	// A path that is no row is a 404 for everyone.
	onPath := g.routes.forPath(p)
	if len(onPath) == 0 {
		g.answerPlain(w, r, line, DecisionNotFound, http.StatusNotFound, "not found")
		return
	}
	// A row whose feature is off is not there.
	row, params, allow := g.routes.match(r.Method, p, func(rt *route) bool { return rt.on == nil || rt.on(g, login) })
	refuse := func() {
		if row != nil && row.denied != nil {
			row.denied(g, &call{w: w, r: r, line: line, login: login, params: params})
			return
		}
		line.Reason = "not-allowed"
		g.answerPlain(w, r, line, DecisionDenyAction, http.StatusForbidden, "not-allowed")
	}
	// Who may take the path is decided before its method or its feature: a
	// login that may take no row of it learns neither.
	if !slices.ContainsFunc(onPath, func(m rowMatch) bool { return g.authorize(login, m.row.act, m.params["agent"]) }) {
		refuse()
		return
	}
	if row == nil {
		if len(allow) > 0 {
			w.Header().Set("Allow", strings.Join(allow, ", "))
			line.Reason = "method"
			g.answerPlain(w, r, line, DecisionDenyWrite, http.StatusMethodNotAllowed, "method")
			return
		}
		g.answerPlain(w, r, line, DecisionNotFound, http.StatusNotFound, "not found")
		return
	}
	if g.chat == nil {
		g.answerPlain(w, r, line, DecisionChatUnavailable, http.StatusServiceUnavailable, "the chat page is not configured")
		return
	}
	// Then the row itself: a path's rows can be of different actions.
	if !g.authorize(login, row.act, params["agent"]) {
		refuse()
		return
	}
	if status, word := checkWrite(w, r, row, g.cfg.ServeHost); status != 0 {
		line.Reason = word
		g.answerPlain(w, r, line, DecisionDenyWrite, status, word)
		return
	}
	c := &call{w: w, r: r, line: line, login: login, params: params}
	done, ok := g.limitRow(c, row)
	defer done()
	if ok {
		row.serve(g, c)
	}
}

// checkWrite applies a row's write rule: the status and a fixed word for a
// request that fails it, or 0. A ruleJSON body is capped here too.
func checkWrite(w http.ResponseWriter, r *http.Request, row *route, serveHost string) (int, string) {
	switch row.rule {
	case ruleRead:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return http.StatusMethodNotAllowed, "method"
		}
		return 0, ""
	case ruleSocket:
		if r.Method != http.MethodGet {
			return http.StatusMethodNotAllowed, "method"
		}
	default:
		if r.Method != http.MethodPost && r.Method != http.MethodDelete {
			return http.StatusMethodNotAllowed, "method"
		}
	}
	// checkOrigin lets a request with no Origin through; a write is a browser
	// request from the page, so its own Origin is required.
	if !sameOriginWrite(r, serveHost) {
		return http.StatusForbidden, "origin"
	}
	if row.rule != ruleJSON {
		return 0, ""
	}
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		return 0, ""
	}
	// JSON only: a cross-site form cannot send it without a preflight.
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return http.StatusUnsupportedMediaType, "content-type"
	}
	limit := int64(defaultWriteBody)
	if row.maxBody > 0 {
		limit = row.maxBody
	}
	if r.ContentLength > limit {
		return http.StatusRequestEntityTooLarge, "too-long"
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return 0, ""
}

// answerPlain answers with fixed words: as {"error": word} under
// /lever/api/, as text elsewhere.
func (g *gate) answerPlain(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, word string) {
	g.answerPlainWith(w, r, line, decision, status, nil, word)
}

func (g *gate) answerPlainWith(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, headers func(), word string) {
	var body []byte
	api := strings.HasPrefix(r.URL.Path, "/lever/api/")
	if word != "" {
		if api {
			// The page's error words are hyphenated ("not-found").
			body, _ = json.Marshal(map[string]string{"error": strings.ReplaceAll(word, " ", "-")})
		} else {
			body = []byte(word + "\n")
		}
	}
	g.answerChat(w, line, decision, status, func() {
		if api && word != "" {
			w.Header().Set("Content-Type", "application/json")
		}
		if headers != nil {
			headers()
		}
	}, body, r)
}
