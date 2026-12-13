package remoteproxy

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"sync"
	"time"
)

// The manager's new conversation (now one of the lifecycle verbs,
// lifecycle.go, which also holds its runs): POST /lever/api/new-conversation asks lever
// (Config.NewConversation) to back the manager's conversation up and start it
// again in a fresh session, and answers with the change's id; POST
// /lever/api/new-conversation/status with that id says how the change ended.
// The page follows the change by its result: the manager can stop and start
// again between two reads of the list. The operator's logins only: a contact
// never resets the manager. Refusals are fixed words; lever's text never
// reaches the page or the audit line.

// New conversation audit decisions.
const (
	DecisionNewConversation       Decision = "remote-new-conversation"
	DecisionDenyNewConversation   Decision = "deny-new-conversation"
	DecisionNewConversationResult Decision = "remote-new-conversation-result" // the late answer, one more line
	DecisionNewConversationStatus Decision = "remote-new-conversation-status" // a read of the run's state
)

// Config.NewConversation's refusals that changed nothing.
var (
	ErrConversationBusy   = errors.New("the manager is in the middle of a turn")
	ErrConversationLocked = errors.New("another change to the manager is running")
	// ErrConversationNotAllowed: lever.yaml does not make the login an
	// operator (Config.NewConversation decides it again).
	ErrConversationNotAllowed = errors.New("the login is not an operator")
)

const (
	newConvPath       = "/lever/api/new-conversation"
	newConvStatusPath = newConvPath + "/status"
	// newConvAnswerWait is how long the route waits before it answers 202:
	// the refusals (busy, locked) come in seconds, the start takes a minute.
	newConvAnswerWait = 5 * time.Second
	// newConvBudget bounds the whole change, which outlives the request.
	newConvBudget  = 15 * time.Minute
	newConvBodyMax = 256
)

func (g *gate) newConvWait() time.Duration {
	if g.newConvWaitFor > 0 {
		return g.newConvWaitFor
	}
	return newConvAnswerWait
}

// newConvOp is the latest change the route started; its result stays until
// the next one.
type newConvOp struct {
	mu      sync.Mutex
	id      string
	running bool
	backup  string // "" when the home held no conversation to back up
	word    string // the failure's word; "" on success
	reason  string // the broker's reason of a failure, one token, or ""
}

func (o *newConvOp) busy() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.running
}

// begin starts a change, or reports false while one runs.
func (o *newConvOp) begin() (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.running {
		return "", false
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	o.id, o.running, o.backup, o.word, o.reason = hex.EncodeToString(b[:]), true, "", "", ""
	return o.id, true
}

func (o *newConvOp) endWith(id, backup, word, reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.id == id {
		o.running, o.backup, o.word, o.reason = false, backup, word, reason
	}
}

// status answers for id: running, ok (with the backup) or failed (with the
// word); found is false for an id the proxy does not hold.
func (o *newConvOp) status(id string) (body map[string]string, found bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if id == "" || subtle.ConstantTimeCompare([]byte(id), []byte(o.id)) != 1 {
		return nil, false
	}
	switch {
	case o.running:
		return map[string]string{"state": "running"}, true
	case o.word != "" && o.reason != "":
		return map[string]string{"state": "failed", "error": o.word, "reason": o.reason}, true
	case o.word != "":
		return map[string]string{"state": "failed", "error": o.word}, true
	case o.backup != "":
		return map[string]string{"state": "ok", "backup": o.backup}, true
	}
	return map[string]string{"state": "ok"}, true
}

// serveNewConversation answers the manager's new conversation and its
// status on their first paths (newConvPath, newConvStatusPath), which the
// page still calls: the same runs as /lever/api/agents/{manager}/
// new-conversation and /status (lifecycle.go).
func (g *gate) serveNewConversation(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer) {
	if r.URL.Path == newConvStatusPath {
		g.serveLifecycleStatus(w, r, line, v, g.cfg.ChatAgent, DecisionNewConversationStatus)
		return
	}
	g.serveLifecycle(w, r, line, v, g.cfg.ChatAgent, VerbNewConversation)
}

func newConvFailure(err error) (int, string) {
	switch {
	case errors.Is(err, ErrConversationBusy):
		return http.StatusConflict, "busy"
	case errors.Is(err, ErrConversationLocked):
		return http.StatusConflict, "in-progress"
	case errors.Is(err, ErrConversationNotAllowed):
		return http.StatusForbidden, "not-allowed"
	case errors.Is(err, context.DeadlineExceeded):
		// The run goes on in its own session; the proxy stopped waiting.
		return http.StatusGatewayTimeout, "timeout"
	}
	return http.StatusBadGateway, "failed"
}
