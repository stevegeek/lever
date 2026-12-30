// Package remoteproxy is lever's web front: the chat page and its API,
// behind the operator's authenticating front (the tailnet by default). It
// answers every request itself and forwards nothing: a path outside /lever/
// is a 404, and "/" redirects to the chat page.
//
// Identity is the front's verified header and nothing else. lever.yaml
// decides the rest: a login not in remote.allowed_users is refused, and an
// empty list refuses every request. One function, authorize (routes.go),
// decides each request from the login's tier and the route's action, and
// denies by default. The broker decides again on its own routes.
//
// Because identity is a header the front adds, network provenance must never
// authenticate a browser-borne cross-site request: the origin rules are
// security, not CORS hygiene. The only cross-site requests admitted are
// a top-level load of an entry page (entryNavigation) and, with
// Config.HubOrigins or Config.ChatOrigins, a frame's load of a framable page (embedNavigation).
// An unconfigured ServeHost fails closed.
//
// Precondition: the listener must be reachable only by the authenticating
// front, which sets the identity header (Config.IdentityHeader) and
// OVERWRITES any client value. A directly reachable listener (LAN,
// port-forward, DNS rebind) lets any caller forge it. A non-loopback bind
// must be on an address the jail cannot reach, behind the operator's firewall
// (config.validateRemoteBind).
package remoteproxy

