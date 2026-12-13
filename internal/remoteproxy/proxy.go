// Package remoteproxy is the host-side seam between the operator's front
// (the tailnet by default) and the jail hub's web UI. Every forwarded request
// carries the verified login's own hub web session, obtained host-side
// (login.go), and nothing the client sent in Authorization or Cookie, so the
// browser never holds a hub credential. The hub narrows that user (the
// lever-remote role); the proxy refuses the routes the hub does not narrow
// (mintsCredential, refusedRoute).
//
// Because the credential is injected, network provenance must never
// authenticate a browser-borne cross-site request: the origin rules are
// security, not CORS hygiene. The only cross-site request admitted is a
// top-level load of an entry page (entryNavigation). An unconfigured
// ServeHost fails closed, and the hub's session cookie is stripped from every
// response.
//
// Precondition: the listener must be reachable only by the authenticating
// front, which sets the identity header (Config.IdentityHeader) and
// OVERWRITES any client value. The header is stripped before forwarding, but
// the AllowedUsers check trusts it; a directly reachable listener (LAN,
// port-forward, DNS rebind) lets any caller forge it. A non-loopback bind
// must be on an address the jail cannot reach, behind the operator's firewall
// (config.validateRemoteBind).
package remoteproxy

import (
	"cmp"
	"context"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/hubauth"
)

// Config wires a Handler. All fields required unless noted.
type Config struct {
	// Target is the hub base URL as seen from the jail. With DialContext set,
	// only the Host header and path come from here.
	Target *url.URL
	// DialContext, when non-nil, reaches Target (JailDial in `lever remote
	// serve`). Nil uses the default dialer.
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	// ServeHost is the public origin's host. An Origin other than
	// https://<ServeHost> is rejected. Empty fails closed (every request
	// refused), since an Origin like "null" parses to an empty host.
	ServeHost string
	// ListenPort is the loopback port bound, so hostAllowed admits a host-side
	// probe on that port only. Zero admits the tailnet name only.
	ListenPort int
	// AllowedUsers, when non-empty, pins IdentityHeader values.
	AllowedUsers []string
	// LoginCurrent reports why a login this proxy was started with is no
	// longer admitted by the access `lever apply` last wrote, or nil; the
	// login is "" when AllowedUsers is empty. It is asked on every request
	// and before every push, so a removal or narrowing takes effect without
	// the hub and before the proxy restarts: the proxy answers the chat page,
	// files, wake and voice from its cached session without asking the hub.
	// Nil admits every login AllowedUsers admits.
	LoginCurrent func(login string) error
	// IdentityHeader carries the front's verified login ("" =
	// DefaultIdentityHeader). It is stripped from every forwarded request. The
	// front must OVERWRITE it; a repeated or comma-joined value is refused.
	IdentityHeader string
	// TrustForwardedHost makes the Host check read X-Forwarded-Host, for a
	// front that rewrites Host. Off by default: any client reaching the
	// listener directly can set it (see hostToCheck).
	TrustForwardedHost bool
	// BindHost is the bound address ("" for a wildcard bind); hostAllowed also
	// admits "<BindHost>:<ListenPort>".
	BindHost string
	// Session supplies the verified login's hub web session, the only
	// credential sent. Nil refuses every request (503).
	//
	// scion turns the cookie into a bearer only when the request carries no
	// Authorization header, so Rewrite strips Authorization to keep the shell
	// and the API the same hub user.
	Session SessionSource
	// Audit receives one line per decision; nil disables (tests).
	Audit func(line AuditLine)
	// Chat is the broker's message store, which keeps and decides every chat
	// (chatapi.go). Nil answers every chat route 503: an instance whose state
	// directory is inside the tree has no web chat.
	Chat ChatBackend
	// Contacts maps each contact-tier login to the agents it may chat with
	// (contact.go). A login not in the map is an operator.
	Contacts map[string][]string
	// ContactSession reports why a contact may not post to the agent now, or
	// nil: the session must have started fresh with the current lever skill,
	// since an older skill may trust a marker a contact can type. Nil refuses
	// every contact post.
	ContactSession func(agent string) error
	// ChatAgent, when set, is the manager's name and turns on lever's chat
	// page (chatpage.go) for every verified login. Needs AgentRecords and
	// AllowedUsers.
	ChatAgent string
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
	// AgentPane captures one agent's pane through the broker's operator
	// socket (activity.go): its text as the agent printed it, or an error
	// wrapping ErrPaneNotRunning or ErrPaneTooLarge. nil: the activity route
	// answers unavailable.
	AgentPane func(ctx context.Context, agent string) (string, error)
	// Labels returns the labels by agent name. Optional.
	Labels func() map[string]string
	// Wake asks the broker to resume a worker for a login that may message it.
	// A refusal is a *WakeError. Nil answers every wake 503.
	Wake func(ctx context.Context, login, tier, worker string) error
	// NewConversation backs the manager's conversation up and starts it again
	// in a fresh session, for an operator login (newconv.go); force interrupts
	// a turn. It returns the backup's id, "" when the home held no
	// conversation. A refusal that changed nothing is ErrConversationBusy or
	// ErrConversationLocked. Nil answers 503 and the page offers no action.
	NewConversation func(ctx context.Context, force bool) (backup string, err error)
	// Files turns on the chat page's file exchange (files.go). Nil: every
	// /lever/api/files/ path is a 404.
	Files *FilesConfig
	// Voice turns on dictation (voice.go) and, with Voice.Speech, read-aloud
	// (speak.go). Nil: the routes are a 404.
	Voice *VoiceConfig
	// Push is the Web Push service (push.go); the caller runs Push.Run. Needs
	// ChatAgent.
	Push *Push
	// LogPath is the proxy log named in the hub-login-failed denial ("" =
	// DefaultLogPath).
	LogPath string
}

