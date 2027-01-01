package broker

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// ActivitySink is where agents' reported activity is stored: the podman
// runtime's records (package podmanrt). The broker only reads the current
// activity and the record id, and writes a value from the fixed list.
type ActivitySink interface {
	// ReportActivity stores agent's activity; it counts as hearing from the
	// agent.
	ReportActivity(agent, activity string, at time.Time) error
	// Touch records that agent was heard from at at, in memory only.
	Touch(agent string, at time.Time)
	// Record is agent's record id and stored activity; ok false when agent
	// has no record.
	Record(agent string) (id string, activity string, ok bool)
}

// Rate limits of PathAgentStatus, per CN.
const (
	// statusRateLimit is the reports a minute other than tool heartbeats.
	statusRateLimit = 60
	// statusToolEvery is how often a tool heartbeat does any work; the
	// others in between are answered 204 and dropped.
	statusToolEvery = 5 * time.Second
	// statusDenyAuditEvery spaces the audit lines of one CN over the limit.
	statusDenyAuditEvery = time.Minute
	// statusLogRate is the changes a minute an agent may add to the event
	// log, and statusLogBytesPerHour the message bytes an hour: the log is
	// shared and rotates by size, so with no cap one agent could flush every
	// other agent's COMPLETED and ERROR events out of it. A change over
	// either cap is still stored as the agent's activity; only its event is
	// not logged.
	statusLogRate         = 4
	statusLogBytesPerHour = 16 << 10
)

// statusState is the route's own state.
type statusState struct {
	// mu holds one transition at a time: read, decide, store, log.
	mu sync.Mutex

	rateMu   sync.Mutex
	rate     *rateWindow
	toolAt   map[string]time.Time
	deniedAt map[string]time.Time

	logRate   *rateWindow
	logBytes  map[string]*byteWindow
	logDenied map[string]time.Time
}

// byteWindow counts bytes in an hour from start.
type byteWindow struct {
	start time.Time
	n     int
}

// allowLog counts one logged event of n message bytes by cn. Over a cap,
// audit says whether this refusal gets an audit line.
func (s *statusState) allowLog(cn string, n int, now time.Time) (ok, audit bool) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.logRate == nil {
		s.logRate = newRateWindow(statusLogRate)
		s.logBytes = map[string]*byteWindow{}
		s.logDenied = map[string]time.Time{}
	}
	for k, w := range s.logBytes {
		if now.Sub(w.start) >= time.Hour || now.Before(w.start) {
			delete(s.logBytes, k)
		}
	}
	w := s.logBytes[cn]
	if w == nil {
		w = &byteWindow{start: now}
		s.logBytes[cn] = w
	}
	if w.n+n <= statusLogBytesPerHour && s.logRate.allow(cn, now) {
		w.n += n
		return true, false
	}
	if last, ok := s.logDenied[cn]; ok && now.Sub(last) < statusDenyAuditEvery && !now.Before(last) {
		return false, false
	}
	s.logDenied[cn] = now
	return false, true
}

// allowTool reports whether cn's tool heartbeat at now does any work.
func (s *statusState) allowTool(cn string, now time.Time) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.toolAt == nil {
		s.toolAt = map[string]time.Time{}
	}
	if last, ok := s.toolAt[cn]; ok && now.Sub(last) < statusToolEvery && !now.Before(last) {
		return false
	}
	s.toolAt[cn] = now
	return true
}

// allow counts one report by cn. Over the limit, audit says whether this
// refusal gets an audit line.
func (s *statusState) allow(cn string, now time.Time) (ok, audit bool) {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rate == nil {
		s.rate = newRateWindow(statusRateLimit)
	}
	if s.rate.allow(cn, now) {
		return true, false
	}
	if s.deniedAt == nil {
		s.deniedAt = map[string]time.Time{}
	}
	if last, ok := s.deniedAt[cn]; ok && now.Sub(last) < statusDenyAuditEvery && !now.Before(last) {
		return false, false
	}
	s.deniedAt[cn] = now
	return false, true
}

// nextActivity is the activity after report in, from the current one cur,
// and whether the change is logged: only a report_status that changes the
// activity is. A hook event's change (idle, working) would fill the
// manager's inbox with one line a turn.
//
// A task_completed survives the Stop that follows it, and the next prompt
// clears it.
func nextActivity(cur string, in wire.StatusReport) (next string, logged bool) {
	switch in.Status {
	case wire.StatusBlocked:
		next = agentrt.ActivityBlocked
	case wire.StatusAskUser:
		next = agentrt.ActivityWaitingForInput
	case wire.StatusTaskCompleted:
		next = agentrt.ActivityCompleted
	case wire.StatusIdle:
		next = agentrt.ActivityIdle
	}
	if in.Status != "" {
		return next, next != cur
	}
	switch in.Event {
	case wire.StatusEventPrompt:
		return agentrt.ActivityWorking, false
	case wire.StatusEventSessionStart:
		return agentrt.ActivityIdle, false
	case wire.StatusEventStop:
		switch cur {
		case agentrt.ActivityCompleted, agentrt.ActivityBlocked, agentrt.ActivityWaitingForInput:
			return cur, false
		}
		return agentrt.ActivityIdle, false
	case wire.StatusEventNotification:
		switch cur {
		case agentrt.ActivityCompleted, agentrt.ActivityBlocked:
			return cur, false
		}
		return agentrt.ActivityWaitingForInput, false
	}
	return cur, false
}