import (
	"cmp"
	"context"
	"html"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Config wires a Handler. All fields required unless noted.
type Config struct {
	// ServeHost is the public origin's host. An Origin other than
	// https://<ServeHost> is rejected. Empty fails closed (every request
	// refused), since an Origin like "null" parses to an empty host.
	ServeHost string
	// ListenPort is the loopback port bound, so hostAllowed admits a host-side
	// probe on that port only. Zero admits the tailnet name only.
	ListenPort int
	// AllowedUsers are the logins of remote.allowed_users, operators and
	// contacts. A request whose identity header is not one of them is
	// refused; an empty list refuses every request.
	AllowedUsers []string
	// LoginCurrent reports why a login this proxy was started with is no
	// longer admitted by the access `lever apply` last wrote, or nil. It is
	// asked on every request, by every open stream each second (gate.track),
	// and before every push, so a removal or narrowing takes effect before
	// the proxy restarts. Nil admits every login AllowedUsers admits.
	LoginCurrent func(login string) error
	// IdentityHeader carries the front's verified login ("" =
	// DefaultIdentityHeader). The front must OVERWRITE it; a repeated or
	// comma-joined value is refused.
	IdentityHeader string
	// TrustForwardedHost makes the Host check read X-Forwarded-Host, for a
	// front that rewrites Host. Off by default: any client reaching the
	// listener directly can set it (see hostToCheck).
	TrustForwardedHost bool
	// BindHost is the bound address ("" for a wildcard bind); hostAllowed also
	// admits "<BindHost>:<ListenPort>".
	BindHost string
	// Audit receives one line per decision; nil disables (tests).
	Audit func(line AuditLine)
	// Chat is the broker's rooms, which it keeps on the chat server and
	// decides (chatapi.go). Nil answers every room route 503: an instance
	// whose state directory is inside the tree has no web chat.
	Chat ChatBackend
	// Operators are the operator-tier logins of AllowedUsers.
	Operators []string
	// Contacts maps each contact-tier login to the agents it may chat with.
	// A login in neither Operators nor Contacts is refused before any route:
	// no login is an operator by default.
	Contacts map[string][]string
	// Handles is each person's handle in rooms, by login (absent: none).
	Handles map[string]string
	// ContactSession reports why a contact's words may not reach the agent
	// now, or nil: the session must have started fresh with the current
	// lever skill, since an older skill may trust a marker a contact can
	// type. The agent list shows "not-fresh" by it, and a contact's file and
	// wake follow it; the broker checks a contact's post itself. Nil counts
	// every session as not fresh.
	ContactSession func(agent string) error
	// ChatAgent is the manager's name. Empty with no Hub refuses every
	// /lever/ route but "/" with 503: there is no page without a manager or
	// a hub.
	ChatAgent string
	// Hub is the hub's name (config hub:, hub.go); "" is not a hub. It turns
	// the page on with no manager and no agent: the route table drops every
	// agent, lifecycle, terminal, voice and spawn row, and Voice is not used.
	// A hub sets no ChatAgent.
	Hub string
	// ChatCentral is the central chat server's host when chat is kept on
	// one ("" for local chat). The page shows it to operators: that server
	// reads every room (plan 7.1).
	ChatCentral string
	// Peers are the instances this one pins that have a page address
	// (chat.instances[].url, chat.serve.instances[].url), in config order.
	// The agent list gives them to operators only: the page links an agent
	// of one of them to its chat and terminal there.
	Peers []Peer
	// HubOrigins are the origins that may frame this instance's framable
	// pages (remote.hub_origins, embed.go). Empty: those pages are a 404.
	HubOrigins []string
	// HubTyping lets a page of HubOrigins type in the framed terminal
	// (remote.hub_typing); without it that terminal is watch only.
	HubTyping bool
	// ChatOrigins are the origins that may frame the chat for an operator
	// (remote.chat_origins, embedchat.go). Empty: that page is a 404.
	ChatOrigins []string
	// ChatWriting shows the message box there (remote.chat_writing).
	ChatWriting bool
	// Hooks are the services that add links to messages (chat.hooks).
	Hooks []ChatHook
	// Workers is every configured worker name in config order.
	Workers []string
	// Spawned lists the broker's registry of agents spawned from templates
	// (spawned.go). The operator's logins see and message the active ones
	// after Workers, and reach them by /lever/go/<name>/. Nil: none.
	Spawned func(ctx context.Context) ([]SpawnedAgent, error)
	// SpawnedRecord reads one spawned agent's record, destroyed ones
	// included (false: no such record). The stable link of a destroyed agent
	// uses it; nil: such a link reads as unknown.
	SpawnedRecord func(ctx context.Context, name string) (SpawnedAgent, bool, error)
	// ContactSee maps a contact login to the agents it may see but not message.
	ContactSee map[string][]string
	// AgentRecords lists the agents' states by name, from the broker's
	// operator socket; nil answers every state "unknown".
	AgentRecords func(ctx context.Context) (map[string]AgentRecord, error)
	// Labels returns the labels by agent name. Optional.
	Labels func() map[string]string
	// Wake asks the broker to resume a worker for a login that may message
	// it. The broker derives the login's tier itself from lever.yaml. A
	// refusal is a *WakeError. Nil answers every wake 503.
	Wake func(ctx context.Context, login, worker string) error
	// NewConversation backs the manager's conversation up and starts it again
	// in a fresh session, for an operator login (newconv.go); force interrupts
	// a turn. It decides the login's tier again from lever.yaml and refuses
	// any but an operator with ErrConversationNotAllowed. It returns the
	// backup's id, "" when the home held no conversation. A refusal that
	// changed nothing is ErrConversationBusy, ErrConversationLocked or
	// ErrConversationNotAllowed. Nil answers 503 and the page offers no action.
	NewConversation func(ctx context.Context, login string, force bool) (backup string, err error)
	// Live streams an agent's pane captures for a login (live.go) until ctx
	// ends; the channel closes when the stream does. The broker decides the
	// tier and the agent again; a refusal is a *LiveError. Nil answers 503.
	Live func(ctx context.Context, login, agent string) (<-chan LiveFrame, error)
	// ManagerVerb runs the manager's start, suspend or restart for an
	// operator login (lifecycle.go): a detached host run through
	// apply.EnsureManager under the lifecycle lock, as NewConversation is.
	// force interrupts a turn. It decides the login's tier again from
	// lever.yaml. A refusal that changed nothing is ErrConversationBusy,
	// ErrConversationLocked, ErrConversationNotAllowed, ErrConfigChanged or
	// ErrManagerNoRecord. Nil answers 503.
	ManagerVerb func(ctx context.Context, login, verb string, force bool) error
	// AgentVerb runs a worker's or spawned agent's start, suspend, restart,
	// stop or new-conversation for a login over the broker's operator
	// socket; the broker decides the login's tier itself. newConv, for
	// start, is the path the proxy chose from the state it read (stopped:
	// a new conversation); the broker refuses phase-changed when its own
	// read disagrees. A refusal is a *WakeError. Nil answers 503.
	AgentVerb func(ctx context.Context, login, agent, verb string, newConv bool) error
	// ManagerLine asks the broker to write the system line of a manager
	// verb (start, suspend, restart, new-conversation) that a detached run
	// finished for an operator login; the broker decides the tier again.
	// Nil: no line for the manager's buttons.
	ManagerLine func(ctx context.Context, login, verb string) error
	// AgentInfo reads one agent's info for a login (the broker decides its
	// tier itself). A refusal is a *WakeError. Nil answers 503.
	AgentInfo func(ctx context.Context, login, agent string) (AgentInfo, error)
	// Files turns on the files of messages (files.go). Nil: their routes
	// answer "off".
	Files *FilesConfig
	// Voice turns on dictation (voice.go) and, with Voice.Speech, read-aloud
	// (speak.go). Nil: the routes are a 404.
	Voice *VoiceConfig
	// Push is the Web Push service (push.go); the caller runs Push.Run. Needs
	// ChatAgent or Hub.
	Push *Push
	// RoomAdmin is the broker's page room routes, and Spawner its template
	// list and spawn (plan 4.8); nil: those routes answer 503.
	RoomAdmin RoomAdmin
	Spawner   Spawner
	// Terminal reaches the broker's web terminal (terminal.go). Nil: no
	// terminal here (OrbStack, or no broker); the ticket route answers 501
	// and the stable terminal link names lever attach.
	Terminal TerminalBackend
}

// DefaultIdentityHeader is Config.IdentityHeader when unset: the header
// `tailscale serve` puts the tailnet login in.
const DefaultIdentityHeader = "Tailscale-User-Login"

func (c Config) identityHeader() string {
	return http.CanonicalHeaderKey(cmp.Or(c.IdentityHeader, DefaultIdentityHeader))
}

// Decision is an AuditLine outcome.
type Decision string

const (
	DecisionAllow      Decision = "allow"
	DecisionDenyHost   Decision = "deny-host"
	DecisionDenyOrigin Decision = "deny-origin"
	DecisionDenyUser   Decision = "deny-user"
	// DecisionDenyRevoked: the login's access changed since the proxy started
	// (Config.LoginCurrent).
	DecisionDenyRevoked Decision = "deny-revoked"
	// DecisionDenyAction: the login's tier may not take the route's action
	// (authorize).
	DecisionDenyAction Decision = "deny-action"
	// DecisionDenyWrite: a route that changes something without the write
	// rule's method, origin or body (checkWrite).
	DecisionDenyWrite Decision = "deny-write"
	// DecisionNotFound: no route; nothing outside /lever/ is served.
	DecisionNotFound Decision = "not-found"
	// DecisionDenyPrefix: a repeated or malformed X-Forwarded-Prefix
	// (frontPrefix). The value is never recorded.
	DecisionDenyPrefix Decision = "deny-prefix"
	// DecisionChatUnavailable audits a chat page request the proxy could not
	// answer.
	DecisionChatUnavailable Decision = "chat-unavailable"
)

// AuditLine is emitted once per request. It never carries message text,
// audio or a credential.
type AuditLine struct {
	Time time.Time `json:"time"`
	// TSLogin is the identity header's value. The name and JSON key are kept
	// for existing audit readers.
	TSLogin  string   `json:"ts_login,omitempty"`
	Method   string   `json:"method"`
	Path     string   `json:"path"`
	Decision Decision `json:"decision"`
	Status   int      `json:"status,omitempty"`
	// Reason is a fixed word (a wake outcome, or an admitted navigation);
	// never caller or broker text.
	Reason string `json:"reason,omitempty"`
	// Agent and Count describe a chat read. Never message text.
	Agent string `json:"agent,omitempty"`
	Count *int   `json:"count,omitempty"`
	// AudioSeconds and LatencyMS describe a dictation clip. Never the audio
	// or text.
	AudioSeconds float64 `json:"audio_seconds,omitempty"`
	LatencyMS    int64   `json:"latency_ms,omitempty"`
	// MessageID and Chars describe a read-aloud request. Never the text.
	MessageID string `json:"message_id,omitempty"`
	Chars     int    `json:"chars,omitempty"`
	// Error is the diagnosis of a failed answer for the operator's log;
	// never sent to the client.
	Error string `json:"error,omitempty"`
}

// maxAuditFieldLen caps caller-chosen text in one audit field: the gate
// audits denials before any identity check, and a megabyte of headers per
// request would otherwise fill the operator's disk.
const maxAuditFieldLen = 200

// truncateAudit bounds one audit field. Callers audit the truncated copy but
// DECIDE on the original: truncated logins sharing a prefix would collide.
func truncateAudit(v string) string {
	if len(v) <= maxAuditFieldLen {
		return v
	}
	return v[:maxAuditFieldLen] + "…"
}

// secFetchSiteAllowed is an allowlist: unknown values fail closed.
// "same-site" is refused because a sibling ts.net name is same-site.
func secFetchSiteAllowed(v string) bool {
	switch strings.ToLower(v) {
	case "same-origin", "none":
		return true
	}
	return false
}

// entryNavigation admits the one cross-site exception: a top-level GET/HEAD
// page load of an entry page (a link from elsewhere, or a front's login
// redirect), with no Origin header and Sec-Fetch-Mode navigate /
// Sec-Fetch-Dest document. Entry pages forbid framing, and the page's later
// requests meet the strict rule. Their GET changes nothing, except that the
// terminal document, once visible, opens an audited Watch session (the
// ticket POST, a same-origin request); it never takes the keyboard by
// itself.
func entryNavigation(r *http.Request, site string) bool {
	switch strings.ToLower(site) {
	case "cross-site", "same-site":
	default:
		return false
	}
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		len(r.Header.Values("Origin")) == 0 &&
		topLevelNavigation(r) && entryPage(r.URL.Path)
}

func topLevelNavigation(r *http.Request) bool {
	mode, dest := r.Header.Values("Sec-Fetch-Mode"), r.Header.Values("Sec-Fetch-Dest")
	return len(mode) == 1 && strings.EqualFold(mode[0], "navigate") &&
		len(dest) == 1 && strings.EqualFold(dest[0], "document")
}

// entryPage: "/", the chat page, its stable agent links (/lever/go/) and
// the terminal document (/lever/terminal/{agent}). p is the decoded path.
func entryPage(p string) bool {
	if p == "/" || p == chatPagePath {
		return true
	}
	if name, ok := strings.CutPrefix(p, terminalPrefix); ok {
		return agentNameRE.MatchString(name)
	}
	name, _, under := goTarget(p)
	return under && name != ""
}

const (
	ReasonCrossSiteNavigation = "cross-site-navigation"
	ReasonSameSiteNavigation  = "same-site-navigation"
)

func navigationReason(r *http.Request) string {
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "cross-site":
		return ReasonCrossSiteNavigation
	case "same-site":
		return ReasonSameSiteNavigation
	}
	return ""
}