// DefaultIdentityHeader is Config.IdentityHeader when unset: the header
// `tailscale serve` puts the tailnet login in.
const DefaultIdentityHeader = "Tailscale-User-Login"

func (c Config) identityHeader() string {
	return http.CanonicalHeaderKey(cmp.Or(c.IdentityHeader, DefaultIdentityHeader))
}

// DefaultLogPath is the proxy log, relative to the instance root.
const DefaultLogPath = ".lever-state/remote.log"

// SessionSource hands out hub web sessions per verified login.
type SessionSource interface {
	// Cookie returns the scion_sess value for a login, logging in on first
	// use. Concurrent callers must share one attempt.
	Cookie(ctx context.Context, login string) (string, error)
	// Invalidate drops a session the hub rejected. The cookie names which
	// one, so a late request cannot discard a session a renewal just installed.
	Invalidate(login, cookie string)
}

const authAPIPrefix = "/api/v1/auth/"

// mintsCredential reports whether a request under /api/v1/auth/ is anything
// but the few web-UI calls that hand out nothing. It is an allowlist because
// that surface is where scion mints credentials (tokens, CLI device flow,
// Google exchange, invite redeem...): a new minting route must fail closed,
// and a token in a response body leaves the host as surely as a cookie.
//
// p is the decoded path, which is what scion's ServeMux matches; paths that
// cleaning would change get a redirect, not a dispatch.
func mintsCredential(method, p string) bool {
	p = strings.ToLower(p)
	if p == strings.TrimSuffix(authAPIPrefix, "/") {
		return true
	}
	if !strings.HasPrefix(p, authAPIPrefix) {
		return false
	}
	rest := strings.TrimPrefix(p, authAPIPrefix)
	switch rest {
	case "me", "admin-status", "scopes", "providers":
		return method != http.MethodGet && method != http.MethodHead
	case "logout":
		return method != http.MethodPost
	case "tokens":
		return method != http.MethodGet && method != http.MethodHead
	}
	if id, ok := strings.CutPrefix(rest, "tokens/"); ok && id != "" {
		if tok, sub, found := strings.Cut(id, "/"); found {
			return !(tok != "" && sub == "revoke" && method == http.MethodPost)
		}
		return method != http.MethodGet && method != http.MethodHead && method != http.MethodDelete
	}
	return true
}

