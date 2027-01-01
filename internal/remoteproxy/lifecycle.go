package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// The lifecycle buttons (plan 4.5): POST /lever/api/agents/{agent}/{start,
// suspend,restart,stop,new-conversation}, and POST
// /lever/api/agents/{agent}/status with a run's id. Operators only, here
// and again where each verb runs: the broker for a worker or a spawned
// agent (Config.AgentVerb, which names the login; the broker decides its
// tier itself), and lever's detached host run for the manager
// (Config.ManagerVerb and Config.NewConversation, which decide it again from
// lever.yaml). The manager has no Stop: Suspend halts it and New
// conversation ends its conversation with a backup.
//
// A verb runs on past the request (a phone that drops the connection must
// not stop it half way): the route answers with the outcome when it comes
// within a few seconds, else 202 with the run's id, which the status route
// follows. One run at a time for each agent. Limits: one call for each agent
// every 5 seconds, 30 an hour for each login, 6 new conversations an hour
// for each agent; a refusal that changed nothing gives its slots back.
// Every refusal is a fixed word (and the broker's reason, one token); the
// broker's and lever's text never reach the page or the audit line.

// Lifecycle audit decisions. A new conversation keeps its own
// (DecisionNewConversation and the rest).
const (
	DecisionLifecycle       Decision = "remote-lifecycle"
	DecisionDenyLifecycle   Decision = "deny-lifecycle"
	DecisionLifecycleResult Decision = "remote-lifecycle-result"
	DecisionLifecycleStatus Decision = "remote-lifecycle-status"
)

// The page's verbs.
const (
	VerbStart           = "start"
	VerbSuspend         = "suspend"
	VerbRestart         = "restart"
	VerbStop            = "stop"
	VerbNewConversation = "new-conversation"
)

// Config.ManagerVerb's refusals that changed nothing, beside
// ErrConversationBusy, ErrConversationLocked and ErrConversationNotAllowed.
var (
	// ErrConfigChanged: lever.yaml on disk is not the config the instance
	// was last brought up on; a button must not apply half of an edit.
	ErrConfigChanged = errors.New("lever.yaml changed since the last apply")
	// ErrManagerNoRecord: the manager has no record; `lever start` makes one.
	ErrManagerNoRecord = errors.New("the manager has no record")
	// ErrManagerNotRunning: the run found the manager not running.
	ErrManagerNotRunning = errors.New("the manager is not running")
	// ErrManagerSuspendedStartFailed: a restart suspended the manager and
	// its start failed. Not a refusal: the suspend changed it.
	ErrManagerSuspendedStartFailed = errors.New("the manager was suspended; its start failed")
)

// beforeChange are the broker's refusal reasons given before it changed
// anything; a refusal with another reason may come after a suspend (a
// session that cannot be saved), so it keeps its slots. A refusal the broker
// marks changed (WakeError.Changed: a revoke or a lost record after the
// suspend) keeps them whatever its reason.
var beforeChange = map[string]bool{
	"bad-request": true, "not-a-worker": true, "revoked": true, "not-running": true, "not-asleep": true,
	"no-record": true, "sessions-off": true, "session-limit": true, "session-total": true, "bad-session": true,
	"phase-changed": true, "already-running": true, "already-halted": true,
}

const (
	// lifeEvery: one lifecycle call for each agent in this window.
	lifeEvery = 5 * time.Second
	// lifeLoginHour: lifecycle calls an hour for each login.
	lifeLoginHour = 30
	// newConvHour: new conversations an hour for each agent.
	newConvHour = 6
)

// LifeBudget bounds a verb's run, which outlives the request: a worker's
// session switch has 15 minutes of its own in the broker, and a manager
// run waits up to 3 minutes for the lifecycle lock and then has 20 of its
// own (cli/host tests it against both).
const LifeBudget = 25 * time.Minute

