package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// The page's room and start routes (plan 4.8): make a page room, add or
// remove a member, rename or delete a room, list who may be added; list the
// templates and start an agent. Operators only: authorize refuses a
// contact before the handler, the handler checks the tier again, and the
// broker checks it a third time on its own route. The page's JSON is
// camelCase (canPost, maxInstances); the backend converts the broker's
// snake_case answers into these types. A body is decoded
// strictly, so a field the page may not choose (a creator, grants) is
// refused, not ignored. Only listed words of the broker's refusals reach
// the page.

// Room and start audit decisions.
const (
	DecisionRoomEdit     Decision = "remote-rooms-admin"
	DecisionDenyRoomEdit Decision = "deny-rooms-admin"
	DecisionSpawn        Decision = "remote-spawn"
	DecisionDenySpawn    Decision = "deny-spawn"
)

// AdminError is the broker's refusal of a room or start route: its status,
// its one word, and for a confirm the question the page asks and the token
// its resend carries.
type AdminError struct {
	Status  int
	Word    string
	Confirm string
	Token   string
}

func (e *AdminError) Error() string { return "broker: HTTP " + strconv.Itoa(e.Status) + " " + e.Word }

// RoomAdmin is the broker's room routes, over its operator socket.
type RoomAdmin interface {
	Candidates(ctx context.Context, login string) (RoomCandidates, error)
	Create(ctx context.Context, login string, req RoomCreate) (AdminRoom, error)
	// Member adds (add) or removes one member of the page room id.
	Member(ctx context.Context, login, room string, add bool, req RoomMember) (AdminRoom, error)
	// Delete removes a room made on the page; force deletes one whose chat
	// server is ahead of this instance (the operator was asked first).
	Delete(ctx context.Context, login, room string, force bool) error
	// Rename gives the page room id a new name; the id stays.
	Rename(ctx context.Context, login, room, name string) (AdminRoom, error)
	// Clear removes every message of the room id, of any kind this instance
	// owns; pending when the chat server has yet to take it.
	Clear(ctx context.Context, login, room string) (pending bool, err error)
	// Instances is the central server's other instances, for a room shared
	// with them (a hub only).
	Instances(ctx context.Context, login string) (RoomInstances, error)
}

// RoomCreate is the page's body of POST /lever/api/rooms. Token is the one
// a confirm refusal gave: it confirms that change and no other. Shared
// makes the room on the central server with agents of these other
// instances (a hub only); such a room holds people only.
type RoomCreate struct {
	Name   string         `json:"name"`
	Agents []string       `json:"agents,omitempty"`
	People []string       `json:"people,omitempty"`
	Shared []RoomInstance `json:"shared,omitempty"`
	Token  string         `json:"token,omitempty"`
}

// RoomRename is the page's body of POST /lever/api/rooms/{room}/name.
type RoomRename struct {
	Name string `json:"name"`
}

// RoomInstance is another instance in a shared room and the agents of it
// the room names.
type RoomInstance struct {
	Instance string   `json:"instance"`
	Agents   []string `json:"agents,omitempty"`
}

// RoomMember is the page's body of the members routes: one agent, one
// person, or one other instance with its agents (a shared room); Token as
// for RoomCreate (add of an agent or a person only).
type RoomMember struct {
	Agent    string   `json:"agent,omitempty"`
	Person   string   `json:"person,omitempty"`
	Instance string   `json:"instance,omitempty"`
	Agents   []string `json:"agents,omitempty"`
	Token    string   `json:"token,omitempty"`
}

// valid is the shape check of a member body: exactly one of an agent, a
// person and an instance; agents only with an instance being added; a
// token only on the add of an agent or a person.
func (m RoomMember) valid(add bool) bool {
	n := 0
	for _, s := range []string{m.Agent, m.Person, m.Instance} {
		if s != "" {
			n++
		}
	}
	switch {
	case n != 1:
		return false
	case len(m.Agents) > 0 && (m.Instance == "" || !add):
		return false
	case m.Token != "" && (!add || m.Instance != ""):
		return false
	}
	return true
}