// refusedRoute reports whether a request names a hub route the hub's own
// authorization does not narrow for the injected session:
//
//   - /api/v1/system/*: no RBAC, and assertLoopback passes because the proxy
//     reaches the hub from loopback in the jail. Only GET status is
//     forwarded; unknown routes fail closed.
//   - Project creation (and register, clone, the /groves aliases): each makes
//     the caller the new project's owner, and a first-time user holds
//     project.create until the next `lever apply`, so these are refused
//     whatever the hub's state.
//   - /auth/callback/*: no lever login uses it, and through the proxy it could
//     only churn logins.
//   - Conduit (the hub's shell, sftp and port relay into agents), artifacts
//     (hub-held files with unauthenticated share and view links) and chat
//     thread groups (project-wide groups agents can create and rename): lever
//     has not reviewed them, and each reaches past the agent's own surface.
//   - Experiment writes, which switch those features on, and maintenance
//     writes: from scion e8160a10 on, a hub admin can start update-binary
//     there, which replaces lever's pinned scion with an upstream release.
//     Reading either changes nothing and stays admin-only at the hub.
//   - An agent's port tunnel and delegations: the tunnel is the agent side's
//     own socket, and a delegation hands the signed-in user's authority to
//     the agent, which lever assumes hostile.
//   - Test identities: each mints a credential or a session.
//   - Broker writes. A remote web user keeps hub-member's broker.create, so
//     it could register a broker and receive its join token and secret; and
//     lever-admin links a project's broker only while the hub lists exactly
//     one, so a stray broker record blocks that link.
//   - Routes new in scion e8160a10 that reach past the agent's own surface:
//     port view (/portview: an agent's exposed port, WebSockets included, for
//     anyone holding the page link), pending secrets (approving one makes a
//     value an agent chose a secret of the user's, which the user's other
//     agents then receive; reveal shows it), project visitors and visitor
//     grants and DMs (federation, pinned off), attachment deliveries (token
//     links to attachments, pinned off with hub.attachment_artifacts), and
//     the runtime broker's own /api/v1/broker/ routes, which no browser calls
//     (they take the broker's HMAC; refused as defense in depth).
//   - Routes new in scion d34ffbc1 behind experiments lever pins off:
//     triggers (a project's triggers, trigger events, trigger sources and
//     webhook endpoints, the GitHub trigger presets, and the unauthenticated
//     /api/v1/hooks/{id} ingress, which messages agents and can dispatch
//     new ones), and secret requests (a card an agent posts that asks the
//     user to type a secret in).
//   - Routes new in scion d6d6abc7 behind experiments lever pins off: command
//     requests (a card an agent posts that asks a user to approve a shell
//     command the hub then runs in a container, and the agent's own list of
//     them), an agent's usage events and reads (tokenomics.usage_ledger), and
//     a project's System One instances (hub-run model calls; the admin System
//     One routes, older, are refused with them).
//   - Routes new in scion ddb48b02 behind experiments lever pins off: token
//     usage reads (the caller's, a user's, a group's budgets, a project's and
//     the hub's), an agent's trajectory segments (transcripts, readable by any
//     member of the agent's project, with an HMAC-only content link), chunked
//     uploads into a project's workspace or a shared directory
//     (hub.large_uploads), the inbox lists of secret and command requests, the
//     decision suggestions (the older roll-up is refused with them), and a chat attachment downloaded
//     as an artifact. And the GCS object link (web.gcs_links, graduated in
//     ddb48b02, so always routed): lever gives the hub no GCP credential, so it
//     answers 404, and it is refused should one ever be found.
//   - Routes new in scion 493f962f behind experiments lever pins off: project
//     import (it creates a project, from a URL the hub fetches), SCIM user
//     provisioning (a second way to create users, with its own bearer token),
//     the Jira integration and its webhook (with every other webhook
//     ingress), app snapshots, a project's rule proposals, workspace
//     migration, Jira and git (SSH key) settings, its app, and its export and
//     import checklist; and an agent's Jira token.
//   - Routes in scion 493f962f no remote user of lever needs, refused as
//     defence in depth: an agent's acknowledge-mounts (a hub admin lifting
//     the hold on an agent whose bind source is missing, so it starts with
//     its host mounts), the role-binding replace (open to project managers,
//     the same reach as a member update), federated workloads (they create
//     users; held off otherwise only by lever's federation pin), the chat
//     bridges' link verification (it binds a chat identity to the caller,
//     and lever configures no bridge) and the GitHub App setup callback
//     (public, and it writes an installation row).
//   - Every hub chat and message route (/api/v1/chat, /api/v1/messages,
//     /api/v1/message-channels, /api/v1/conversations, /api/v1/notifications,
//     an agent's message, messages, outbound-message and message-logs, also
//     under a project, and a project's message-logs), for every login and
//     method, and an /events stream that could carry a chat or message subject
//     (chatEventsRequest): lever's message store keeps the chats
//     (chatapi.go), and nothing may go around it.
//   - Every agent write (hubAgentWrite): from stage 3 the hub holds no agent
//     record and must never be made to create or start one.
//   - Every request, of any method, to an agent's pty, exec, workspace or
//     ports sub-route (hubAgentLive), and the hub's admin agents view
//     (/api/v1/admin/agents): the hub must reach into no agent's container.
//
// p is the decoded path. It is compared in lower case, and the feature
// prefixes without a segment boundary, so no spelling the hub might route
// slips past ("/api/v1/Conduit", "/api/v1/conduit.", "/api/v1/conduit/").
func refusedRoute(method, p string, query url.Values) bool {
	p = strings.ToLower(p)
	if p == "/events" {
		return chatEventsRequest(query)
	}
	if hubAgentWrite(method, p) || hubAgentLive(p) {
		return true
	}
	for _, prefix := range refusedPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	if strings.HasPrefix(p, "/api/v1/admin/experiments") || strings.HasPrefix(p, "/api/v1/admin/maintenance") {
		return method != http.MethodGet && method != http.MethodHead
	}
	for _, prefix := range brokerWritePrefixes {
		if strings.HasPrefix(p, prefix) && method != http.MethodGet && method != http.MethodHead {
			return true
		}
	}
	if rest, ok := strings.CutPrefix(p, "/api/v1/agents/"); ok {
		if _, sub, ok := strings.Cut(rest, "/"); ok &&
			(strings.HasPrefix(sub, "ports/tunnel") || strings.HasPrefix(sub, "delegations") || strings.HasPrefix(sub, "usage") ||
				strings.HasPrefix(sub, "trajectory") || strings.HasPrefix(sub, "jira") || strings.HasPrefix(sub, "acknowledge-mount") ||
				strings.HasPrefix(sub, "message") || strings.HasPrefix(sub, "outbound-message")) {
			return true
		}
	}
	if p == "/api/v1/usage" {
		// The hub-wide usage read; /api/v1/usage/me, older, is the quota.
		return true
	}
	for _, base := range []string{"/api/v1/users/", "/api/v1/groups/"} {
		if rest, ok := strings.CutPrefix(p, base); ok {
			if _, sub, ok := strings.Cut(rest, "/"); ok && strings.HasPrefix(sub, "usage") {
				return true
			}
		}
	}
	if p == "/api/v1/system" || strings.HasPrefix(p, "/api/v1/system/") {
		return !(p == "/api/v1/system/status" && (method == http.MethodGet || method == http.MethodHead))
	}
	if p == callbackPath || strings.HasPrefix(p, callbackPath+"/") {
		return true
	}
	if p == "/api/v1/broker" {
		// The runtime broker's own group; /api/v1/brokers is not it.
		return true
	}
	for _, base := range []string{"/api/v1/projects", "/api/v1/groves"} {
		if p == base {
			return method != http.MethodGet && method != http.MethodHead
		}
		rest, ok := strings.CutPrefix(p, base+"/")
		if !ok {
			continue
		}
		id, sub, _ := strings.Cut(rest, "/")
		if id == "register" || id == "import" {
			return true
		}
		if sub == "clone" || strings.HasPrefix(sub, "clone/") {
			return true
		}
		if strings.HasPrefix(sub, "visitor") || strings.HasPrefix(sub, "trigger") || strings.HasPrefix(sub, "webhook-endpoint") ||
			strings.HasPrefix(sub, "message-polic") || strings.HasPrefix(sub, "decision") || strings.HasPrefix(sub, "system-one") ||
			strings.HasPrefix(sub, "usage") || strings.HasPrefix(sub, "workspace/upload") ||
			strings.HasPrefix(sub, "rule-proposal") || strings.HasPrefix(sub, "workspace-migration") || strings.HasPrefix(sub, "jira") ||
			strings.HasPrefix(sub, "export") || strings.HasPrefix(sub, "import-checklist") || strings.HasPrefix(sub, "message-log") {
			return true
		}
		// Hub messages by other routes, for every method: a scheduled
		// event or schedule takes eventType "message", a broadcast sends
		// to every agent, and the messaging policy ("messaging-policy",
		// which "message-polic" does not cover) sets who may message whom.
		// "schedule" covers both scheduled-events and schedules.
		if strings.HasPrefix(sub, "schedule") || strings.HasPrefix(sub, "messaging") || strings.HasPrefix(sub, "broadcast") {
			return true
		}
		// Not a bare "git" or "app" prefix: github* and git-identity, and
		// any later app* name, stay readable.
		if sub == "git" || strings.HasPrefix(sub, "git/") || sub == "app" || strings.HasPrefix(sub, "app/") {
			return true
		}
		if a, ok := strings.CutPrefix(sub, "agents/"); ok {
			// An agent's hub messages: lever's store and broker carry them.
			if _, tail, ok := strings.Cut(a, "/"); ok && (strings.HasPrefix(tail, "message") || strings.HasPrefix(tail, "outbound-message")) {
				return true
			}
		}
		if dir, ok := strings.CutPrefix(sub, "shared-dirs/"); ok {
			if _, tail, ok := strings.Cut(dir, "/"); ok && strings.HasPrefix(tail, "upload") {
				return true
			}
		}
	}
	return false
}