// NewHandler returns the gate: every request is answered here.
func NewHandler(cfg Config) http.Handler {
	g := &gate{cfg: cfg}
	g.routes = newRouteTable(cfg.Hub != "")
	g.lifeAgent.n, g.lifeAgent.per = 1, lifeEvery
	g.lifeLogin.n, g.lifeLogin.per = lifeLoginHour, time.Hour
	g.newConvs.n, g.newConvs.per = newConvHour, time.Hour
	g.chatReadRate.n, g.chatReadRate.per = chatReadsMinute, time.Minute
	if cfg.pageOn() {
		g.chat = newChatPage(cfg)
		if cfg.Chat != nil {
			g.events = newChatEvents()
			g.events.listRooms = g.roomIDs
		}
		if cfg.Push != nil {
			g.push = cfg.Push
			cfg.Push.attach(g)
		}
	}
	if cfg.pageOn() && cfg.Files != nil {
		g.files = newFilesState(*cfg.Files)
	}
	if cfg.ChatAgent != "" && cfg.Hub == "" {
		if cfg.Voice != nil {
			g.voice = newVoiceState(*cfg.Voice)
			if cfg.Voice.Speech != nil {
				g.speak = newSpeakState(*cfg.Voice.Speech)
			}
		}
	}
	return g
}

