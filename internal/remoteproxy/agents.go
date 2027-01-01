package remoteproxy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// The chat page's agent list (GET /lever/api/agents), built per login from
// lever.yaml, the broker's agent states (its operator socket) and the labels
// file: states, labels and the feature flags. An agent outside the login's
// lists never appears; a see-only agent carries no activity. Who may
// message whom, and unread counts, are the rooms' (GET /lever/api/rooms):
// the broker's rooms decide, never this list.

// AgentRecord is one agent's state as the chat page may use it. Phase and
// Activity are agent-reported text, already reduced to known words.
type AgentRecord struct {
	Phase, Activity string
	// ContainerDown: the record says running, the container is not live.
	ContainerDown bool
	// Question: a question waits for an answer in its terminal.
	Question bool
	// Refused: the model API refuses the instance's credential. Contacts are
	// not told.
	Refused bool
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
	// Template: the agent was spawned from it (operator only).
	Template string `json:"template,omitempty"`
}

type agentsAnswer struct {
	Login string `json:"login"`
	// Handle is the login's own handle in rooms ("" for none): the page's
	// "To me" filter matches it against a message's to.
	Handle    string       `json:"handle,omitempty"`
	Tier      string       `json:"tier"`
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
	// Terminal: this instance has a web terminal (operator only).
	Terminal bool `json:"terminal,omitempty"`
	// ChatServer is the central chat server's host, when chat is kept on
	// one (operator only).
	ChatServer string `json:"chatServer,omitempty"`
	// Peers: the pinned instances with a page address (operator only).
	Peers []Peer `json:"peers,omitempty"`
	// Frame: the sites that may show the chat in a frame (operator only).
	Frame *frameInfo `json:"frame,omitempty"`
}

// Peer is a pinned instance with the address of its own page: its id, this
// instance's label for it ("" for none) and its https origin. From config
// only; the proxy never calls it.
type Peer struct {
	Instance string `json:"instance"`
	Name     string `json:"name,omitempty"`
	URL      string `json:"url"`
	// Frames: the page may show its watch-only pages in a frame (embed.go).
	Frames bool `json:"frames,omitempty"`
}

// filesInfo is checked by the page; the proxy checks it again.
type filesInfo struct {
	MaxBytes   int64    `json:"maxBytes"`
	Extensions []string `json:"extensions"`
	Uploads    bool     `json:"uploads"`
	// Scripts: an HTML file's scripts run in its preview.
	Scripts bool `json:"scripts"`
}

const (
	accessMessage = "message"
	accessSee     = "see"
)