const callbackPath = "/auth/callback"

// hubAgentWrite reports a request that could create, start or change an
// agent on the hub: any method but GET or HEAD on an agent route
// (/api/v1/agents, /api/v1/projects/<p>/agents and the /groves spellings,
// and everything under them). The prefixes stop short of a segment boundary
// ("agent", not "agents/"), so /api/v1/agent/..., /api/v1/agents. and any
// later agent* route are refused for writes too. p is compared in lower
// case.
func hubAgentWrite(method, p string) bool {
	if method == http.MethodGet || method == http.MethodHead {
		return false
	}
	p = strings.ToLower(p)
	if strings.HasPrefix(p, "/api/v1/agent") {
		return true
	}
	for _, base := range []string{"/api/v1/projects/", "/api/v1/groves/"} {
		rest, ok := strings.CutPrefix(p, base)
		if !ok {
			continue
		}
		if _, sub, ok := strings.Cut(rest, "/"); ok && strings.HasPrefix(sub, "agent") {
			return true
		}
	}
	return false
}

// hubAgentLiveRoutes are the agent sub-routes that reach into a running
// agent's container through the hub: its terminal (pty), a command in it
// (exec), its files (workspace) and its forwarded ports (ports, ports/tunnel,
// ports/<n>/proxy). Prefixes without a segment boundary, so "ptys",
// "exec-x" and "workspace-files" go too.
var hubAgentLiveRoutes = []string{"pty", "exec", "workspace", "ports"}

// hubAgentLive reports a request, of any method (a pty is a GET upgrade), on
// an agent's live sub-route: /api/v1/agents/<id>/<route>, the
// /api/v1/agent/<id>/... spelling, and the same under
// /api/v1/projects/<p>/agents/<id>/ and /api/v1/groves/<p>/.... The agent
// prefixes stop short of a segment boundary, as in hubAgentWrite. From
// stage 3 lever's agents are not the hub's, and the hub must reach none of
// their containers. p is compared in lower case.
func hubAgentLive(p string) bool {
	p = strings.ToLower(p)
	rest, ok := strings.CutPrefix(p, "/api/v1/agent")
	if !ok {
		for _, base := range []string{"/api/v1/projects/", "/api/v1/groves/"} {
			r, found := strings.CutPrefix(p, base)
			if !found {
				continue
			}
			if _, sub, cut := strings.Cut(r, "/"); cut {
				rest, ok = strings.CutPrefix(sub, "agent")
			}
			break
		}
	}
	if !ok {
		return false
	}
	// rest is what follows "agent": "s/<id>/<route>..." or "/<id>/<route>...".
	parts := strings.SplitN(rest, "/", 3)
	if len(parts) < 3 {
		return false
	}
	for _, r := range hubAgentLiveRoutes {
		if strings.HasPrefix(parts[2], r) {
			return true
		}
	}
	return false
}

// chatEventsRequest reports whether an /events request could receive a hub
// chat or message event: project.<id>.chat.*, user.<id>.chat.*, the message
// subjects (user.<id>.message, project.<id>.user.message,
// agent.<id>.message) and the notifications (which carry previews). It
// reads the query as the hub does (every sub value) and fails closed: no
// sub, a "chat", "message" or "notification" token in any case, or a
// wildcard in the first four tokens (where it could stand for one or cover
// it, as "project.>" does) refuses the stream, unless the first token is a
// category with no such subject.
func chatEventsRequest(query url.Values) bool {
	subs := query["sub"]
	if len(subs) == 0 {
		return true
	}
	for _, sub := range subs {
		toks := strings.Split(sub, ".")
		noChat := slices.Contains(noChatEventCategories, toks[0])
		for i, tok := range toks {
			if slices.ContainsFunc(chatEventTokens, func(w string) bool { return strings.EqualFold(tok, w) }) ||
				(i < 4 && !noChat && strings.ContainsAny(tok, "*>")) {
				return true
			}
		}
	}
	return false
}

// chatEventTokens name a chat or message subject wherever they stand.
var chatEventTokens = []string{"chat", "message", "notification"}

// noChatEventCategories are the hub's event categories that carry no chat
// or message subject; a wildcard under them is admitted.
var noChatEventCategories = []string{"broker", "admin", "system"}

