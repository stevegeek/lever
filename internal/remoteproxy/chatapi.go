package remoteproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
)

// The chat routes. The broker keeps every chat (its message store) and
// decides every request by its rooms table; the proxy only says who asks.
// It passes the login the gate verified, as both the reader and the room's
// person, and never a body, query or header value in their place. It makes
// no room decision of its own: a broker 403 is the page's 403, for an
// operator and a contact alike. The one check it adds is the contact gate
// (Config.ContactSession): a contact's post waits until the agent's session
// started fresh with the current skill.
//
//	GET  /lever/api/conversations/{agent}/messages?before=&limit=  200 ChatPage
//	POST /lever/api/conversations/{agent}/messages {text, key}     201 new, 200 replay
//	POST /lever/api/conversations/{agent}/read {id}                204
//	GET  /lever/api/events                                         SSE (chatevents.go)
//
// Errors are {"error": "<word>"}, the word from a fixed list: no broker or
// backend text reaches the page.

const (
	chatConversationsPath = "/lever/api/conversations/"
	chatEventsPath        = "/lever/api/events"
	// chatPostLimit bounds a post: 16,000 characters of up to four bytes,
	// JSON-escaped, fit with room to spare.
	chatPostLimit = 256 << 10
	// chatReadLimit bounds a read mark's body.
	chatReadLimit = 4 << 10
	// chatPageMax is the most messages one page may ask for (the broker's
	// cap is the same).
	chatPageMax = 200
	// chatBackendWait bounds one backend call for a page request.
	chatBackendWait = 30 * time.Second
	// maxChatIDLen bounds a message id taken from the page.
	maxChatIDLen = 128
)

// Chat audit decisions.
const (
	DecisionChat     Decision = "chat"
	DecisionDenyChat Decision = "deny-chat"
)

// ChatMessage is one message as the page shows it.
type ChatMessage struct {
	ID string `json:"id"`
	// Dir is "in" from the person, "out" from the agent; the backend derives
	// it from the broker's sender.
	Dir      string    `json:"dir"`
	Text     string    `json:"text"`
	Time     time.Time `json:"time"`
	Delivery string    `json:"delivery,omitempty"`
	Imported bool      `json:"imported,omitempty"`
}

// ChatPage is one page of a chat, newest last.
type ChatPage struct {
	Messages []ChatMessage `json:"messages"`
	More     bool          `json:"more"`
	// Unread is the ids of Messages the room's person has not read: from the
	// agent, after its mark. The operator view marks them; a person's own
	// page never sends it.
	Unread []string `json:"-"`
}

// ChatEvent is a hint that a chat changed: no text. Kind is the broker's
// "message", "delivery" or "read", or the proxy's own "reload" (events may
// have been missed) and "open" (a backend's sign that its stream is up).
type ChatEvent struct {
	Kind, Login, Agent, ID string
	FromAgent              bool
}

// Chat event kinds.
const (
	ChatEventMessage  = "message"
	ChatEventDelivery = "delivery"
	ChatEventRead     = "read"
	ChatEventImport   = "import" // old hub history was written to the room
	ChatEventReload   = "reload"
	ChatEventOpen     = "open"
)

// ChatAgentSummary is a login's view of its chat with one agent.
type ChatAgentSummary struct {
	Unread    int
	LastOther time.Time // the newest message from the agent; zero: none
	LastID    string
}

// ChatError is a broker refusal: its HTTP status and its reason word. The
// proxy turns it into one of the page's fixed words (chatRefusal).
type ChatError struct {
	Status int
	Word   string
}

func (e *ChatError) Error() string {
	return "chat: HTTP " + strconv.Itoa(e.Status) + " " + e.Word
}

