package broker

import (
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/usageledger"
)

// AgentInfo answers GET PathOperatorAgentsInfo?login=&agent=: what the
// page's info modal shows of one agent (plan 4.7). Operators only. Every
// string is a known label, a config value, or agent-written text that was
// cleaned and capped (Doing). A value the broker does not have is left out,
// and the page shows a dash; nothing is guessed.
type AgentInfo struct {
	Name string `json:"name"`
	Role string `json:"role"` // manager | worker | spawned
	// Template and StartedBy (the spawner's name) are a spawned agent's.
	Template  string    `json:"template,omitempty"`
	StartedBy string    `json:"started_by,omitempty"`
	Created   time.Time `json:"created,omitzero"`
	// State is the record's phase label ("none": no record) and Activity
	// its activity label; ActivitySince is when the activity last changed.
	State         string    `json:"state"`
	Activity      string    `json:"activity,omitempty"`
	ActivitySince time.Time `json:"activity_since,omitzero"`
	// Doing is the agent's last report_status text: the agent wrote it.
	Doing string `json:"doing,omitempty"`
	// Model is the model the agent runs on: the manager's from the config,
	// a worker's or spawned agent's from its runtime record ("" when the
	// record names none: Claude Code's own default, whose window lever does
	// not know).
	Model string `json:"model,omitempty"`
	// ContextTokens is the input of the agent's last complete request today
	// (input, cache reads and cache writes), from the usage ledger.
	ContextTokens *int64 `json:"context_tokens,omitempty"`
	// ContextWindow is the model's context window in tokens, from a small
	// table of the model ids lever knows (contextWindows); left out for any
	// other model, so the page shows the context used as a share only when
	// it has both.
	ContextWindow *int64 `json:"context_window,omitempty"`
	// TodayTokens is the spend: every token the agent's requests used
	// since local midnight ("tokens today"), from the usage ledger. Lever
	// counts tokens, not money, and makes no estimate of a price.
	TodayTokens *int64 `json:"today_tokens,omitempty"`
	// UpSince is when the runtime last started the agent's container, while
	// it runs.
	UpSince time.Time `json:"up_since,omitzero"`
	// Restarts counts the crashes lever logged for the agent's record (the
	// event log's ERROR events from lever: a container that stopped while it
	// should run). Left out when the broker keeps no event log.
	Restarts *int `json:"restarts,omitempty"`
	// Rooms are the names of the rooms the agent is a member of.
	Rooms []string `json:"rooms"`
	// Folder is the workspace, relative to the tree ("." for the manager,
	// which mounts the whole tree), and FolderWritable whether the agent may
	// write it. podmanrt mounts every agent's workspace read-write
	// (argv.go: the /workspace bind); the manager's read_only directories
	// are read-only mounts inside it.
	Folder         string `json:"folder,omitempty"`
	FolderWritable bool   `json:"folder_writable,omitempty"`
	// Queued counts the messages waiting in the agent's disk queue: a new
	// conversation delivers them (plan 4.5). Left out when the broker keeps
	// no queue.
	Queued *int `json:"queued,omitempty"`
}

// doingMax caps Doing, in characters.
const doingMax = 200

// handleOperatorAgentsInfo answers one agent's info for an operator login.
// A login that is no operator, an unknown name and a hidden one get the
// same 403.
func (b *Broker) handleOperatorAgentsInfo(w http.ResponseWriter, r *http.Request) {
	login, name := r.URL.Query().Get("login"), r.URL.Query().Get("agent")
	actor := "remote:" + boundedLogin(login)
	if login == "" || b.roomq().Tier(login) != rooms.TierOperator {
		b.audit("agents", actor, "deny", "info: the login is not an operator in lever.yaml")
		refuse(w, ReasonNotAWorker, "not an agent", http.StatusForbidden)
		return
	}
	info := AgentInfo{Name: name, State: PhaseNone, Rooms: []string{}}
	isManager := name != "" && name == b.managerSlug
	spec, isWorker := b.workerSpec(name)
	usageAgent := name
	switch {
	case isManager:
		info.Role = "manager"
		usageAgent = b.manager
		info.Model = b.managerModel
		info.Folder, info.FolderWritable = ".", true
	case isWorker:
		info.Role = "worker"
		// The model is the record's, below: the spec's is only what a
		// fresh create would use.
		info.Folder, info.FolderWritable = spec.WorkspaceSubdir, true
		if rec, ok := b.workers.record(name); ok {
			info.Role = "spawned"
			info.Template, info.StartedBy, info.Created = rec.Template, rec.CreatedBy, rec.CreatedAt.UTC()
		}
	default:
		b.audit("agents", actor, "deny", "info: not an agent")
		refuse(w, ReasonNotAWorker, "not an agent", http.StatusForbidden)
		return
	}
	if b.runtime != nil {
		agents, err := b.runtime.List(r.Context(), b.instanceProject)
		if err != nil {
			b.audit("agents", actor, "error", "info "+name+": list: "+err.Error())
		} else if a := agentrt.FindAgent(agents, name); a != nil {
			st := agentStateOf(*a)
			info.State, info.Activity = st.Phase, st.Activity
			if st.Phase == agentrt.PhaseRunning && b.questions.state(name) == questionOpen {
				info.Activity = "a question waits in its terminal"
			}
			if st.Phase == agentrt.PhaseRunning && b.showsRefusal(name) {
				info.Activity = "the model API refuses the Claude login"
			}
			if st.ContainerDown {
				info.State = PhaseRunningContainerDownToken
			}
			if !a.LastActivityEvent.IsZero() {
				info.ActivitySince = a.LastActivityEvent.UTC()
			}
			if st.Phase == agentrt.PhaseRunning && !st.ContainerDown && !a.StartedAt.IsZero() {
				info.UpSince = a.StartedAt.UTC()
			}
		}
	}
	if !isManager {
		info.Model = b.recordModel(actor, name)
	}
	info.Doing = b.lastDoing(name)
	info.Restarts = b.crashCount(name)
	info.ContextTokens, info.TodayTokens = b.usageToday(usageAgent)
	info.ContextWindow = contextWindow(info.Model)
	if b.queue != nil {
		n := b.queue.count(name)
		info.Queued = &n
	}
	for _, room := range b.roomq().Rooms(rooms.Agent(name)) {
		info.Rooms = append(info.Rooms, b.roomName(room))
	}
	writeJSON(w, info)
}