// checkOrigin applies the browser-provenance rules: at most one Origin,
// equal to https://<serveHost>; at most one Sec-Fetch-Site, same-origin or
// none unless entryNavigation admits it. A request with neither header
// passes; hostAllowed covers that case.
func checkOrigin(r *http.Request, serveHost string) (Decision, string) {
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		if len(origins) > 1 {
			return DecisionDenyOrigin, "multiple Origin headers refused"
		}
		if !isServeOrigin(origins[0], serveHost) {
			return DecisionDenyOrigin, "cross-origin request refused"
		}
	}
	if sfs := r.Header.Values("Sec-Fetch-Site"); len(sfs) > 0 {
		if len(sfs) > 1 {
			return DecisionDenyOrigin, "multiple Sec-Fetch-Site headers refused"
		}
		if !secFetchSiteAllowed(sfs[0]) && !entryNavigation(r, sfs[0]) {
			return DecisionDenyOrigin, "cross-site request refused"
		}
	}
	return "", ""
}

type gate struct {
	cfg    Config
	routes *routeTable
	chat   *chatPage   // nil unless Config.ChatAgent or Hub is set
	events *chatEvents // nil unless Config.Chat and ChatAgent or Hub are set
	push   *Push       // nil unless Config.Push and ChatAgent or Hub are set
	files  *filesState // nil unless Config.Files and ChatAgent or Hub are set
	voice  *voiceState // nil unless Config.Voice and ChatAgent are set, and no Hub
	speak  *speakState // nil unless Config.Voice.Speech is set too
	wakes  wakeLimiter // the chat page's wake route, one per agent a minute
	// wakeWaitFor overrides wakeAnswerWait (tests).
	wakeWaitFor time.Duration
	live        liveRequests
	// revokeEvery overrides revokePoll (tests).
	revokeEvery time.Duration
	// The lifecycle limits and runs (lifecycle.go).
	lifeAgent, lifeLogin, newConvs slidingLimiter
	ops                            opTable
	// infos caches each agent's info answer (infoCache).
	infos infoCache
	// newConvWaitFor overrides newConvAnswerWait (tests).
	newConvWaitFor time.Duration
	spawnedList    spawnedCache
	// eventsEvery overrides chatEventsKeepAlive (tests).
	eventsEvery time.Duration
	// term is the web terminal's tickets and open sockets (terminal.go).
	term termState
	// The per-login limits of limits.go; bodyWait overrides requestBodyWait
	// (tests).
	writes, chatReads inFlight
	chatReadRate      slidingLimiter
	bodyWait          time.Duration
}