// ChatBackend is the broker's chat, over its operator socket.
type ChatBackend interface {
	// Send posts text as login's into its chat with agent. created is false
	// for a replay of key with the same text.
	Send(ctx context.Context, login, agent, key, text string) (m ChatMessage, created bool, err error)
	// History reads the room of (login, agent) as reader. reader == login for a person's own chat.
	History(ctx context.Context, reader, login, agent, before string, limit int) (ChatPage, error)
	MarkRead(ctx context.Context, login, agent, id string) error
	// Summary answers for every agent login has a chat with, and only those.
	Summary(ctx context.Context, login string) (map[string]ChatAgentSummary, error)
	// Events streams every chat's changes. It calls each with Kind "open"
	// once the stream is up, and blocks until the stream ends.
	Events(ctx context.Context, each func(ChatEvent)) error
}

// conversationTarget splits a path under /lever/api/conversations/: agent
// and sub ("messages" or "read") of a well-formed path, or "" for any other
// path there.
func conversationTarget(p string) (agent, sub string, under bool) {
	rest, ok := strings.CutPrefix(p, chatConversationsPath)
	if !ok {
		if p == strings.TrimSuffix(chatConversationsPath, "/") {
			return "", "", true
		}
		return "", "", false
	}
	name, s, ok := strings.Cut(rest, "/")
	if !ok || !agentNameRE.MatchString(name) || (s != "messages" && s != "read") {
		return "", "", true
	}
	return name, s, true
}

// chatRefusal is the page's status and word for a backend error. Only
// fixed words leave: a ChatError's word passes only when listed for its
// status, and anything else is "unavailable".
func chatRefusal(err error) (int, string) {
	var ce *ChatError
	if !errors.As(err, &ce) {
		return http.StatusServiceUnavailable, "unavailable"
	}
	switch ce.Status {
	case http.StatusBadRequest:
		switch ce.Word {
		case "bad-text", "too-long", "empty", "bad-key", "bad-id", "bad-query":
			return http.StatusBadRequest, ce.Word
		}
		return http.StatusBadRequest, "bad-request"
	case http.StatusForbidden:
		return http.StatusForbidden, "not-allowed"
	case http.StatusTooManyRequests:
		switch ce.Word {
		case "rate", "busy":
			return http.StatusTooManyRequests, ce.Word
		}
		return http.StatusTooManyRequests, "rate"
	case http.StatusConflict:
		switch ce.Word {
		case "key-reused":
			return http.StatusConflict, ce.Word
		case "not-running", "no-record":
			// The page wakes the agent and posts again.
			return http.StatusConflict, "not-running"
		}
		return http.StatusConflict, "conflict"
	}
	return http.StatusServiceUnavailable, "unavailable"
}

func (g *gate) answerChatJSON(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, body any) {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			b, status, decision = []byte(`{"error":"unavailable"}`), http.StatusServiceUnavailable, DecisionDenyChat
		}
		b = append(b, '\n')
	}
	g.answerChat(w, line, decision, status, func() {
		if b != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		// Like every forwarded /api/ answer: opened as a page, an inert document.
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, b, r)
}

func (g *gate) refuseChat(w http.ResponseWriter, r *http.Request, line *AuditLine, status int, word string) {
	line.Reason = word
	g.answerChatJSON(w, r, line, DecisionDenyChat, status, map[string]string{"error": word})
}

// serveConversation answers the three conversation routes for v. agent is
// a well-formed name ("" for a malformed path) and sub its route.
func (g *gate) serveConversation(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent, sub string) {
	if agent == "" {
		g.refuseChat(w, r, line, http.StatusNotFound, "not-found")
		return
	}
	line.Agent = agent
	allow := "POST"
	if sub == "messages" {
		allow = "GET, HEAD, POST"
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if r.Method != http.MethodPost && !(sub == "messages" && read) {
		w.Header().Set("Allow", allow)
		g.refuseChat(w, r, line, http.StatusMethodNotAllowed, "method")
		return
	}
	b := g.cfg.Chat
	if b == nil {
		g.refuseChat(w, r, line, http.StatusServiceUnavailable, "unavailable")
		return
	}
	if r.Method == http.MethodPost {
		// checkOrigin lets a request with no Origin through; a post is a browser
		// write, so the proxy's own Origin is required.
		if !sameOriginWrite(r, g.cfg.ServeHost) {
			g.refuseChat(w, r, line, http.StatusForbidden, "origin")
			return
		}
		// JSON only: a cross-site form cannot send it without a preflight.
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
			g.refuseChat(w, r, line, http.StatusUnsupportedMediaType, "content-type")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), chatBackendWait)
	defer cancel()
	switch {
	case read:
		g.serveHistory(ctx, w, r, line, v, agent)
	case sub == "messages":
		g.servePost(ctx, w, r, line, v, agent)
	default:
		g.serveMarkRead(ctx, w, r, line, v, agent)
	}
}