// AgentInfo is the info modal's answer (plan 4.7): the broker's view of
// one agent, and the instance's network posture. The fields are the
// broker's (broker.AgentInfo), copied field by field by the host backend;
// the page's names are camelCase (plan 4.6), the broker's snake_case.
type AgentInfo struct {
	Name          string    `json:"name"`
	Role          string    `json:"role"`
	Template      string    `json:"template,omitempty"`
	StartedBy     string    `json:"startedBy,omitempty"`
	Created       time.Time `json:"created,omitzero"`
	State         string    `json:"state"`
	Activity      string    `json:"activity,omitempty"`
	ActivitySince time.Time `json:"activitySince,omitzero"`
	Doing         string    `json:"doing,omitempty"`
	Model         string    `json:"model,omitempty"`
	ContextTokens *int64    `json:"contextTokens,omitempty"`
	ContextWindow *int64    `json:"contextWindow,omitempty"`
	// TodayTokens is tokens today: lever counts tokens, never money.
	TodayTokens    *int64    `json:"todayTokens,omitempty"`
	UpSince        time.Time `json:"upSince,omitzero"`
	Restarts       *int      `json:"restarts,omitempty"`
	Rooms          []string  `json:"rooms"`
	Folder         string    `json:"folder,omitempty"`
	FolderWritable bool      `json:"folderWritable,omitempty"`
	// Queued counts the messages waiting for the agent in the broker's
	// disk queue; the New conversation confirm names it.
	Queued *int `json:"queued,omitempty"`
	// Network is the instance's egress posture (open or closed).
	Network string `json:"network,omitempty"`
}

// slidingLimiter allows n calls for each key in any window of per.
type slidingLimiter struct {
	mu   sync.Mutex
	n    int
	per  time.Duration
	hits map[string][]time.Time
	now  func() time.Time
}

func (l *slidingLimiter) clock() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}

// take spends one of key's calls, or says how long until one is free.
func (l *slidingLimiter) take(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if l.hits == nil {
		l.hits = map[string][]time.Time{}
	}
	// The map holds only keys with a call in the window.
	for k, hs := range l.hits {
		i := 0
		for i < len(hs) && now.Sub(hs[i]) >= l.per {
			i++
		}
		if i == len(hs) {
			delete(l.hits, k)
		} else {
			l.hits[k] = hs[i:]
		}
	}
	hs := l.hits[key]
	if len(hs) >= l.n {
		return false, l.per - now.Sub(hs[0])
	}
	l.hits[key] = append(hs, now)
	return true, 0
}

// give returns key's last call: the call it was taken for changed nothing.
func (l *slidingLimiter) give(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if hs := l.hits[key]; len(hs) > 0 {
		if len(hs) == 1 {
			delete(l.hits, key)
		} else {
			l.hits[key] = hs[:len(hs)-1]
		}
	}
}

// opTable holds each agent's latest run.
type opTable struct {
	mu  sync.Mutex
	ops map[string]*newConvOp
}

func (t *opTable) of(agent string) *newConvOp {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ops == nil {
		t.ops = map[string]*newConvOp{}
	}
	o, ok := t.ops[agent]
	if !ok {
		o = &newConvOp{}
		t.ops[agent] = o
	}
	return o
}

// lifeBody is a verb's body: force interrupts the manager's turn.
type lifeBody struct {
	Force bool `json:"force"`
}