// refusedPrefixes are lower case, with no trailing slash on purpose, except
// /api/v1/broker/, which must not take /api/v1/brokers with it (refusedRoute
// refuses the bare /api/v1/broker on its own).
var refusedPrefixes = []string{
	"/api/v1/conduit",
	"/api/v1/admin/conduit",
	"/api/v1/artifacts",
	"/api/v1/thread-groups",
	"/api/v1/test-identit", // test-identities and test-identity-delegations
	"/auth/test-identity",
	"/api/v1/portview",
	"/api/v1/pending-secret",
	"/api/v1/users/me/visitor",
	"/api/v1/attachment-deliver",
	"/api/v1/broker/",
	"/api/v1/hooks",
	"/api/v1/trigger-preset",
	"/api/v1/secret-request",
	"/api/v1/users/me/exec-container",
	"/api/v1/github-app/repo-routing",
	"/api/v1/webhooks",
	"/api/v1/decision-prompt",
	"/api/v1/command-request",
	"/api/v1/agent/command-request",
	"/api/v1/admin/system-one",
	// The hub's admin view of agents: lever's agents are not the hub's.
	"/api/v1/admin/agents",
	"/api/v1/me/usage",
	"/api/v1/users/me/secret-request",
	"/api/v1/users/me/command-request",
	"/api/v1/users/me/decision",
	"/api/v1/gcs",
	"/scim",
	"/api/v1/admin/scim",
	"/api/v1/jira",
	"/api/v1/apps",
	"/api/v1/admin/role-bindings/replace",
	"/api/v1/admin/federated-workload",
	"/api/v1/slack/link/verify",
	"/api/v1/telegram/link/verify",
	"/api/v1/discord/link/verify",
	"/api/v1/teams/link/verify",
	"/github-app/setup",
	// The hub's chats: lever's message store keeps them (chatapi.go).
	"/api/v1/chat",
	"/api/v1/messages",
	"/api/v1/message-channels",
	"/api/v1/conversations",
	"/api/v1/notifications",
	"/api/v1/messaging", // cross-project messaging: capabilities, target resolution
}

// brokerWritePrefixes are lower case, with no trailing slash on purpose: the
// /api/v1/brokers group (create, join, by-id) and the runtime-brokers group.
var brokerWritePrefixes = []string{"/api/v1/brokers", "/api/v1/runtime-brokers"}

// loginPathPrefix is the hub's login route, bare or /auth/login/<provider>.
const loginPathPrefix = "/auth/login"

// isLoginPath excludes the callback route, which refusedRoute refuses.
func isLoginPath(p string) bool {
	return p == loginPathPrefix || strings.HasPrefix(p, loginPathPrefix+"/")
}

// loginReturnTarget picks the redirect after an intercepted sign-in. The
// value is caller-chosen: only an in-app absolute path passes, else "/"
// ("//evil.test" and "/\evil.test" would make an open redirect).
func loginReturnTarget(v string) string {
	if !strings.HasPrefix(v, "/") ||
		strings.HasPrefix(v, "//") || strings.HasPrefix(v, "/\\") {
		return "/"
	}
	if u, err := url.Parse(v); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return v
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
	DecisionDenyRevoked      Decision = "deny-revoked"
	DecisionDenyMint         Decision = "deny-credential-mint"
	DecisionDenyRoute        Decision = "deny-route"
	DecisionDenyNoSession    Decision = "deny-no-session"
	DecisionLoginRedirect    Decision = "login-redirect"
	DecisionHubSession       Decision = "hub-session"
	DecisionHubSessionFailed Decision = "hub-session-failed"
	// DecisionHubSessionRefused: the login has no recorded hub user, or the
	// hub's session belongs to another one.
	DecisionHubSessionRefused Decision = "hub-session-refused"
)

// AuditLine is emitted once per request. It never carries the session value.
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
	// Contact, Agent and Count describe an operator-view read. Never message
	// text.
	Contact string `json:"contact,omitempty"`
	Agent   string `json:"agent,omitempty"`
	Count   *int   `json:"count,omitempty"`
	// AudioSeconds and LatencyMS describe a dictation clip. Never the audio
	// or text.
	AudioSeconds float64 `json:"audio_seconds,omitempty"`
	LatencyMS    int64   `json:"latency_ms,omitempty"`
	// MessageID and Chars describe a read-aloud request. Never the text.
	MessageID string `json:"message_id,omitempty"`
	Chars     int    `json:"chars,omitempty"`
	// Error is why an allowed request got no hub answer (502); the
	// transport's diagnosis goes here, not to the client.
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

// responseHeaderTimeout is a last-resort guard against a wedged jail, not a
// latency budget.
const responseHeaderTimeout = 45 * time.Second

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
// Sec-Fetch-Dest document. Entry pages change nothing on GET and forbid
// framing, and the page's later requests meet the strict rule.
func entryNavigation(r *http.Request, site string, chatPage bool) bool {
	switch strings.ToLower(site) {
	case "cross-site", "same-site":
	default:
		return false
	}
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		len(r.Header.Values("Origin")) == 0 &&
		topLevelNavigation(r) && entryPage(r.URL.Path, chatPage)
}

func topLevelNavigation(r *http.Request) bool {
	mode, dest := r.Header.Values("Sec-Fetch-Mode"), r.Header.Values("Sec-Fetch-Dest")
	return len(mode) == 1 && strings.EqualFold(mode[0], "navigate") &&
		len(dest) == 1 && strings.EqualFold(dest[0], "document")
}