// serveHistory takes only before and limit from the query.
func (g *gate) serveHistory(ctx context.Context, w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent string) {
	q := r.URL.Query()
	limit := 0
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > chatPageMax {
			g.refuseChat(w, r, line, http.StatusBadRequest, "bad-query")
			return
		}
		limit = n
	}
	before := q.Get("before")
	if len(before) > maxChatIDLen {
		g.refuseChat(w, r, line, http.StatusBadRequest, "bad-query")
		return
	}
	page, err := g.cfg.Chat.History(ctx, v.login, v.login, agent, before, limit)
	if err != nil {
		status, word := chatRefusal(err)
		g.refuseChat(w, r, line, status, word)
		return
	}
	if page.Messages == nil {
		page.Messages = []ChatMessage{}
	}
	n := len(page.Messages)
	line.Count = &n
	g.answerChatJSON(w, r, line, DecisionChat, http.StatusOK, page)
}

// readChatBody decodes exactly one JSON object with only the fields of
// out, within limit bytes.
func readChatBody(r *http.Request, limit int64, out any) (word string, ok bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return "bad-request", false
	}
	if int64(len(body)) > limit {
		return "too-long", false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(out) != nil || dec.More() {
		return "bad-request", false
	}
	return "", true
}

func (g *gate) servePost(ctx context.Context, w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent string) {
	var in struct {
		Text string `json:"text"`
		Key  string `json:"key"`
	}
	if word, ok := readChatBody(r, chatPostLimit, &in); !ok {
		g.refuseChat(w, r, line, http.StatusBadRequest, word)
		return
	}
	if v.tier != config.TierOperator {
		// A contact's words reach an agent only through a post, and a session
		// that may follow an older skill could trust a marker the contact
		// types. A nil check refuses every contact post.
		if fresh := g.cfg.ContactSession; fresh == nil || fresh(agent) != nil {
			g.refuseChat(w, r, line, http.StatusConflict, "not-fresh")
			return
		}
	}
	m, created, err := g.cfg.Chat.Send(ctx, v.login, agent, in.Key, in.Text)
	if err != nil {
		status, word := chatRefusal(err)
		g.refuseChat(w, r, line, status, word)
		return
	}
	g.chat.forgetAgents(v.login)
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	line.MessageID, line.Chars = truncateAudit(m.ID), len([]rune(in.Text))
	g.answerChatJSON(w, r, line, DecisionChat, status, m)
}

func (g *gate) serveMarkRead(ctx context.Context, w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent string) {
	var in struct {
		ID string `json:"id"`
	}
	if word, ok := readChatBody(r, chatReadLimit, &in); !ok {
		g.refuseChat(w, r, line, http.StatusBadRequest, word)
		return
	}
	if in.ID == "" || len(in.ID) > maxChatIDLen {
		g.refuseChat(w, r, line, http.StatusBadRequest, "bad-id")
		return
	}
	if err := g.cfg.Chat.MarkRead(ctx, v.login, agent, in.ID); err != nil {
		status, word := chatRefusal(err)
		g.refuseChat(w, r, line, status, word)
		return
	}
	// The list's unread count must not outlive the mark (agentsAnswerTTL).
	g.chat.forgetAgents(v.login)
	g.answerChatJSON(w, r, line, DecisionChat, http.StatusNoContent, nil)
}