func (g *gate) audit(line AuditLine) {
	if g.cfg.Audit != nil {
		g.cfg.Audit(line)
	}
}

func (g *gate) deny(w http.ResponseWriter, line *AuditLine, status int, decision Decision, msg string) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, msg+"\n")
}

// inertCSP is the policy of an answer that is no page of lever's.
const inertCSP = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// hardenHeaders sets the headers every answer of the gate starts from, a
// refusal's included; an answer replaces only what it must (a page's CSP,
// an asset's Cache-Control).
func hardenHeaders(h http.Header) {
	h.Set("Content-Security-Policy", inertCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	// No other site may load an answer as a script, an image or a frame.
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// denyNavigation is deny answered as a small HTML page (a phone may offer
// text/plain as a download). No script; msg is escaped anyway.
func (g *gate) denyNavigation(w http.ResponseWriter, r *http.Request, line *AuditLine, status int, decision Decision, msg string) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	prefix, _ := frontPrefix(r)
	if prefix != "" {
		w.Header().Set("Vary", prefixHeader)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, refusalPage(prefix, msg))
	}
}

func refusalPage(prefix, msg string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1"><title>Refused</title></head>` +
		`<body><p>` + html.EscapeString(msg) + `</p><p><a href="` + prefix + `/">Open the chat</a></p></body></html>` + "\n"
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hardenHeaders(w.Header())
	g.boundBody(w, r)
	// Decide on the whole login; audit only bounded copies of caller text.
	login := r.Header.Get(g.cfg.identityHeader())
	line := AuditLine{Time: time.Now().UTC(), TSLogin: truncateAudit(login), Method: truncateAudit(r.Method), Path: truncateAudit(r.URL.Path)}
	if msg := unsafePath(r); msg != "" {
		g.deny(w, &line, http.StatusBadRequest, DecisionDenyPath, msg)
		return
	}
	if !g.admit(w, r, &line, login) {
		return
	}
	// Refused, not ignored: with two values nothing says which is the front's,
	// and a page served as if there were no prefix would not load.
	if _, ok := frontPrefix(r); !ok {
		g.answerPlain(w, r, &line, DecisionDenyPrefix, http.StatusBadRequest, "bad "+prefixHeader)
		return
	}
	// A login removed while the request is open loses it (gate.track).
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer g.track(login, cancel)()
	r = r.WithContext(ctx)
	g.dispatch(w, r, &line, login)
}

// loginCurrent fails closed on any error from Config.LoginCurrent.
func (g *gate) loginCurrent(login string) bool {
	return g.cfg.LoginCurrent == nil || g.cfg.LoginCurrent(login) == nil
}