// reasonRE is the shape of a broker reason the page may read.
var reasonRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// serveLifecycle answers a verb on agent for the login v.
func (g *gate) serveLifecycle(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent, verb string) {
	ok, deny := DecisionLifecycle, DecisionDenyLifecycle
	if verb == VerbNewConversation {
		ok, deny = DecisionNewConversation, DecisionDenyNewConversation
	}
	refuse := func(status int, word string, extra map[string]string) {
		line.Reason = word
		body := map[string]string{"error": word}
		maps.Copy(body, extra)
		g.answerWakeJSON(w, r, line, deny, status, body)
	}
	manager := agent == g.cfg.ChatAgent
	// One answer for a contact, an unknown or hidden agent, and the
	// manager's Stop.
	if v.tier != config.TierOperator || !manager && (!v.mayMessage(agent) || !g.isWorker(r.Context(), agent)) || manager && verb == VerbStop {
		refuse(http.StatusForbidden, "not-allowed", nil)
		return
	}
	var req lifeBody
	body, err := io.ReadAll(io.LimitReader(r.Body, newConvBodyMax+1))
	if err != nil || len(body) > newConvBodyMax || len(body) > 0 && json.Unmarshal(body, &req) != nil {
		refuse(http.StatusBadRequest, "bad-request", nil)
		return
	}
	recs, err := g.records(r.Context())
	rec, found := recs[agent]
	rec.Refused = false // a turn it has begun still asks before it is cut off
	state, activity := agentState(rec, found, err != nil)
	var run func(ctx context.Context) (string, error)
	if manager {
		run = g.managerRun(v.login, verb, req.Force)
		if word := managerRefusal(verb, state, activity, req.Force); word == "busy" {
			refuse(http.StatusConflict, word, nil)
			return
		} else if word != "" {
			refuse(http.StatusConflict, word, map[string]string{"state": state})
			return
		}
	} else {
		// Start on a stopped worker is a new conversation in the broker:
		// the broker is told this choice and refuses phase-changed when its
		// own read disagrees.
		run = g.agentRun(v.login, agent, verb, verb == VerbStart && state == "stopped")
		if word := agentRefusal(verb, state); word != "" {
			refuse(http.StatusConflict, word, map[string]string{"state": state})
			return
		}
	}
	if run == nil {
		refuse(http.StatusServiceUnavailable, "unavailable", nil)
		return
	}
	op := g.ops.of(agent)
	if op.busy() {
		refuse(http.StatusConflict, "in-progress", nil)
		return
	}
	// Start on a stopped worker is a new conversation in the broker, and
	// counts as one.
	charge := verb
	if !manager && verb == VerbStart && state == "stopped" {
		charge = VerbNewConversation
	}
	giveBack, wait, limited := g.takeLifeSlots(v.login, agent, charge)
	if limited {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		refuse(http.StatusTooManyRequests, "rate-limited", nil)
		return
	}
	id, began := op.begin()
	if !began {
		giveBack()
		refuse(http.StatusConflict, "in-progress", nil)
		return
	}
	if req.Force && manager {
		line.Reason = "force"
	}
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), LifeBudget)
		defer cancel()
		backup, err := run(ctx)
		word, reason := "", ""
		if err != nil {
			_, word, reason = lifeFailure(err)
			backup = ""
		}
		op.endWith(id, backup, word, reason)
		done <- err
		if err == nil && manager && g.cfg.ManagerLine != nil {
			g.managerLine(v.login, verb)
		}
	}()
	timer := time.NewTimer(g.newConvWait())
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			if changedNothing(err) {
				giveBack()
			}
			status, word, reason := lifeFailure(err)
			var extra map[string]string
			if reason != "" {
				extra = map[string]string{"reason": reason}
			}
			refuse(status, word, extra)
			return
		}
		// Done within the wait: the outcome itself, as the status route
		// would answer it.
		ans, _ := op.status(id)
		g.answerWakeJSON(w, r, line, ok, http.StatusOK, ans)
		return
	case <-timer.C:
		go g.auditLateLifecycle(*line, verb, done)
	}
	g.answerWakeJSON(w, r, line, ok, http.StatusAccepted, map[string]string{"state": "starting", "id": id})
}

// managerRun is the run of a manager verb, or nil when it is not wired.
func (g *gate) managerRun(login, verb string, force bool) func(context.Context) (string, error) {
	if verb == VerbNewConversation {
		if g.cfg.NewConversation == nil {
			return nil
		}
		return func(ctx context.Context) (string, error) { return g.cfg.NewConversation(ctx, login, force) }
	}
	if g.cfg.ManagerVerb == nil {
		return nil
	}
	return func(ctx context.Context) (string, error) { return "", g.cfg.ManagerVerb(ctx, login, verb, force) }
}

// managerLineWait bounds the call that writes a manager button's system
// line; the broker posts the line itself in the background.
const managerLineWait = 10 * time.Second

// managerLine asks the broker to write the system line of a manager verb
// that ran. Best effort: the verb is done whether or not the line is.
func (g *gate) managerLine(login, verb string) {
	ctx, cancel := context.WithTimeout(context.Background(), managerLineWait)
	defer cancel()
	_ = g.cfg.ManagerLine(ctx, login, verb)
}

