package remoteproxy

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/stevegeek/lever/v2/internal/chathook"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// ChatHook is one chat.hooks entry: a service that puts links on words of
// the messages of the rooms it may read.
type ChatHook struct {
	Book *chathook.Book
	// Rooms are room ids, and names of this instance's own rooms.
	Rooms []string
	// AllRooms: every room instead, those of other owners too.
	AllRooms bool
	// Contacts: it may read a room that holds a contact.
	Contacts bool
}

// notesWait bounds what a page's request for notes waits, the read of the
// messages included. A call goes on for the next request only within it.
const notesWait = 8 * time.Second

// hooksOf is the hooks that read rm, as login reads it. Only a room of this
// instance's own is known by its name: a room of two has none, and another
// owner chooses the name of its room.
func (g *gate) hooksOf(login string, rm *ChatRoom) (hooks []ChatHook, contacts bool) {
	if rm.Source == "retired" {
		return nil, false // the list does not say whether a contact wrote there
	}
	contacts = rm.Contacts || g.tierFor(login) != config.TierOperator
	for _, h := range g.cfg.Hooks {
		if contacts && !h.Contacts {
			continue
		}
		own := rm.Source == "config" || rm.Source == "page"
		if h.AllRooms || slices.Contains(h.Rooms, rm.ID) || own && slices.Contains(h.Rooms, rm.Name) {
			hooks = append(hooks, h)
		}
	}
	return hooks, contacts
}

func (g *gate) hooksOn(string) bool { return len(g.cfg.Hooks) > 0 }

// pageNote is a note as the page gets it, under its message's id.
type pageNote struct {
	Match string `json:"match"`
	Href  string `json:"href"`
	Title string `json:"title,omitempty"`
}

type notesAnswer struct {
	// Notes has an entry for each message a hook answered for.
	Notes map[string][]pageNote `json:"notes"`
	// Next is when to ask again, in seconds.
	Next int `json:"next"`
}

// serveRoomNotes is what the hooks add to one page of the room's messages.
// It reads the page as the login, so a hook adds nothing a login may not
// read, and the query is serveRoomHistory's.
func (g *gate) serveRoomNotes(c *call) {
	room, ok := g.chatRoom(c)
	if !ok {
		return
	}
	before, limit, ok := g.pageQuery(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), notesWait)
	defer cancel()
	list, err := g.cfg.Chat.Rooms(ctx, c.login)
	if err != nil {
		g.refuseBackend(c, err)
		return
	}
	i := slices.IndexFunc(list, func(r ChatRoom) bool { return r.ID == room })
	var hooks []ChatHook
	var contacts bool
	if i >= 0 {
		hooks, contacts = g.hooksOf(c.login, &list[i])
	}
	if len(hooks) == 0 {
		g.refuseChat(c.w, c.r, c.line, http.StatusNotFound, "no-hook")
		return
	}
	page, err := g.cfg.Chat.History(ctx, c.login, room, before, limit)
	if err != nil {
		g.refuseBackend(c, err)
		return
	}
	msgs := hookMessages(page.Messages)
	out := notesAnswer{Notes: map[string][]pageNote{}, Next: int(chathook.MaxTTL / time.Second)}
	n := 0
	for _, h := range hooks {
		notes, again := h.Book.Notes(ctx, chathook.Room{ID: room, Name: list[i].Name, Contacts: contacts}, msgs)
		out.Next = min(out.Next, int(again/time.Second)+1)
		for id, of := range notes {
			all := out.Notes[id]
			if all == nil {
				all = []pageNote{}
			}
			for _, note := range of {
				all = append(all, pageNote{note.Match, note.Href, note.Title})
				n++
			}
			out.Notes[id] = all
		}
	}
	c.line.Count = &n
	g.answerChatJSON(c.w, c.r, c.line, DecisionChat, http.StatusOK, out)
}

// hookMessages is msgs as a hook gets them: who wrote each and its text.
// Lever's own lines and messages with no text are left out. A person is
// their handle; a person of another instance has none here, and their login
// is not given.
func hookMessages(msgs []ChatMessage) []chathook.Message {
	var out []chathook.Message
	for _, m := range msgs {
		if m.Text == "" || m.Kind == "system" {
			continue
		}
		h := chathook.Message{ID: m.ID, From: m.From, Kind: m.FromKind, Text: m.Text}
		switch m.FromKind {
		case string(rooms.KindAgent), string(rooms.KindUser):
		case "remote":
			h.Instance, h.Kind = m.Instance, string(rooms.KindAgent)
			if m.Person != "" {
				h.From, h.Kind = "", string(rooms.KindUser)
			}
		default:
			continue
		}
		out = append(out, h)
	}
	return out
}

// pageQuery is before and limit of the query (0: not set). ok is false
// after a refusal.
func (g *gate) pageQuery(c *call) (before uint64, limit int, ok bool) {
	q := c.r.URL.Query()
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > chatPageMax {
			g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, "bad-query")
			return 0, 0, false
		}
		limit = n
	}
	if s := q.Get("before"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n == 0 {
			g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, "bad-query")
			return 0, 0, false
		}
		before = n
	}
	return before, limit, true
}
