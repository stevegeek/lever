package remoteproxy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/msgstore"
)

// The chat page's agent list (GET /lever/api/agents), built per login from
// lever.yaml, the broker's agent states (its operator socket), the labels
// file and the broker's chat summary. An agent outside the login's lists never
// appears; a see-only agent carries no unread count or activity. Whether
// the login may message an agent (canMessage) and its unread count come
// from the summary alone: the broker's rooms decide, never this list.

// AgentRecord is one agent's state as the chat page may use it. Phase and
// Activity are agent-reported text, already reduced to known words. ID is
// the manager's hub agent id, for its hub terminal link; "" for every
// other agent.
type AgentRecord struct {
	ID, Phase, Activity string
	// ContainerDown: the record says running, the container is not live.
	ContainerDown bool
}

type viewer struct {
	login, tier  string   // tier: config.TierOperator | config.TierContact
	message, see []string // agent names, manager first, then config order
}

type agentEntry struct {
	Name     string `json:"name"`
	Role     string `json:"role"` // "manager" | "worker"
	Label    string `json:"label"`
	Access   string `json:"access"` // "message" | "see"
	State    string `json:"state"`
	Activity string `json:"activity,omitempty"`
	// CanMessage: the broker holds a chat of this login with the agent.
	CanMessage bool   `json:"canMessage,omitempty"`
	Unread     *int   `json:"unread,omitempty"`
	Terminal   string `json:"terminal,omitempty"` // operator only
	// Template: the agent was spawned from it (operator only).
	Template string `json:"template,omitempty"`
	// NoFiles: the file exchange is not offered for this agent (a spawned
	// agent has no configured workspace for it yet).
	NoFiles bool `json:"noFiles,omitempty"`
}

type agentsAnswer struct {
	Login     string       `json:"login"`
	Tier      string       `json:"tier"`
	Console   string       `json:"console,omitempty"` // operator only
	Agents    []agentEntry `json:"agents"`
	Files     *filesInfo   `json:"files,omitempty"` // remote.files on
	Voice     *voiceInfo   `json:"voice,omitempty"` // remote.voice on for this login, transcriber up
	ReadAloud bool         `json:"readAloud,omitempty"`
	// Speech: the page reads with these voices (the device's when a request
	// fails).
	Speech *speechInfo `json:"speech,omitempty"`
	// NewConversation: the page offers the manager's new conversation
	// (operator only).
	NewConversation bool `json:"newConversation,omitempty"`
}

// filesInfo is checked by the page; the proxy checks it again.
type filesInfo struct {
	MaxBytes   int64    `json:"maxBytes"`
	Extensions []string `json:"extensions"`
	Uploads    bool     `json:"uploads"`
	Shares     bool     `json:"shares"`
}

const (
	accessMessage = "message"
	accessSee     = "see"
)

// agentState: anything outside scion's known words is "unknown" (state) or
// left out (activity).
func agentState(rec AgentRecord, found, hubDown bool) (string, string) {
	switch {
	case hubDown:
		return "unknown", ""
	case !found:
		return "no-record", ""
	}
	switch rec.Phase {
	case "running":
		if rec.ContainerDown {
			return "error", ""
		}
		return "running", activityWord(rec.Activity)
	case "resumed", "created", "provisioning", "cloning", "starting":
		// "resumed" is scion's interim phase after a resume: the hub refuses a
		// message until the agent runs.
		return "starting", ""
	case "suspended":
		return "suspended", ""
	case "stopping", "stopped":
		return "stopped", ""
	case "error", "halted":
		// halted: the platform ended a run that should still run (scion
		// e8160a10 on); it read "error" before.
		return "error", ""
	}
	return "unknown", ""
}

func activityWord(a string) string {
	switch a {
	case "working", "thinking", "executing":
		return "working"
	case "waiting_for_input", "blocked", "harness_error", "quota_exhausted", "degenerate_output":
		// The last three: an error ended the turn; the harness waits at its
		// prompt and the next message retries.
		return "waiting"
	case "completed", "stalled", "idle":
		// stalled is what an agent at its prompt looks like.
		return "idle"
	}
	return ""
}