// agentRun is the run of a worker's verb, or nil when it is not wired.
// newConv is Start's path, as the proxy read the state.
func (g *gate) agentRun(login, agent, verb string, newConv bool) func(context.Context) (string, error) {
	if g.cfg.AgentVerb == nil {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		return "", g.cfg.AgentVerb(ctx, login, agent, verb, newConv)
	}
}

// managerRefusal is why the manager's state refuses verb ("" when it does
// not). The run decides again under the lifecycle lock.
func managerRefusal(verb, state, activity string, force bool) string {
	switch verb {
	case VerbStart:
		switch state {
		case "suspended", "stopped", "error":
			return ""
		case "no-record":
			return "no-record"
		case "running", "starting":
			return "running"
		}
		return "unknown"
	case VerbSuspend, VerbRestart, VerbNewConversation:
		if state != "running" && !(verb == VerbNewConversation && state == "suspended") {
			return "not-running"
		}
		if activity == "working" && !force {
			return "busy"
		}
		return ""
	}
	return "bad-request"
}

// agentRefusal is why a worker's state refuses verb ("" when it does not).
// The broker decides again under the worker's lock.
func agentRefusal(verb, state string) string {
	switch verb {
	case VerbStart:
		if state == "running" || state == "starting" {
			return "running"
		}
	case VerbRestart:
		if state != "running" {
			return "not-running"
		}
	case VerbSuspend, VerbStop, VerbNewConversation:
	default:
		return "bad-request"
	}
	return ""
}

// takeLifeSlots spends the agent's, the login's and (for a new
// conversation) the agent's new-conversation slot, all or none.
func (g *gate) takeLifeSlots(login, agent, verb string) (giveBack func(), wait time.Duration, limited bool) {
	type slot struct {
		l   *slidingLimiter
		key string
	}
	slots := []slot{{&g.lifeAgent, agent}, {&g.lifeLogin, login}}
	if verb == VerbNewConversation {
		slots = append(slots, slot{&g.newConvs, agent})
	}
	var taken []slot
	giveBack = func() {
		for _, s := range taken {
			s.l.give(s.key)
		}
	}
	for _, s := range slots {
		ok, wait := s.l.take(s.key)
		if !ok {
			giveBack()
			return nil, wait, true
		}
		taken = append(taken, s)
	}
	return giveBack, 0, false
}

// changedNothing: a refusal before anything changed, which gives its slots
// back: lever's own, and the broker's 4xx with a reason of beforeChange
// that the broker did not mark changed.
func changedNothing(err error) bool {
	if errors.Is(err, ErrConversationBusy) || errors.Is(err, ErrConversationLocked) || errors.Is(err, ErrConversationNotAllowed) ||
		errors.Is(err, ErrConfigChanged) || errors.Is(err, ErrManagerNoRecord) || errors.Is(err, ErrManagerNotRunning) {
		return true
	}
	var we *WakeError
	return errors.As(err, &we) && we.Status >= 400 && we.Status < 500 && beforeChange[we.Reason] && !we.Changed
}

// lifeFailure maps a run's error to the page's status, word, and the
// broker's reason when it is one safe token.
func lifeFailure(err error) (int, string, string) {
	switch {
	case errors.Is(err, ErrConfigChanged):
		return http.StatusConflict, "config-changed", ""
	case errors.Is(err, ErrManagerNoRecord):
		return http.StatusConflict, "no-record", ""
	case errors.Is(err, ErrManagerNotRunning):
		return http.StatusConflict, "not-running", ""
	case errors.Is(err, ErrManagerSuspendedStartFailed):
		return http.StatusBadGateway, "suspended-start-failed", ""
	}
	var we *WakeError
	if errors.As(err, &we) && we.Status != 0 {
		if we.Status == http.StatusForbidden {
			return http.StatusForbidden, "not-allowed", ""
		}
		reason := ""
		if reasonRE.MatchString(we.Reason) {
			reason = we.Reason
		}
		if we.Status >= 400 && we.Status < 500 {
			return http.StatusConflict, "refused", reason
		}
		return http.StatusBadGateway, "failed", reason
	}
	status, word := newConvFailure(err)
	return status, word, ""
}

