package remoteproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
)

// The operator's read-only view of contact conversations.
//
// The proxy keeps only the route's shape: operator logins only, GET and
// HEAD only, a contact login and an agent name from the path. The broker
// reads the contact's room from its message store with the operator as the
// reader, and decides by its rooms table whether the operator may (an
// operator may read every room of its instance). Nothing is posted and no
// read mark moves: the contact's mark only marks which agent rows it has
// not read yet.

const chatContactsPath = "/lever/api/contacts"

// Operator view audit decisions.
const (
	DecisionOperatorView     Decision = "operator-view"
	DecisionDenyOperatorView Decision = "deny-operator-view"
)

type contactAgent struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	State string `json:"state"`
}

type contactEntry struct {
	Login   string         `json:"login"`
	Agents  []contactAgent `json:"agents"`
	NoFiles bool           `json:"noFiles,omitempty"`
}

type contactsAnswer struct {
	Contacts []contactEntry `json:"contacts"`
}

// opViewTarget splits the ESCAPED path, so a "/" inside a login (legal in
// allowed_users) stays in its segment; pathcheck.go refuses such a path
// before it gets here.
func opViewTarget(escaped string) (login, name string, list, files, ok bool) {
	if escaped == chatContactsPath {
		return "", "", true, false, true
	}
	rest, found := strings.CutPrefix(escaped, chatContactsPath+"/")
	if !found {
		return "", "", false, false, false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[1] != "agents" || parts[3] != "messages" && parts[3] != "files" {
		return "", "", false, false, false
	}
	l, err1 := url.PathUnescape(parts[0])
	n, err2 := url.PathUnescape(parts[2])
	if err1 != nil || err2 != nil || l == "" || !agentNameRE.MatchString(n) {
		return "", "", false, false, false
	}
	return l, n, false, parts[3] == "files", true
}

func (g *gate) contactLogins() []string {
	var out []string
	for _, l := range g.cfg.AllowedUsers {
		if _, ok := g.cfg.Contacts[l]; ok && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (g *gate) serveOperatorView(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer) {
	if v.tier != config.TierOperator {
		g.deny(w, line, http.StatusForbidden, DecisionDenyContact, "a contact may only chat with its agents")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		g.refuseView(w, r, line, http.StatusMethodNotAllowed, "method")
		return
	}
	login, name, list, files, ok := opViewTarget(r.URL.EscapedPath())
	if !ok {
		g.refuseView(w, r, line, http.StatusNotFound, "not-found")
		return
	}
	if list {
		g.serveContactList(w, r, line)
		return
	}
	if !files {
		// The broker decides who may read the room.
		g.serveContactHistory(w, r, line, v, login, name)
		return
	}
	agents, isContact := g.cfg.Contacts[login]
	if !isContact || !slices.Contains(agents, name) {
		g.refuseView(w, r, line, http.StatusNotFound, "not-found")
		return
	}
	g.serveContactFiles(w, r, line, v, login, name)
}

// serveContactFiles answers from the files ledger alone; downloads go through
// the normal route, where mayDownload lets an operator fetch.
func (g *gate) serveContactFiles(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, login, name string) {
	line.Contact, line.Agent = truncateAudit(login), truncateAudit(name)
	if !g.filesOnFor(login) || !g.filesOnFor(v.login) {
		g.refuseView(w, r, line, http.StatusNotFound, "not-found")
		return
	}
	files, err := g.filesFor(name, login)
	if err != nil {
		line.Error = err.Error()
		g.refuseView(w, r, line, http.StatusServiceUnavailable, "unavailable")
		return
	}
	n := len(files)
	line.Count = &n
	g.answerViewJSON(w, r, line, DecisionOperatorView, http.StatusOK, map[string]any{"files": files})
}

// serveContactList uses config, the hub's records and the labels.
func (g *gate) serveContactList(w http.ResponseWriter, r *http.Request, line *AuditLine) {
	recs, err := g.records(r.Context())
	labels := g.labels()
	ans := contactsAnswer{Contacts: []contactEntry{}}
	for _, login := range g.contactLogins() {
		e := contactEntry{Login: login, Agents: []contactAgent{}, NoFiles: g.files != nil && !g.filesOnFor(login)}
		for _, n := range managerFirst(g.cfg.ChatAgent, g.cfg.Contacts[login]) {
			rec, found := recs[n]
			down := err != nil
			if found && !validHubID(rec.ID) {
				rec, down = AgentRecord{}, true
			}
			state, _ := agentState(rec, found, down)
			e.Agents = append(e.Agents, contactAgent{Name: n, Label: labels[n], State: state})
		}
		ans.Contacts = append(ans.Contacts, e)
	}
	n := len(ans.Contacts)
	line.Count = &n
	g.answerViewJSON(w, r, line, DecisionOperatorView, http.StatusOK, ans)
}

func (g *gate) refuseView(w http.ResponseWriter, r *http.Request, line *AuditLine, status int, word string) {
	line.Reason = word
	g.answerViewJSON(w, r, line, DecisionDenyOperatorView, status, map[string]string{"error": word})
}

// answerViewJSON writes an inert document (like serveAgents).
func (g *gate) answerViewJSON(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, body any) {
	b, err := json.Marshal(body)
	if err != nil {
		b, status, decision = []byte(`{"error":"unavailable"}`), http.StatusBadGateway, DecisionDenyOperatorView
	}
	g.answerChat(w, line, decision, status, func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, append(b, '\n'), r)
}

// viewPageMax is the most rows one view page asks for.
const viewPageMax = 200

// viewRow is one stored message as the operator sees it. Read is false for
// an agent row the contact has not read yet.
type viewRow struct {
	ID        string `json:"id"`
	From      string `json:"from"` // "contact" | "agent"
	Text      string `json:"text"`
	CreatedAt string `json:"createdAt"`
	Read      bool   `json:"read"`
	Imported  bool   `json:"imported,omitempty"`
}

type viewAnswer struct {
	Contact  string    `json:"contact"`
	Agent    string    `json:"agent"`
	Messages []viewRow `json:"messages"`
	// NextCursor is the id to pass as before for the older page; empty when
	// there is none.
	NextCursor string `json:"nextCursor,omitempty"`
}

// viewQuery keeps only limit and before: nothing else of the request
// reaches the broker.
func viewQuery(q url.Values) (before string, limit int, ok bool) {
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > viewPageMax {
			return "", 0, false
		}
		limit = n
	}
	before = q.Get("before")
	if len(before) > maxChatIDLen {
		return "", 0, false
	}
	return before, limit, true
}

// serveContactHistory reads login's room with name, with v as the reader.
// A broker refusal keeps its status: 403 when the operator may not read it.
func (g *gate) serveContactHistory(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, login, name string) {
	line.Contact, line.Agent = truncateAudit(login), truncateAudit(name)
	if g.cfg.Chat == nil {
		g.refuseView(w, r, line, http.StatusServiceUnavailable, "unavailable")
		return
	}
	before, limit, ok := viewQuery(r.URL.Query())
	if !ok {
		g.refuseView(w, r, line, http.StatusBadRequest, "bad-query")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), chatBackendWait)
	defer cancel()
	page, err := g.cfg.Chat.History(ctx, v.login, login, name, before, limit)
	if err != nil {
		status, word := chatRefusal(err)
		if status == http.StatusServiceUnavailable {
			line.Error = truncateAudit(err.Error())
		}
		g.refuseView(w, r, line, status, word)
		return
	}
	unread := map[string]bool{}
	for _, id := range page.Unread {
		unread[id] = true
	}
	ans := viewAnswer{Contact: login, Agent: name, Messages: make([]viewRow, 0, len(page.Messages))}
	for _, m := range page.Messages {
		from := "agent"
		if m.Dir == "in" {
			from = "contact"
		}
		ans.Messages = append(ans.Messages, viewRow{ID: m.ID, From: from, Text: m.Text,
			CreatedAt: m.Time.UTC().Format(time.RFC3339Nano), Read: !unread[m.ID], Imported: m.Imported})
	}
	if page.More && len(page.Messages) > 0 {
		ans.NextCursor = page.Messages[0].ID
	}
	n := len(ans.Messages)
	line.Count = &n
	g.answerViewJSON(w, r, line, DecisionOperatorView, http.StatusOK, ans)
}