// entryPage: "/" and, when on, the chat page and its stable agent links
// (/lever/go/). p is the decoded path.
func entryPage(p string, chatPage bool) bool {
	if p == "/" {
		return true
	}
	if !chatPage {
		return false
	}
	if p == chatPagePath {
		return true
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

// denyFraming forbids framing an entry page without relying on the hub's
// X-Frame-Options. A second CSP header only narrows the hub's. (The /lever/
// entry pages, /lever/go/ included, are answered by the proxy itself and
// never reach the hub; answerChat sets their framing headers.)
func denyFraming(resp *http.Response) {
	if resp.Request == nil || !entryPage(resp.Request.URL.Path, true) {
		return
	}
	resp.Header.Add("Content-Security-Policy", "frame-ancestors 'none'")
	resp.Header.Set("X-Frame-Options", "DENY")
}

// ctxState carries the session and audit line from the gate to the
// ReverseProxy hooks.
type ctxState struct {
	line   *AuditLine
	cookie string
	// retry: the hub rejected the session. ModifyResponse runs before
	// ReverseProxy writes anything, so one flag serves the gate and
	// sessionRetryWriter.
	retry bool
	// retryable: first attempt of a bodiless request; a POST is never replayed.
	retryable bool
	// stale: rejected on a non-repeatable attempt; the gate drops the session.
	stale bool
	// retried: a just-minted session is not stale.
	retried bool
	// login is "" when AllowedUsers is empty and nothing verified it.
	login string
}

type ctxStateKey struct{}

func stateFrom(r *http.Request) *ctxState {
	s, _ := r.Context().Value(ctxStateKey{}).(*ctxState)
	return s
}

// NewHandler returns the gate in front of the reverse proxy.
func NewHandler(cfg Config) http.Handler {
	g := &gate{cfg: cfg, rp: newReverseProxy(cfg)}
	if cfg.ChatAgent != "" {
		g.chat = newChatPage(cfg)
		if cfg.Chat != nil {
			g.events = newChatEvents()
			g.events.changed = g.chat.forgetAgents
		}
		if cfg.Files != nil {
			g.files = newFilesState(*cfg.Files)
		}
		if cfg.Voice != nil {
			g.voice = newVoiceState(*cfg.Voice)
			if cfg.Voice.Speech != nil {
				g.speak = newSpeakState(*cfg.Voice.Speech)
			}
		}
		if cfg.Push != nil {
			g.push = cfg.Push
			cfg.Push.attach(g)
		}
	}
	return g
}

func newReverseProxy(cfg Config) *httputil.ReverseProxy {
	rp := &httputil.ReverseProxy{
		Rewrite:        rewriteUpstream(cfg.Target, cfg.identityHeader()),
		ModifyResponse: completeAudit(cfg.Audit),
		ErrorHandler:   upstreamFailed(cfg.Audit),
	}
	if cfg.DialContext != nil {
		rp.Transport = jailTransport(cfg.DialContext)
	}
	return rp
}

func rewriteUpstream(target *url.URL, identityHeader string) func(*httputil.ProxyRequest) {
	return func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		// The injected session is the only identity the hub sees. scion trusts
		// any Authorization header, and would honor a client scion_sess. The
		// identity header and Tailscale-* are for the gate, never the hub.
		pr.Out.Header.Del("Authorization")
		pr.Out.Header.Del("Cookie")
		pr.Out.Header.Del(identityHeader)
		for k := range pr.Out.Header {
			if clientIdentityHeader(k) {
				// Del would canonicalize k and miss a non-canonical key, which
				// the hub canonicalizes on receipt.
				delete(pr.Out.Header, k)
			}
		}
		if s := stateFrom(pr.In); s != nil && s.cookie != "" {
			pr.Out.Header.Set("Cookie", sessionCookieName+"="+s.cookie)
		}
		pr.SetXForwarded()
	}
}

// clientIdentityHeader reports headers scion's auth middleware reads as
// identity or credentials (besides Authorization and Cookie): never the
// client's to send. The hub trusts hubauth.Header as an admin-grade
// assertion on any route, so a client copy must never reach it.
func clientIdentityHeader(k string) bool {
	k = strings.ToLower(k)
	switch {
	case strings.HasPrefix(k, "tailscale-"),
		strings.HasPrefix(k, "x-scion-"),
		strings.HasPrefix(k, "x-forwarded-user-"):
		return true
	}
	switch k {
	case "x-goog-iap-jwt-assertion", "x-api-key", strings.ToLower(hubauth.Header):
		return true
	}
	return false
}

func completeAudit(audit func(AuditLine)) func(*http.Response) error {
	return func(resp *http.Response) error {
		// The client must never hold a hub credential, including the fresh
		// cookie the hub mints on every cookie-less request.
		resp.Header.Del("Set-Cookie")
		sandboxAPIDocument(resp)
		denyFraming(resp)
		if s := stateFrom(resp.Request); s != nil {
			if s.retryable && sessionRejected(resp) {
				// The gate retries with a new session; that attempt is audited.
				s.retry = true
				return nil
			}
			if !s.retried && sessionRejected(resp) {
				s.stale = true
			}
			if s.line != nil && audit != nil {
				s.line.Status = resp.StatusCode
				audit(*s.line)
			}
		}
		return nil
	}
}

// sandboxAPIDocument puts every /api/ response in a CSP sandbox. The hub
// serves agent-written files inline with script allowed; opened as a page
// here they would run on the SPA's origin with the injected session. A
// sandboxed document has an opaque origin ("Origin: null", refused) and runs
// no script. fetch ignores a response CSP. nosniff stops JSON being read as
// HTML.
func sandboxAPIDocument(resp *http.Response) {
	if resp.Request == nil || !strings.HasPrefix(resp.Request.URL.Path, "/api/") {
		return
	}
	resp.Header.Add("Content-Security-Policy", "sandbox")
	resp.Header.Set("X-Content-Type-Options", "nosniff")
}

// upstreamFailed completes the audit line when the round trip failed and
// ModifyResponse never ran.
func upstreamFailed(audit func(AuditLine)) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		if s := stateFrom(r); s != nil && s.line != nil {
			s.line.Status = http.StatusBadGateway
			if err != nil {
				s.line.Error = err.Error()
			}
			switch {
			case audit != nil:
				audit(*s.line)
			case err != nil:
				slog.Warn("upstream request failed", "err", err)
			}
		}
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}
}