// AdminRoom is a page room as the routes answer it (the broker's ChatRoom,
// listed fields only). Shared: the room is on the central server.
type AdminRoom struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Source    string        `json:"source,omitempty"`
	Shared    bool          `json:"shared,omitempty"`
	CanPost   bool          `json:"canPost"`
	CanChange bool          `json:"canChange,omitempty"`
	Contacts  bool          `json:"contacts,omitempty"`
	Members   []AdminMember `json:"members"`
	// Pending: the change is written on the instance and not yet on the
	// chat server; it heals. Failed: as ChatRoom's.
	Pending bool   `json:"pending,omitempty"`
	Failed  string `json:"failed,omitempty"`
}

// AdminMember is one member of an AdminRoom. Instance and InstanceName
// are set for an agent of another instance (read-only on the page).
type AdminMember struct {
	Kind         string `json:"kind"`
	Name         string `json:"name,omitempty"`
	Handle       string `json:"handle,omitempty"`
	Tier         string `json:"tier,omitempty"`
	Login        string `json:"login,omitempty"`
	Instance     string `json:"instance,omitempty"`
	InstanceName string `json:"instanceName,omitempty"`
}

// RoomInstances is the central server's other instances an operator of a
// hub may put in a shared room.
type RoomInstances struct {
	Instances []RoomInstanceInfo `json:"instances"`
}

// RoomInstanceInfo is one instance: its id, the name it gives itself,
// its key's fingerprint, whether chat.instances pins that key here, the
// agents it offers this instance's rooms, and when it said so last (nil:
// it never did). Fresh says it is connected now.
type RoomInstanceInfo struct {
	ID          string         `json:"id"`
	Name        string         `json:"name,omitempty"`
	Fingerprint string         `json:"fingerprint"`
	Pinned      bool           `json:"pinned"`
	Offered     []OfferedAgent `json:"offered,omitempty"`
	OfferedAt   *time.Time     `json:"offeredAt,omitempty"`
	Fresh       bool           `json:"fresh,omitempty"`
}

// OfferedAgent is one agent an instance offers: its name, its label there
// ("" for none) and what it does (working, idle, asleep or stopped).
type OfferedAgent struct {
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
	State string `json:"state"`
}

// RoomCandidates is who an operator may add.
type RoomCandidates struct {
	Agents []RoomCandidate `json:"agents"`
	People []RoomCandidate `json:"people"`
}

// RoomCandidate is one party of RoomCandidates.
type RoomCandidate struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Label  string `json:"label,omitempty"`
	Role   string `json:"role,omitempty"`
	Handle string `json:"handle,omitempty"`
	Tier   string `json:"tier,omitempty"`
	Login  string `json:"login,omitempty"`
}

// roomWords are the refusal words that reach the page, by status.
var roomWords = map[int][]string{
	http.StatusBadRequest: {"bad-request", "bad-name", "bad-member"},
	http.StatusForbidden:  {"not-allowed", "contact-not-allowed"},
	http.StatusNotFound:   {"no-room"},
	http.StatusConflict: {"config-room", "name-taken", "already-member", "not-member", "too-many-rooms", "too-many-members", "confirm",
		"server-ahead", "too-many-deleted", "not-offered", "unchecked"},
	http.StatusTooManyRequests: {"rate"},
	http.StatusBadGateway:      {"server-refused"},
}

// spawnWords are the start route's refusal words that reach the page.
var spawnWords = map[int][]string{
	http.StatusBadRequest:            {"bad-request", "bad-task", "bad-label", "bad-memory"},
	http.StatusForbidden:             {"not-allowed"},
	http.StatusNotFound:              {"no-template"},
	http.StatusConflict:              {"template-full", "template-busy", "memory-busy"},
	http.StatusRequestEntityTooLarge: {"task-too-long"},
	http.StatusTooManyRequests:       {"rate-limited"},
	http.StatusServiceUnavailable:    {"jail-rules-missing"},
}

// adminRefusal is the page's status and body for a backend error: a listed
// word keeps its status; anything else is 503 unavailable. The confirm
// question and its token ride only with their word.
func adminRefusal(err error, words map[int][]string) (int, map[string]string) {
	var ae *AdminError
	if errors.As(err, &ae) && slices.Contains(words[ae.Status], ae.Word) {
		body := map[string]string{"error": ae.Word}
		if ae.Word == "confirm" && ae.Confirm != "" && ae.Token != "" {
			body["confirm"], body["token"] = ae.Confirm, ae.Token
		}
		return ae.Status, body
	}
	return http.StatusServiceUnavailable, map[string]string{"error": "unavailable"}
}