// viewerFor: an operator messages the manager, every worker and every live
// spawned agent; a contact messages its agents: list and sees its see: list.
func (g *gate) viewerFor(ctx context.Context, login string) viewer {
	mgr := g.cfg.ChatAgent
	if names, ok := g.cfg.Contacts[login]; ok {
		return viewer{login: login, tier: config.TierContact,
			message: managerFirst(mgr, names), see: managerFirst(mgr, g.cfg.ContactSee[login])}
	}
	msg := append([]string{mgr}, g.cfg.Workers...)
	for _, a := range g.liveSpawned(ctx) {
		msg = append(msg, a.Name)
	}
	return viewer{login: login, tier: config.TierOperator, message: msg}
}

// tierFor is viewerFor's tier alone, without the registry read.
func (g *gate) tierFor(login string) string {
	if _, ok := g.cfg.Contacts[login]; ok {
		return config.TierContact
	}
	return config.TierOperator
}

func managerFirst(mgr string, names []string) []string {
	out := make([]string, 0, len(names))
	if slices.Contains(names, mgr) {
		out = append(out, mgr)
	}
	for _, n := range names {
		if n != mgr && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func (v viewer) mayMessage(name string) bool { return slices.Contains(v.message, name) }

// buildAgents: the manager first, then message agents in config order, then
// see agents. fresh is Config.ContactSession. chats is the broker's summary
// (nil: unknown, so no agent is messageable and no count is shown).
func buildAgents(v viewer, manager string, recs map[string]AgentRecord, hubDown bool,
	labels map[string]string, fresh func(string) error, chats map[string]ChatAgentSummary) agentsAnswer {
	op := v.tier == config.TierOperator
	ans := agentsAnswer{Login: v.login, Tier: v.tier, Agents: []agentEntry{}}
	if op {
		ans.Console = chatConsolePath
	}
	entry := func(name, access string) agentEntry {
		e := agentEntry{Name: name, Role: "worker", Label: labels[name], Access: access}
		if name == manager {
			e.Role = "manager"
		}
		rec, found := recs[name]
		down := hubDown
		if found && !usableRecord(rec) {
			// A record whose hub id cannot be a path segment reads as unknown, and
			// nothing is built from it.
			rec, down = AgentRecord{}, true
		}
		e.State, e.Activity = agentState(rec, found, down)
		if access == accessSee {
			e.Activity = ""
			return e
		}
		if v.tier == config.TierContact && !contactFresh(e.State, name, fresh) {
			e.State, e.Activity = "not-fresh", ""
		}
		if sum, ok := chats[name]; ok {
			e.CanMessage = true
			n := min(max(sum.Unread, 0), msgstore.MaxUnread)
			e.Unread = &n
		}
		if op && found && rec.ID != "" && e.State != "unknown" {
			e.Terminal = "/agents/" + rec.ID + "/terminal"
		}
		return e
	}
	type row struct{ name, access string }
	var rows []row
	for _, n := range v.message {
		rows = append(rows, row{n, accessMessage})
	}
	for _, n := range v.see {
		rows = append(rows, row{n, accessSee})
	}
	slices.SortStableFunc(rows, func(a, b row) int {
		return cmp.Compare(boolInt(b.name == manager), boolInt(a.name == manager))
	})
	for _, r := range rows {
		ans.Agents = append(ans.Agents, entry(r.name, r.access))
	}
	return ans
}

// markSpawned names the template of each spawned agent in ans and, where
// the labels file gives it none, shows its spawn label, else its template.
func markSpawned(ans *agentsAnswer, spawned map[string]SpawnedAgent) {
	for i := range ans.Agents {
		a, ok := spawned[ans.Agents[i].Name]
		if !ok {
			continue
		}
		ans.Agents[i].Template, ans.Agents[i].NoFiles = a.Template, true
		if ans.Agents[i].Label == "" {
			ans.Agents[i].Label = cmp.Or(a.Label, "from template "+a.Template)
		}
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// contactFresh: a nil fresh refuses every contact post (servePost), so it
// reads as not fresh here.
func contactFresh(state, name string, fresh func(string) error) bool {
	if state == "no-record" || state == "unknown" {
		return true
	}
	return fresh != nil && fresh(name) == nil
}

// errBadUserID: a hub record names an id that cannot be a path segment.
var errBadUserID = errors.New("the hub named an unusable id")

// chatSummaryWait bounds the summary read for one agent list.
const chatSummaryWait = 5 * time.Second

// chatSummary is the broker's answer for login, or nil on any fault or
// without a backend: no agent is then messageable.
func (g *gate) chatSummary(ctx context.Context, login string) map[string]ChatAgentSummary {
	if g.cfg.Chat == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, chatSummaryWait)
	defer cancel()
	sum, err := g.cfg.Chat.Summary(ctx, login)
	if err != nil || sum == nil {
		return nil
	}
	return sum
}

// records: no source is an error (every state reads "unknown").
func (g *gate) records(ctx context.Context) (map[string]AgentRecord, error) {
	if g.cfg.AgentRecords == nil {
		return nil, errors.New("no agent records source")
	}
	return g.cfg.AgentRecords(ctx)
}

func (g *gate) labels() map[string]string {
	if g.cfg.Labels == nil {
		return nil
	}
	return g.cfg.Labels()
}

// agentsAnswerTTL: one list costs a hub records read and a broker summary.
const agentsAnswerTTL = 2 * time.Second

type cachedAnswer struct {
	body []byte
	at   time.Time
}

// cachedAgents is keyed by login alone: an answer is never handed to another
// login. It also returns the cache's epoch, for storeAgents.
func (c *chatPage) cachedAgents(login string) ([]byte, bool, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.answers[login]
	if !ok || c.now().Sub(a.at) >= agentsAnswerTTL {
		return nil, false, c.epoch
	}
	return a.body, true, c.epoch
}

// forgetAgents drops login's cached list (every login's for ""): its
// unread counts changed, by a read mark, a post or a chat event. The epoch
// moves too, so a list read before the change is not stored after it.
func (c *chatPage) forgetAgents(login string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	maps.DeleteFunc(c.answers, func(k string, _ cachedAnswer) bool { return login == "" || strings.EqualFold(k, login) })
}

// storeAgents keeps body unless the cache was forgotten since epoch.
func (c *chatPage) storeAgents(login string, body []byte, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != c.epoch {
		return
	}
	if c.answers == nil {
		c.answers = map[string]cachedAnswer{}
	}
	now := c.now()
	maps.DeleteFunc(c.answers, func(_ string, a cachedAnswer) bool { return now.Sub(a.at) >= agentsAnswerTTL })
	c.answers[login] = cachedAnswer{body: body, at: now}
}

func (c *chatPage) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (g *gate) serveAgents(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer) {
	answer := func(body []byte) {
		g.answerChat(w, line, DecisionAllow, http.StatusOK, func() {
			w.Header().Set("Content-Type", "application/json")
			// Like every forwarded /api/ answer: opened as a page, an inert document.
			w.Header().Set("Content-Security-Policy", "sandbox")
		}, body, r)
	}
	body, ok, epoch := g.chat.cachedAgents(v.login)
	if ok {
		answer(body)
		return
	}
	ctx := r.Context()
	recs, err := g.records(ctx)
	ans := buildAgents(v, g.cfg.ChatAgent, recs, err != nil, g.labels(), g.cfg.ContactSession, g.chatSummary(ctx, v.login))
	if v.tier == config.TierOperator {
		markSpawned(&ans, spawnedInfo(g.liveSpawned(ctx)))
	}
	if g.filesOnFor(v.login) {
		ans.Files = &filesInfo{MaxBytes: g.files.cfg.MaxBytes, Extensions: g.files.cfg.Extensions,
			Uploads: !g.files.cfg.NoUploads, Shares: !g.files.cfg.NoShares}
	}
	ans.NewConversation = v.tier == config.TierOperator && g.cfg.NewConversation != nil
	ans.Voice = g.voiceInfoFor(v.login)
	ans.ReadAloud = g.readAloudFor(v.login)
	ans.Speech = g.speechInfoFor(v.login)
	body, err = json.Marshal(ans)
	if err != nil {
		g.answerChat(w, line, DecisionChatUnavailable, http.StatusBadGateway, nil, []byte("cannot encode the agent list\n"), r)
		return
	}
	g.chat.storeAgents(v.login, body, epoch)
	answer(body)
}