// jailTransport is http.Transport with the dial replaced, not a custom
// RoundTripper: ReverseProxy needs its upgrade handling for WebSockets.
func jailTransport(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dial
	// An HTTP_PROXY must never send hub traffic, with the session, off the host.
	t.Proxy = nil
	// The jail dial returns once the child starts, so a wedged machine would
	// otherwise hold the request forever. Bodies and upgrades run on.
	t.ResponseHeaderTimeout = responseHeaderTimeout
	return t
}

// checkOrigin applies the browser-provenance rules: at most one Origin,
// equal to https://<serveHost>; at most one Sec-Fetch-Site, same-origin or
// none unless entryNavigation admits it. A request with neither header
// passes; hostAllowed covers that case.
func checkOrigin(r *http.Request, serveHost string, chatPage bool) (Decision, string) {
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
		if !secFetchSiteAllowed(sfs[0]) && !entryNavigation(r, sfs[0], chatPage) {
			return DecisionDenyOrigin, "cross-site request refused"
		}
	}
	return "", ""
}

type gate struct {
	cfg      Config
	rp       *httputil.ReverseProxy
	chat     *chatPage   // nil unless Config.ChatAgent is set
	events   *chatEvents // nil unless Config.Chat and ChatAgent are set
	push     *Push       // nil unless Config.Push and ChatAgent are set
	files    *filesState // nil unless Config.Files and ChatAgent are set
	voice    *voiceState // nil unless Config.Voice and ChatAgent are set
	speak    *speakState // nil unless Config.Voice.Speech is set too
	wakes    wakeLimiter // the chat page's wake route, one per agent a minute
	activity activityLimiter
	// wakeWaitFor overrides wakeAnswerWait (tests).
	wakeWaitFor time.Duration
	live        liveRequests
	// revokeEvery overrides revokePoll (tests).
	revokeEvery time.Duration
	newConvs    wakeLimiter
	newConv     newConvOp
	// newConvWaitFor overrides newConvAnswerWait (tests).
	newConvWaitFor time.Duration
	spawnedList    spawnedCache
	// eventsEvery overrides chatEventsKeepAlive (tests).
	eventsEvery time.Duration
}

func (g *gate) audit(line AuditLine) {
	if g.cfg.Audit != nil {
		g.cfg.Audit(line)
	}
}

func (g *gate) deny(w http.ResponseWriter, line *AuditLine, status int, decision Decision, msg string) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	http.Error(w, msg, status)
}

// denyNavigation is deny answered as a small HTML page (a phone may offer
// text/plain as a download). No script; msg is escaped anyway.
func (g *gate) denyNavigation(w http.ResponseWriter, r *http.Request, line *AuditLine, status int, decision Decision, msg string) {
	line.Decision, line.Status = decision, status
	g.audit(*line)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, refusalPage(msg))
	}
}

func refusalPage(msg string) string {
	return `<!doctype html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width, initial-scale=1"><title>Refused</title></head>` +
		`<body><p>` + html.EscapeString(msg) + `</p><p><a href="/">Open the chat</a></p></body></html>` + "\n"
}

func (g *gate) denyNoSession(w http.ResponseWriter, line *AuditLine) {
	g.deny(w, line, http.StatusBadGateway, DecisionDenyNoSession,
		"hub login failed — see "+cmp.Or(g.cfg.LogPath, DefaultLogPath))
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := g.cfg
	// Decide on the whole login; audit only bounded copies of caller text.
	login := r.Header.Get(cfg.identityHeader())
	line := AuditLine{Time: time.Now().UTC(), TSLogin: truncateAudit(login), Method: truncateAudit(r.Method), Path: truncateAudit(r.URL.Path)}
	if msg := unsafePath(r); msg != "" {
		g.deny(w, &line, http.StatusBadRequest, DecisionDenyPath, msg)
		return
	}

	if !g.authorize(w, r, &line, login) {
		return
	}
	// operatorFor: the header is verified only when AllowedUsers pins it.
	operator := g.operatorFor(login)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer g.track(operator, cancel)()
	r = r.WithContext(ctx)
	line.Decision = DecisionAllow
	// ModifyResponse/ErrorHandler set Status and audit.
	state := &ctxState{line: &line, login: operator}

	// A sign-in navigation is answered here, never forwarded: the session
	// comes from the login driver, not the hub's login page. The driver dials
	// the hub directly, so it cannot recurse here.
	if isLoginPath(r.URL.Path) && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		g.serveLogin(w, r, &line, operator)
		return
	}

	cookie, err := cfg.Session.Cookie(r.Context(), operator)
	if err != nil {
		g.denyNoSession(w, &line)
		return
	}
	state.cookie = cookie
	// The chat page claims only GET/HEAD "/" and /lever; a contact's other
	// requests go to the fence.
	if g.serveChatPage(w, r, &line, operator, cookie) {
		return
	}
	if _, isContact := cfg.Contacts[operator]; isContact && operator != "" {
		if !g.fenceContact(w, r, &line) {
			return
		}
	}
	// The body is consumed by the time forward retries.
	state.retryable = r.Method == http.MethodGet || r.Method == http.MethodHead
	g.forward(w, r, state, operator)
}