// admit runs the checks every request must pass before any route is
// looked at: the host, the browser's provenance, and the identity header,
// which must name exactly one login of AllowedUsers that apply still admits.
// It denies and audits on the first failure. There is no unnamed operator:
// an empty AllowedUsers refuses every request.
func (g *gate) admit(w http.ResponseWriter, r *http.Request, line *AuditLine, login string) bool {
	cfg := g.cfg
	// An empty-string comparison must never decide.
	if cfg.ServeHost == "" {
		g.deny(w, line, http.StatusForbidden, DecisionDenyOrigin, "remote host not configured")
		return false
	}

	// Host first: the only check a header-free request cannot skip.
	host, msg := hostToCheck(r, cfg.TrustForwardedHost)
	if msg != "" {
		g.deny(w, line, http.StatusForbidden, DecisionDenyHost, msg)
		return false
	}
	if !hostAllowed(host, cfg.ServeHost, cfg.ListenPort, cfg.BindHost) {
		g.deny(w, line, http.StatusForbidden, DecisionDenyHost, "unexpected Host")
		return false
	}

	if decision, msg := checkOrigin(r, cfg.ServeHost); decision != "" && !g.embedNavigation(r) {
		if topLevelNavigation(r) {
			g.denyNavigation(w, r, line, http.StatusForbidden, decision, msg)
		} else {
			g.deny(w, line, http.StatusForbidden, decision, msg)
		}
		return false
	}
	if msg := g.checkIdentity(r, login); msg != "" {
		g.deny(w, line, http.StatusForbidden, DecisionDenyUser, msg)
		return false
	}
	if !g.loginCurrent(login) {
		g.deny(w, line, http.StatusForbidden, DecisionDenyRevoked, "this login's access changed; it is refused until `lever apply` completes")
		return false
	}
	// Set last, so a denied line carries no reason.
	line.Reason = navigationReason(r)
	return true
}

// checkIdentity is why the identity header names no admitted login, or "".
// A second value is one the gate ignores and something downstream might
// not; a comma-joined value is what an APPENDING front produces
// (config.validRemoteLogin keeps commas out of allowed_users).
func (g *gate) checkIdentity(r *http.Request, login string) string {
	hdr := g.cfg.identityHeader()
	switch logins := r.Header.Values(hdr); {
	case len(logins) > 1:
		return "multiple " + hdr + " headers refused"
	case strings.Contains(login, ","):
		return "a comma-joined " + hdr + " value refused"
	case login == "" || !slices.Contains(g.cfg.AllowedUsers, login) || g.tierFor(login) == "":
		// An empty list holds no login, so it refuses everyone; a login of
		// neither tier is refused too.
		return "identity not allowed"
	}
	return ""
}

// hostAllowed is the DNS-rebinding defence, the one check that does not
// depend on the client: a rebound page is same-origin with the proxy and
// sends any header it likes, but its Host is always the attacker's name.
// Legitimate Hosts are serveHost (`tailscale serve` forwards the client's
// Host), loopback with the proxy's port (host-side probes), and bindHost
// with the port for a specific bind (an IP literal is no rebinding target).
func hostAllowed(host, serveHost string, port int, bindHost string) bool {
	if host == "" {
		// Go rejects a request without Host; treat it as hostile.
		return false
	}
	if strings.EqualFold(host, serveHost) {
		return true
	}
	h, p, err := net.SplitHostPort(host)
	if err != nil {
		return false
	}
	if p != strconv.Itoa(port) {
		return false
	}
	h = strings.ToLower(strings.Trim(h, "[]"))
	switch h {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	if bindHost != "" {
		if want, got := net.ParseIP(bindHost), net.ParseIP(h); want != nil && got != nil && want.Equal(got) && !want.IsUnspecified() {
			return true
		}
	}
	return false
}

// hostToCheck picks the name hostAllowed judges: Host, or with
// trustForwarded, X-Forwarded-Host when present. An ambiguous header is
// refused, and the header is believed only when Host is an IP literal: a
// rebound page can set it, but its Host is always a name, and a cross-site
// page cannot add it to an IP origin (not CORS-safelisted, no preflight
// answered). A front that rewrites Host to some other name is unsupported.
func hostToCheck(r *http.Request, trustForwarded bool) (host, denial string) {
	if !trustForwarded {
		return r.Host, ""
	}
	xfh := r.Header.Values("X-Forwarded-Host")
	switch {
	case len(xfh) == 0:
		return r.Host, ""
	case len(xfh) > 1:
		return "", "multiple X-Forwarded-Host headers refused"
	case strings.Contains(xfh[0], ","):
		return "", "a comma-joined X-Forwarded-Host value refused"
	case !isIPHost(r.Host):
		return "", "X-Forwarded-Host is trusted only on a request whose Host is an IP address"
	}
	return strings.TrimSpace(xfh[0]), ""
}

func isIPHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if i := strings.IndexByte(h, '%'); i >= 0 {
		return false // a zoned address is no Host a front sends
	}
	return net.ParseIP(h) != nil
}