// handleAgentStatus is POST PathAgentStatus. The agent is the certificate's
// CN, never the body. Status is a hint: it drives display and idle_suspend,
// which only suspends the agent that reported, and no authorization reads
// it.
func (b *Broker) handleAgentStatus(w http.ResponseWriter, r *http.Request) {
	// Before the body is read: a revoked or unknown CN gets 403.
	caller, ok := b.requireLiveAgent(w, r, "status", "")
	if !ok {
		return
	}
	if cn, _, _, known := b.identity(caller); !known || cn != caller {
		b.audit("status", caller, "deny", "not the manager or a declared agent")
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	var rep wire.StatusReport
	if err := decodeStrict(w, r, smallBodyLimit, &rep); err != nil {
		if errors.As(err, new(*http.MaxBytesError)) {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := rep.Validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	now := b.now()
	// Claude notifies while it waits, a message in its input box or not, and
	// a session that starts reports so just before the message it was started
	// for is pasted.
	if rep.Event != wire.StatusEventNotification && rep.Event != wire.StatusEventSessionStart {
		b.pastes.answered(b.recordName(caller))
	}
	switch rep.Event {
	case wire.StatusEventTool, wire.StatusEventPrompt, wire.StatusEventStop:
		// It went on, so a question that was open may be answered.
		if name := b.recordName(caller); b.questions.state(name) == questionOpen {
			b.lookForQuestion(name)
		}
	}
	if rep.Event == wire.StatusEventTool {
		if !b.status.allowTool(caller, now) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	} else if ok, audit := b.status.allow(caller, now); !ok {
		if audit {
			b.audit("status", caller, "deny", "over the rate limit (further refusals this minute are not logged)")
		}
		http.Error(w, "too many status reports", http.StatusTooManyRequests)
		return
	}
	if rep.Event == wire.StatusEventNotification || rep.Event == wire.StatusEventQuestion {
		b.lookForQuestion(b.recordName(caller))
	}
	if b.activity == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The record is the agent's name: the manager's is its slug, not its
	// certificate CN.
	name := b.recordName(caller)
	if rep.Event == wire.StatusEventTool {
		b.activity.Touch(name, now)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	b.status.mu.Lock()
	defer b.status.mu.Unlock()
	id, cur, ok := b.activity.Record(name)
	if !ok {
		http.Error(w, "this agent has no record", http.StatusConflict)
		return
	}
	next, logged := nextActivity(cur, rep)
	if next == cur {
		b.activity.Touch(name, now)
	} else if err := b.activity.ReportActivity(name, next, now); err != nil {
		b.audit("status", caller, "error", "storing activity "+next+": "+err.Error())
		http.Error(w, "status not recorded", http.StatusInternalServerError)
		return
	} else {
		b.agentReported(name)
	}
	if logged {
		b.audit("status", caller, "allow", "report "+rep.Status)
		if ok, audit := b.status.allowLog(caller, min(len(rep.Message), maxEventMessage), now); ok {
			b.logAgentEvent(AgentEvent{AgentID: id, Agent: name, CreatedAt: now,
				Status: strings.ToUpper(next), Message: rep.Message, Source: EventSourceTool})
		} else if audit {
			b.audit("status", caller, "deny", "event not logged: over the event log's per-agent cap (further ones this minute are not audited)")
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// logAgentEvent appends e to the event log, if there is one. A failure is
// audited: the event is a notice, and what it reports already happened.
func (b *Broker) logAgentEvent(e AgentEvent) {
	if b.events == nil {
		return
	}
	if err := b.events.Append(e); err != nil {
		b.audit("events", e.Agent, "error", "event log: "+err.Error())
	}
}

// recordName is the runtime record name of the agent with certificate CN
// cn: the manager's slug for the manager, the CN itself for any other agent.
func (b *Broker) recordName(cn string) string {
	if cn == b.manager {
		return b.managerSlug
	}
	return cn
}

// eventLogWired reports whether events can be read: every agent's events,
// the manager's included, are in the broker's event log once the podman
// runtime's activity and the log are wired. Without them no event is
// answered (fail closed).
func (b *Broker) eventLogWired() bool {
	return b.activity != nil && b.events != nil
}

// loggedEvents are the event log's events of name's current record, for
// reader (see eventLog.For). An agent with no record has none.
func (b *Broker) loggedEvents(name, reader string, unread bool) (string, []agentrt.Event, error) {
	id, _, ok := b.activity.Record(name)
	if !ok || id == "" {
		return "", []agentrt.Event{}, nil
	}
	events, err := b.events.For(id, reader, unread)
	return id, events, err
}
