package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"

	"github.com/stevegeek/lever/internal/config"
)

// The page's room and start routes (plan 4.8): make a page room, add or
// remove a member, delete a room, list who may be added; list the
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
	DecisionRoomsAdmin     Decision = "remote-rooms-admin"
	DecisionDenyRoomsAdmin Decision = "deny-rooms-admin"
	DecisionSpawn          Decision = "remote-spawn"
	DecisionDenySpawn      Decision = "deny-spawn"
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
	Delete(ctx context.Context, login, room string) error
}

// RoomCreate is the page's body of POST /lever/api/rooms. Token is the one
// a confirm refusal gave: it confirms that change and no other.
type RoomCreate struct {
	Name   string   `json:"name"`
	Agents []string `json:"agents,omitempty"`
	People []string `json:"people,omitempty"`
	Token  string   `json:"token,omitempty"`
}

// RoomMember is the page's body of the members routes: one agent or one
// person; Token as for RoomCreate (add only).
type RoomMember struct {
	Agent  string `json:"agent,omitempty"`
	Person string `json:"person,omitempty"`
	Token  string `json:"token,omitempty"`
}

// AdminRoom is a page room as the routes answer it (the broker's ChatRoom,
// listed fields only).
type AdminRoom struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Kind      string        `json:"kind"`
	Source    string        `json:"source,omitempty"`
	CanPost   bool          `json:"canPost"`
	CanChange bool          `json:"canChange,omitempty"`
	Contacts  bool          `json:"contacts,omitempty"`
	Members   []AdminMember `json:"members"`
}

// AdminMember is one member of an AdminRoom.
type AdminMember struct {
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Handle string `json:"handle,omitempty"`
	Tier   string `json:"tier,omitempty"`
	Login  string `json:"login,omitempty"`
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
	http.StatusBadRequest:      {"bad-request", "bad-name", "bad-member"},
	http.StatusForbidden:       {"not-allowed", "contact-not-allowed"},
	http.StatusNotFound:        {"no-room"},
	http.StatusConflict:        {"config-room", "name-taken", "already-member", "not-member", "too-many-rooms", "too-many-members", "confirm"},
	http.StatusTooManyRequests: {"rate"},
}

// spawnWords are the start route's refusal words that reach the page.
var spawnWords = map[int][]string{
	http.StatusBadRequest:            {"bad-request", "bad-task", "bad-label", "bad-memory"},
	http.StatusForbidden:             {"not-allowed"},
	http.StatusNotFound:              {"no-template"},
	http.StatusConflict:              {"template-full", "template-busy", "memory-busy"},
	http.StatusRequestEntityTooLarge: {"task-too-long"},
	http.StatusTooManyRequests:       {"rate-limited"},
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
	return adminCall{g: g, c: c, allow: DecisionRoomsAdmin, deny: DecisionDenyRoomsAdmin, words: roomWords, backend: g.cfg.RoomAdmin != nil}
}

func serveRoomCandidates(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	out, err := g.cfg.RoomAdmin.Candidates(c.r.Context(), c.login)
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
	room, err := g.cfg.RoomAdmin.Create(c.r.Context(), c.login, req)
	a.answer(http.StatusCreated, room, err)
}

func serveRoomMember(add bool) func(g *gate, c *call) {
	return func(g *gate, c *call) {
		a := g.roomCall(c)
		if !a.ready() {
			return
		}
		var req RoomMember
		if decodePage(c.r, &req, false) != nil || (req.Agent == "") == (req.Person == "") || (!add && req.Token != "") {
			a.refuse(http.StatusBadRequest, "bad-request")
			return
		}
		if req.Agent != "" {
			c.line.Agent = req.Agent
		}
		room, err := g.cfg.RoomAdmin.Member(c.r.Context(), c.login, c.params["room"], add, req)
		a.answer(http.StatusOK, room, err)
	}
}

func serveRoomDelete(g *gate, c *call) {
	a := g.roomCall(c)
	if !a.ready() {
		return
	}
	var req struct{}
	if decodePage(c.r, &req, true) != nil {
		a.refuse(http.StatusBadRequest, "bad-request")
		return
	}
	err := g.cfg.RoomAdmin.Delete(c.r.Context(), c.login, c.params["room"])
	a.answer(http.StatusOK, map[string]bool{"deleted": true}, err)
}