// agentState: anything outside the runtime's known words is "unknown" (state) or
// left out (activity). recordsUnknown: the broker's agent states could not be
// read, so every state is "unknown".
func agentState(rec AgentRecord, found, recordsUnknown bool) (string, string) {
	switch {
	case recordsUnknown:
		return "unknown", ""
	case !found:
		return "no-record", ""
	}
	switch rec.Phase {
	case "running":
		if rec.ContainerDown {
			return "error", ""
		}
		if rec.Refused {
			return "running", "refused"
		}
		if rec.Question {
			return "running", "question"
		}
		return "running", activityWord(rec.Activity)
	case "resumed", "created", "provisioning", "cloning", "starting":
		// Interim phases: a message is refused until the agent runs.
		return "starting", ""
	case "suspended":
		return "suspended", ""
	case "stopping", "stopped":
		return "stopped", ""
	case "error", "halted":
		// halted: the platform ended a run that should still run.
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
// A login of neither tier gets no tier and no agent (admit refuses it first).
func (g *gate) viewerFor(ctx context.Context, login string) viewer {
	if g.isHub() {
		return g.hubViewer(login)
	}
	mgr := g.cfg.ChatAgent
	switch g.tierFor(login) {
	case config.TierContact:
		return viewer{login: login, tier: config.TierContact,
			message: managerFirst(mgr, g.cfg.Contacts[login]), see: managerFirst(mgr, g.cfg.ContactSee[login])}
	case config.TierOperator:
		msg := append([]string{mgr}, g.cfg.Workers...)
		for _, a := range g.liveSpawned(ctx) {
			msg = append(msg, a.Name)
		}
		return viewer{login: login, tier: config.TierOperator, message: msg}
	}
	return viewer{login: login}
}

// tierFor is viewerFor's tier alone, without the registry read: contact for
// a login of Contacts, operator for one of Operators, "" for any other. No
// login is an operator by default. A login in both lists is a contact, the
// smaller tier (config refuses it anyway).
func (g *gate) tierFor(login string) string {
	if login == "" {
		return ""
	}
	if _, ok := g.cfg.Contacts[login]; ok {
		return config.TierContact
	}
	if slices.Contains(g.cfg.Operators, login) {
		return config.TierOperator
	}
	return ""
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
// see agents. fresh is Config.ContactSession.
func buildAgents(v viewer, manager string, recs map[string]AgentRecord, recordsUnknown bool,
	labels map[string]string, fresh func(string) error) agentsAnswer {
	ans := agentsAnswer{Login: v.login, Tier: v.tier, Agents: []agentEntry{}}
	entry := func(name, access string) agentEntry {
		e := agentEntry{Name: name, Role: "worker", Label: labels[name], Access: access}
		if name == manager {
			e.Role = "manager"
		}
		rec, found := recs[name]
		rec.Refused = rec.Refused && v.tier == config.TierOperator
		e.State, e.Activity = agentState(rec, found, recordsUnknown)
		if access == accessSee {
			e.Activity = ""
			return e
		}
		if v.tier != config.TierOperator && !contactFresh(e.State, name, fresh) {
			e.State, e.Activity = "not-fresh", ""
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
		ans.Agents[i].Template = a.Template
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

// agentsAnswerTTL: one list costs a records read.
const agentsAnswerTTL = 2 * time.Second

type cachedAnswer struct {
	body []byte
	at   time.Time
}

// cachedAgents is keyed by login alone: an answer is never handed to another
// login.
func (c *chatPage) cachedAgents(login string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a, ok := c.answers[login]
	if !ok || c.now().Sub(a.at) >= agentsAnswerTTL {
		return nil, false
	}
	return a.body, true
}

func (c *chatPage) storeAgents(login string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
			// Opened as a page, an inert document.
			w.Header().Set("Content-Security-Policy", "sandbox")
		}, body, r)
	}
	body, ok := g.chat.cachedAgents(v.login)
	if ok {
		answer(body)
		return
	}
	ctx := r.Context()
	var ans agentsAnswer
	if g.isHub() {
		ans = hubAgents(v)
	} else {
		recs, err := g.records(ctx)
		ans = buildAgents(v, g.cfg.ChatAgent, recs, err != nil, g.labels(), g.cfg.ContactSession)
	}
	ans.Handle = g.cfg.Handles[v.login]
	if v.tier == config.TierOperator && !g.isHub() {
		markSpawned(&ans, spawnedInfo(g.liveSpawned(ctx)))
	}
	if g.filesOnFor(v.login) {
		ans.Files = &filesInfo{MaxBytes: g.files.cfg.MaxBytes, Extensions: g.files.cfg.Extensions,
			Uploads: !g.files.cfg.NoUploads, Scripts: !g.files.cfg.NoScripts}
	}
	ans.NewConversation = v.tier == config.TierOperator && g.cfg.NewConversation != nil
	ans.Terminal = v.tier == config.TierOperator && g.cfg.Terminal != nil
	if v.tier == config.TierOperator {
		ans.ChatServer = g.cfg.ChatCentral
		ans.Peers = slices.Clone(g.cfg.Peers)
		if g.chatFramesOn() {
			ans.Frame = &frameInfo{Sites: slices.Clone(g.cfg.ChatOrigins), Write: g.cfg.ChatWriting}
		}
	}
	ans.Voice = g.voiceInfoFor(v.login)
	ans.ReadAloud = g.readAloudFor(v.login)
	ans.Speech = g.speechInfoFor(v.login)
	body, err := json.Marshal(ans)
	if err != nil {
		g.answerChat(w, line, DecisionChatUnavailable, http.StatusBadGateway, nil, []byte("cannot encode the agent list\n"), r)
		return
	}
	g.chat.storeAgents(v.login, body)
	answer(body)
}