// auditLateLifecycle records the outcome of a run the page was already told
// is starting. Never the error text.
func (g *gate) auditLateLifecycle(line AuditLine, verb string, done <-chan error) {
	err := <-done
	line.Time = time.Now().UTC()
	line.Decision, line.Status, line.Reason = DecisionLifecycleResult, http.StatusOK, ""
	if verb == VerbNewConversation {
		line.Decision = DecisionNewConversationResult
	}
	if err != nil {
		line.Status, line.Reason, _ = lifeFailure(err)
	}
	g.audit(line)
}

// serveLifecycleStatus answers {"id"} with the state of agent's run. The
// tier is checked here; the method and origin by the route.
func (g *gate) serveLifecycleStatus(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent string, decision Decision) {
	refuse := func(status int, word string) {
		line.Reason = word
		g.answerWakeJSON(w, r, line, DecisionDenyLifecycle, status, map[string]string{"error": word})
	}
	if v.tier != config.TierOperator || agent != g.cfg.ChatAgent && (!v.mayMessage(agent) || !g.isWorker(r.Context(), agent)) {
		refuse(http.StatusForbidden, "not-allowed")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, newConvBodyMax+1))
	if err != nil || len(body) > newConvBodyMax || json.Unmarshal(body, &req) != nil {
		refuse(http.StatusBadRequest, "bad-request")
		return
	}
	ans, found := g.ops.of(agent).status(req.ID)
	if !found {
		line.Reason = "unknown"
		g.answerWakeJSON(w, r, line, decision, http.StatusNotFound, map[string]string{"error": "unknown"})
		return
	}
	line.Reason = ans["state"]
	g.answerWakeJSON(w, r, line, decision, http.StatusOK, ans)
}

// infoFor is how long an agent's info answer is served from the cache: a
// page that opens the modal again, or many pages, ask the broker (which
// reads the runtime, the event log and the usage ledger) once in that time.
// The answer is the same for every operator; the tier is checked before
// the cache is read.
const infoFor = 5 * time.Second

// infoCache holds the latest info answer of each agent.
type infoCache struct {
	mu  sync.Mutex
	m   map[string]infoEntry
	now func() time.Time // nil: time.Now (tests set it)
}

type infoEntry struct {
	at   time.Time
	info AgentInfo
}

func (c *infoCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *infoCache) get(agent string) (AgentInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[agent]
	if !ok || c.clock().Sub(e.at) >= infoFor {
		return AgentInfo{}, false
	}
	info := e.info
	info.Rooms = slices.Clone(e.info.Rooms)
	return info, true
}

func (c *infoCache) put(agent string, info AgentInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.clock()
	if c.m == nil {
		c.m = map[string]infoEntry{}
	}
	// Only fresh entries are kept: the map stays as small as the agents
	// asked about in the last few seconds.
	for k, e := range c.m {
		if now.Sub(e.at) >= infoFor {
			delete(c.m, k)
		}
	}
	info.Rooms = slices.Clone(info.Rooms)
	c.m[agent] = infoEntry{at: now, info: info}
}

// serveInfo answers the info modal for an operator.
func (g *gate) serveInfo(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, agent string) {
	refuse := func(status int, word string) {
		line.Reason = word
		g.answerWakeJSON(w, r, line, DecisionDenyLifecycle, status, map[string]string{"error": word})
	}
	if v.tier != config.TierOperator || agent != g.cfg.ChatAgent && (!v.mayMessage(agent) || !g.isWorker(r.Context(), agent)) {
		refuse(http.StatusForbidden, "not-allowed")
		return
	}
	if g.cfg.AgentInfo == nil {
		refuse(http.StatusServiceUnavailable, "unavailable")
		return
	}
	info, cached := g.infos.get(agent)
	var err error
	if !cached {
		info, err = g.cfg.AgentInfo(r.Context(), v.login, agent)
		if err == nil {
			g.infos.put(agent, info)
		}
	}
	if err != nil {
		var we *WakeError
		if errors.As(err, &we) && we.Status == http.StatusForbidden {
			refuse(http.StatusForbidden, "not-allowed")
			return
		}
		refuse(http.StatusBadGateway, "failed")
		return
	}
	if info.Rooms == nil {
		info.Rooms = []string{}
	}
	b, _ := json.Marshal(info)
	g.answerChat(w, line, DecisionAllow, http.StatusOK, func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, append(b, '\n'), r)
}