// ModelRuntime reads the model an agent's runtime record names.
type ModelRuntime interface {
	// RecordModel is the model agent's record was created with: "" when it
	// names none (a record from before the host named a default, or a
	// command run) or there is no record.
	RecordModel(agent string) (string, error)
}

// recordModel is name's record's model for the info modal, "" when the
// runtime cannot read it.
func (b *Broker) recordModel(actor, name string) string {
	mr, ok := b.runtime.(ModelRuntime)
	if !ok {
		return ""
	}
	m, err := mr.RecordModel(name)
	if err != nil {
		b.audit("agents", actor, "error", "info "+name+": record model: "+err.Error())
		return ""
	}
	return m
}

// lastDoing is the message of name's newest logged status event, cleaned:
// the agent wrote it.
func (b *Broker) lastDoing(name string) string {
	if !b.eventLogWired() {
		return ""
	}
	id, _, ok := b.activity.Record(name)
	if !ok || id == "" {
		return ""
	}
	events, err := b.events.ForLimit(id, "", false, 1)
	if err != nil || len(events) == 0 {
		return ""
	}
	msg, _ := events[len(events)-1]["message"].(string)
	return cleanDoing(msg)
}

// crashCount counts the ERROR events lever logged for name's record, or nil
// with no event log or no record.
func (b *Broker) crashCount(name string) *int {
	if !b.eventLogWired() {
		return nil
	}
	id, _, ok := b.activity.Record(name)
	if !ok || id == "" {
		return nil
	}
	events, err := b.events.ForLimit(id, "", false, 0)
	if err != nil {
		return nil
	}
	n := 0
	for _, e := range events {
		if e["status"] == EventError && e["source"] == EventSourceLever {
			n++
		}
	}
	return &n
}

// contextWindows is the context window of each model family lever knows,
// in tokens. A model is named by its family alias ("opus") or by an id that
// starts claude-<family>; the "[1m]" suffix asks for the long window.
var contextWindows = map[string]int64{
	"opus":   200_000,
	"sonnet": 200_000,
	"haiku":  200_000,
}

// longContextWindow is the window of a model id that ends "[1m]".
const longContextWindow = 1_000_000

// contextWindow is model's window from contextWindows, or nil for a model
// lever does not know (or none configured): the page shows no share then.
//
// claude-opus-5-5 and claude-opus-5-6 get the family's 200k, not 1M. A 1M
// window for them with no "[1m]" suffix rests only on Claude Code's
// changelog and is unverified against the API, and the build lever bakes
// (2.1.354) cannot settle it: its string table spells a "[1m]" form for
// claude-opus-4-6, claude-opus-4-8, claude-sonnet-4-6 and claude-sonnet-5
// but none for either, and its code is bytecode. If Claude Code compacts
// them at 200k, a 1M window would understate the share; 200k can only
// overstate it.
func contextWindow(model string) *int64 {
	m := strings.ToLower(strings.TrimSpace(model))
	m, long := strings.CutSuffix(m, "[1m]")
	m = strings.TrimPrefix(m, "claude-")
	family, _, _ := strings.Cut(m, "-")
	w, ok := contextWindows[family]
	if !ok {
		return nil
	}
	if long {
		w = longContextWindow
	}
	return &w
}

// cleanDoing keeps an agent's status text to one line of printable
// characters, at most doingMax of them.
func cleanDoing(s string) string {
	var out strings.Builder
	n := 0
	space := false
	for _, r := range strings.ToValidUTF8(s, "") {
		switch {
		case unicode.IsSpace(r):
			space = out.Len() > 0
			continue
		case unicode.IsControl(r), ids.Hidden(r), r == unicode.ReplacementChar:
			continue
		}
		if n >= doingMax {
			break
		}
		if space {
			out.WriteByte(' ')
			n++
			space = false
			if n >= doingMax {
				break
			}
		}
		out.WriteRune(r)
		n++
	}
	return out.String()
}

// usageToday reads agent's usage since local midnight from the usage
// ledger: the context its last complete request carried, and every token
// of the day. Both are nil with no ledger
// or no request today.
func (b *Broker) usageToday(agent string) (context, today *int64) {
	if b.usage == nil || b.usage.ledger == nil || agent == "" {
		return nil, nil
	}
	now := b.now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var t usageledger.Totals
	var last usageledger.Record
	seen := false
	err := usageledger.Read(b.usage.ledger.Dir(), midnight, now.Add(time.Minute), func(r usageledger.Record) {
		if r.Agent != agent {
			return
		}
		seen = true
		t.Add(r)
		if r.Complete && r.Status >= 200 && r.Status <= 299 && !r.At.Before(last.At) {
			last = r
		}
	})
	if err != nil || !seen {
		return nil, nil
	}
	total := t.Tokens()
	today = &total
	if !last.At.IsZero() {
		c := last.Input + last.CacheRead + last.CacheWrite
		context = &c
	}
	return context, today
}