// operatorFor is the identity asserted to the hub (session cache key, hub
// login). The header counts only when AllowedUsers pins it: unverified, it
// must not become a hub user row, so the hub gets the unnamed operator.
// Called after authorize.
func (g *gate) operatorFor(login string) string {
	if len(g.cfg.AllowedUsers) == 0 {
		return ""
	}
	return login
}

// loginCurrent fails closed on any error from Config.LoginCurrent.
func (g *gate) loginCurrent(login string) bool {
	return g.cfg.LoginCurrent == nil || g.cfg.LoginCurrent(login) == nil
}

// authorize runs every check that decides whether a request may reach the
// hub, denying and auditing on the first failure.
func (g *gate) authorize(w http.ResponseWriter, r *http.Request, line *AuditLine, login string) bool {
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

	if decision, msg := checkOrigin(r, cfg.ServeHost, g.chat != nil); decision != "" {
		if topLevelNavigation(r) {
			g.denyNavigation(w, r, line, http.StatusForbidden, decision, msg)
		} else {
			g.deny(w, line, http.StatusForbidden, decision, msg)
		}
		return false
	}
	if len(cfg.AllowedUsers) > 0 {
		hdr := cfg.identityHeader()
		// A second value is one the gate ignores and something downstream
		// might not; a comma-joined value is what an APPENDING front produces.
		// config.validRemoteLogin keeps commas out of allowed_users.
		if logins := r.Header.Values(hdr); len(logins) > 1 {
			g.deny(w, line, http.StatusForbidden, DecisionDenyUser, "multiple "+hdr+" headers refused")
			return false
		}
		if strings.Contains(login, ",") {
			g.deny(w, line, http.StatusForbidden, DecisionDenyUser, "a comma-joined "+hdr+" value refused")
			return false
		}
		if !slices.Contains(cfg.AllowedUsers, login) {
			g.deny(w, line, http.StatusForbidden, DecisionDenyUser, "identity not allowed")
			return false
		}
	}
	if !g.loginCurrent(g.operatorFor(login)) {
		g.deny(w, line, http.StatusForbidden, DecisionDenyRevoked, "this login's access changed; it is refused until `lever apply` completes")
		return false
	}
	if cfg.Session == nil {
		g.deny(w, line, http.StatusServiceUnavailable, DecisionDenyNoSession, "remote login not configured")
		return false
	}
	if mintsCredential(r.Method, r.URL.Path) {
		g.deny(w, line, http.StatusForbidden, DecisionDenyMint, "the remote proxy does not hand out hub credentials")
		return false
	}
	if refusedRoute(r.Method, r.URL.Path, r.URL.Query()) {
		g.deny(w, line, http.StatusForbidden, DecisionDenyRoute, "the remote proxy does not forward this route")
		return false
	}
	// Set last, so a denied line carries no reason.
	line.Reason = navigationReason(r)
	return true
}

func (g *gate) serveLogin(w http.ResponseWriter, r *http.Request, line *AuditLine, operator string) {
	if _, err := g.cfg.Session.Cookie(r.Context(), operator); err != nil {
		g.denyNoSession(w, line)
		return
	}
	line.Decision, line.Status = DecisionLoginRedirect, http.StatusFound
	g.audit(*line)
	http.Redirect(w, r, loginReturnTarget(r.URL.Query().Get("returnTo")), http.StatusFound)
}

// forward retries a bodiless request once with a new session when the hub
// rejects the first.
func (g *gate) forward(w http.ResponseWriter, r *http.Request, state *ctxState, operator string) {
	if !state.retryable {
		r = r.WithContext(context.WithValue(r.Context(), ctxStateKey{}, state))
		g.rp.ServeHTTP(w, r)
		if state.stale {
			g.cfg.Session.Invalidate(operator, state.cookie)
		}
		return
	}

	first := r.WithContext(context.WithValue(r.Context(), ctxStateKey{}, state))
	g.rp.ServeHTTP(&sessionRetryWriter{ResponseWriter: w, state: state}, first)
	if !state.retry {
		return
	}
	// Replace the session rather than land the browser on a login page it
	// cannot complete.
	g.cfg.Session.Invalidate(operator, state.cookie)
	cookie, err := g.cfg.Session.Cookie(r.Context(), operator)
	if err != nil {
		g.denyNoSession(w, state.line)
		return
	}
	// retryable stays false: one retry, then the hub's answer stands.
	again := &ctxState{line: state.line, cookie: cookie, retried: true, login: state.login}
	g.rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxStateKey{}, again)))
}

// sessionRejected reports whether the hub means "unknown session": 401, or
// a 302 to its login page. A 403 refuses an action, which a new session
// would not change. A login redirect with ?error= comes only from scion's
// OAuth callback; counting it would let any client force a login per
// request.
func sessionRejected(resp *http.Response) bool {
	if resp.StatusCode == http.StatusUnauthorized {
		return true
	}
	if resp.StatusCode != http.StatusFound {
		return false
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || u.Scheme != "" || u.Host != "" {
		return false
	}
	if u.Path != "/login" && !isLoginPath(u.Path) {
		return false
	}
	return !u.Query().Has("error")
}

// sessionRetryWriter withholds a response the gate is about to replace.
// ModifyResponse has decided the retry before WriteHeader lands here.
type sessionRetryWriter struct {
	http.ResponseWriter
	state   *ctxState
	swallow bool
}

func (w *sessionRetryWriter) WriteHeader(status int) {
	if w.state.retry {
		clear(w.ResponseWriter.Header())
		w.swallow = true
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *sessionRetryWriter) Write(p []byte) (int, error) {
	if w.swallow {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *sessionRetryWriter) Flush() {
	if w.swallow {
		return
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets ResponseController reach Hijack for the hub's WebSocket
// upgrades (a 101 is never a session rejection).
func (w *sessionRetryWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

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