// decodePage decodes a page body strictly: one JSON value, no unknown
// field. An empty body is the zero value when empty is allowed.
func decodePage(r *http.Request, v any, empty bool) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) && empty {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// adminCall is one room or start request after the route's checks.
type adminCall struct {
	g       *gate
	c       *call
	allow   Decision
	deny    Decision
	words   map[int][]string
	backend bool // the backend is wired
}

func (a adminCall) refuse(status int, word string) {
	a.c.line.Reason = word
	a.g.answerChatJSON(a.c.w, a.c.r, a.c.line, a.deny, status, map[string]string{"error": word})
}

// ready checks the tier again, and that the broker is wired.
func (a adminCall) ready() bool {
	if a.g.tierFor(a.c.login) != config.TierOperator {
		a.refuse(http.StatusForbidden, "not-allowed")
		return false
	}
	if !a.backend {
		a.refuse(http.StatusServiceUnavailable, "unavailable")
		return false
	}
	return true
}

func (a adminCall) answer(status int, body any, err error) {
	if err != nil {
		code, b := adminRefusal(err, a.words)
		a.c.line.Reason = b["error"]
		a.g.answerChatJSON(a.c.w, a.c.r, a.c.line, a.deny, code, b)
		return
	}
	a.g.answerChatJSON(a.c.w, a.c.r, a.c.line, a.allow, status, body)
}

func (g *gate) roomCall(c *call) adminCall {
	return adminCall{g: g, c: c, allow: DecisionRoomEdit, deny: DecisionDenyRoomEdit, words: roomWords, backend: g.cfg.RoomAdmin != nil}
}

func serveRoomCandidates(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	out, err := g.cfg.RoomAdmin.Candidates(ctx, c.login)
	a.answer(http.StatusOK, out, err)
}

// serveRoomInstances lists the other instances this one pins for the
// new-room form's picker (none: the form shows no picker).
func serveRoomInstances(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	out, err := g.cfg.RoomAdmin.Instances(ctx, c.login)
	a.answer(http.StatusOK, out, err)
}

func serveRoomCreate(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	var req RoomCreate
	if decodePage(c.r, &req, false) != nil {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	room, err := g.cfg.RoomAdmin.Create(ctx, c.login, req)
	a.answer(http.StatusCreated, room, err)
}

func serveRoomMember(add bool) func(g *gate, c *call) {
	return func(g *gate, c *call) {
		a := g.roomCall(c)
		if !a.ready() {
			return
		}
		var req RoomMember
		if decodePage(c.r, &req, false) != nil || !req.valid(add) {
			a.refuse(http.StatusBadRequest, "bad-request")
			return
		}
		if req.Agent != "" {
			// Page-chosen and not checked here: bounded before it is audited.
			c.line.Agent = truncateAudit(req.Agent)
		}
		ctx, cancel := backendCtx(c)
		defer cancel()
		room, err := g.cfg.RoomAdmin.Member(ctx, c.login, c.params["room"], add, req)
		a.answer(http.StatusOK, room, err)
	}
}

func serveRoomRename(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	var req RoomRename
	if decodePage(c.r, &req, false) != nil || req.Name == "" {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	room, err := g.cfg.RoomAdmin.Rename(ctx, c.login, c.params["room"], req.Name)
	a.answer(http.StatusOK, room, err)
}

func serveRoomClear(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	var req struct{}
	if decodePage(c.r, &req, false) != nil {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	pending, err := g.cfg.RoomAdmin.Clear(ctx, c.login, c.params["room"])
	a.answer(http.StatusOK, map[string]bool{"cleared": true, "pending": pending}, err)
}

func serveRoomDelete(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	var req struct {
		Force bool `json:"force"`
	}
	if decodePage(c.r, &req, true) != nil {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	ctx, cancel := backendCtx(c)
	defer cancel()
	err := g.cfg.RoomAdmin.Delete(ctx, c.login, c.params["room"], req.Force)
	a.answer(http.StatusOK, map[string]bool{"deleted": true}, err)
}

// backendCtx is the request's context bounded by chatBackendWait, as the
// chat routes bound theirs: a slow broker holds no page request longer.
func backendCtx(c *call) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.r.Context(), chatBackendWait)
}
