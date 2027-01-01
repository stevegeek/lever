package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// The wake route: POST /lever/api/agents/<name>/wake asks the broker (over its
// 0600 operator socket, Config.Wake) to resume a suspended worker, or for the
// operator a stopped one. The limiter runs last, and a broker refusal (4xx)
// gives the slot back, so a refused request never spends the agent's one wake
// a minute. Refusals are fixed words; the broker's text never reaches the page
// or the audit line.

// Wake audit decisions.
const (
	DecisionWake       Decision = "remote-wake"
	DecisionDenyWake   Decision = "deny-wake"
	DecisionWakeResult Decision = "remote-wake-result" // the broker's late answer, one more line
)

// WakeError carries the broker's HTTP status (0: the broker was not reached).
type WakeError struct {
	Status int
	// Reason is the broker's X-Lever-Reason on a refusal (broker.Reason*).
	Reason string
	// Changed is the broker's X-Lever-Changed: the refusal came after the
	// call changed the agent, so its rate-limit slots are spent.
	Changed bool
	Err     error
}

func (e *WakeError) Error() string {
	if e.Status == 0 {
		return "wake: " + e.Err.Error()
	}
	return "wake: HTTP " + strconv.Itoa(e.Status) + ": " + e.Err.Error()
}

func (e *WakeError) Unwrap() error { return e.Err }

const (
	chatAgentsPrefix = chatAgentsPath + "/"
	chatWakeSuffix   = "/wake"
	wakeEvery        = 60 * time.Second
	// wakeAnswerWait is how long the route waits for the broker before it
	// answers 202 anyway: the page polls the list for "running".
	wakeAnswerWait = 5 * time.Second
	// wakeBudget bounds the whole resume, which outlives the request.
	wakeBudget = 5 * time.Minute
)

// agentNameRE is config's agent name rule: the only names a wake path takes.
var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// wakeTarget reports whether p is under /lever/api/agents/: name is the
// agent of a well-formed wake path, or "" for any other path there.
func wakeTarget(p string) (name string, under bool) {
	rest, ok := strings.CutPrefix(p, chatAgentsPrefix)
	if !ok {
		return "", false
	}
	if n, ok := strings.CutSuffix(rest, chatWakeSuffix); ok && agentNameRE.MatchString(n) {
		return n, true
	}
	return "", true
}

// wakeLimiter allows one wake per agent per wakeEvery, across all logins.
type wakeLimiter struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
}

// give returns name's slot: the call it was taken for changed nothing.
func (l *wakeLimiter) give(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.last, name)
}

func (l *wakeLimiter) take(name string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	if t, ok := l.last[name]; ok && now.Sub(t) < wakeEvery {
		return false, wakeEvery - now.Sub(t)
	}
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	// The map holds at most the agents woken in the last minute.
	maps.DeleteFunc(l.last, func(_ string, t time.Time) bool { return now.Sub(t) >= wakeEvery })
	l.last[name] = now
	return true, 0
}

func (g *gate) wakeWait() time.Duration {
	if g.wakeWaitFor > 0 {
		return g.wakeWaitFor
	}
	return wakeAnswerWait
}

func (g *gate) serveWake(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, name string) {
	refuse := func(status int, word string, extra map[string]string) {
		line.Reason = word
		body := map[string]string{"error": word}
		maps.Copy(body, extra)
		g.answerWakeJSON(w, r, line, DecisionDenyWake, status, body)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		refuse(http.StatusMethodNotAllowed, "method", nil)
		return
	}
	// checkOrigin lets a request with no Origin through; a wake is a browser
	// POST, so the proxy's own Origin is required here (sameOriginWrite).
	if !sameOriginWrite(r, g.cfg.ServeHost) {
		refuse(http.StatusForbidden, "origin", nil)
		return
	}
	// One answer for the manager, a see-only agent, a hidden agent and a
	// name that does not exist, so the answer tells none apart.
	if name == g.cfg.ChatAgent || !v.mayMessage(name) || !g.isWorker(r.Context(), name) {
		refuse(http.StatusForbidden, "not-allowed", nil)
		return
	}
	recs, err := g.records(r.Context())
	rec, found := recs[name]
	state, _ := agentState(rec, found, err != nil)
	if v.tier != config.TierOperator && !contactFresh(state, name, g.cfg.ContactSession) {
		state = "not-fresh"
	}
	// A contact wakes only a suspended worker: stopped is the operator's
	// own decision. The operator may wake either.
	asleep := state == "suspended" || state == "stopped" && v.tier == config.TierOperator
	if !asleep {
		refuse(http.StatusConflict, "not-asleep", map[string]string{"state": state})
		return
	}
	if g.cfg.Wake == nil {
		refuse(http.StatusServiceUnavailable, "unavailable", nil)
		return
	}
	if ok, wait := g.wakes.take(name); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		refuse(http.StatusTooManyRequests, "rate-limited", nil)
		return
	}
	// The resume outlives this request: a phone that drops the connection
	// must not cancel a resume half way.
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), wakeBudget)
		defer cancel()
		done <- g.cfg.Wake(ctx, v.login, name)
	}()
	timer := time.NewTimer(g.wakeWait())
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			status, word := wakeFailure(err)
			// A broker 4xx refused before any resume started (not a worker,
			// revoked, role mismatch, not asleep, the worker cap): it gives
			// the slot back, like a refusal here. A runtime refusing a resume
			// the broker did start keeps it spent: that refusal came after
			// a ticket was staged and the runtime ran, and can persist, so it must
			// not be retried faster than once a minute. So do busy (another
			// resume under way), a runtime error or an unreachable broker.
			if status == http.StatusConflict && wakeReason(err) != ReasonHubRefused {
				g.wakes.give(name)
			}
			refuse(status, word, nil)
			return
		}
	case <-timer.C:
		go g.auditLateWake(*line, done)
	}
	g.answerWakeJSON(w, r, line, DecisionWake, http.StatusAccepted, map[string]string{"state": "starting"})
}

// ReasonHubRefused mirrors broker.ReasonHubRefused (the proxy must not
// import the broker). Keep the two in step.
const ReasonHubRefused = "hub-refused"

func wakeReason(err error) string {
	var we *WakeError
	if errors.As(err, &we) {
		return we.Reason
	}
	return ""
}

// wakeFailure: a broker 4xx is "refused", anything else "failed".
func wakeFailure(err error) (int, string) {
	var we *WakeError
	if errors.As(err, &we) && we.Status >= 400 && we.Status < 500 {
		return http.StatusConflict, "refused"
	}
	return http.StatusBadGateway, "failed"
}

// auditLateWake records the broker's answer to a wake the page was already
// told is starting. Never the error text: the broker's audit has it.
func (g *gate) auditLateWake(line AuditLine, done <-chan error) {
	err := <-done
	line.Time = time.Now().UTC()
	line.Decision, line.Status, line.Reason = DecisionWakeResult, http.StatusOK, ""
	if err != nil {
		line.Status, line.Reason = wakeFailure(err)
		var we *WakeError
		if errors.As(err, &we) && we.Status != 0 {
			line.Status = we.Status
		}
	}
	g.audit(line)
}

// answerWakeJSON writes a wake answer: JSON, inert as a document, not stored.
func (g *gate) answerWakeJSON(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, body map[string]string) {
	b, _ := json.Marshal(body)
	g.answerChat(w, line, decision, status, func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, append(b, '\n'), r)
}
