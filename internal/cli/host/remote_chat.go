package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The remote proxy's chat backend: the broker's room routes on its 0600
// operator socket, the host user's own channel. The broker decides every
// request by its rooms table; this client only carries the login the proxy
// verified and the room id the page named, and turns the broker's answers
// into the page's shapes, keeping only listed fields and known words.

const (
	// chatAnswerMax bounds a history answer: 200 messages of 16,000
	// characters, JSON-escaped.
	chatAnswerMax = 32 << 20
	// chatSmallMax bounds every other answer and a refusal's body.
	chatSmallMax = 1 << 20
	// chatEventsIdle is the read deadline of the events stream: the broker
	// pings every 20 s, so a silent minute is a dead stream.
	chatEventsIdle = 60 * time.Second
	// maxChatEventLine bounds one events line (ids and names only).
	maxChatEventLine = 64 << 10
)

// remoteChat is nil when the state directory is inside the tree: the broker
// then binds no operator socket and has no store, and every chat route
// answers 503.
func remoteChat(app *config.App, st state.State) *chatClient {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return &chatClient{client: udsClient(st.OperatorSock()), base: udsURL}
}

// remoteChatBackend is remoteChat as the proxy's backend: a nil interface,
// not a nil pointer in one, when there is none.
func remoteChatBackend(c *chatClient) remoteproxy.ChatBackend {
	if c == nil {
		return nil
	}
	return c
}

type chatClient struct {
	client *http.Client // no timeout: the events stream is long; each call has its context
	base   string
	idle   time.Duration // chatEventsIdle when zero (tests)

	// lists is the room list calls of each login (Rooms): at most one runs
	// and one waits, whatever the number of the login's open pages.
	listMu sync.Mutex
	lists  map[string]*roomLists
}

// roomLists is one login's running room list call and the one that runs
// after it.
type roomLists struct {
	running, next *roomList
}

// roomList is one call of the broker's room list, shared by every caller
// that arrived before it started.
type roomList struct {
	done chan struct{}
	out  []remoteproxy.ChatRoom
	err  error
}

// roomListWait bounds one shared room list call (as the proxy's chat
// routes bound theirs).
const roomListWait = 30 * time.Second

// chatRefusal is the broker's refusal: its status and reason header, and
// on an unknown first mention the room's handles from its body.
func chatRefusal(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, chatSmallMax))
	ce := &remoteproxy.ChatError{Status: resp.StatusCode, Word: resp.Header.Get(broker.ReasonHeader)}
	var rf broker.ChatRefusal
	if ce.Word == broker.ReasonChatUnknownMention && json.Unmarshal(body, &rf) == nil {
		for _, h := range rf.Handles {
			if pageMention.MatchString(h) && len(ce.Handles) < maxPageNames {
				ce.Handles = append(ce.Handles, h)
			}
		}
		ce.Name = rf.Name
	}
	return ce
}

// do sends one request and decodes an answer whose status is in ok into
// out (nil: none). Any other status is a *remoteproxy.ChatError.
func (c *chatClient) do(ctx context.Context, method, path string, in any, max int64, out any, ok ...int) (int, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return 0, err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("broker chat: %w", err)
	}
	defer resp.Body.Close()
	accepted := false
	for _, s := range ok {
		accepted = accepted || resp.StatusCode == s
	}
	if !accepted {
		return resp.StatusCode, chatRefusal(resp)
	}
	if out == nil {
		return resp.StatusCode, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("broker chat: %w", err)
	}
	if int64(len(b)) > max {
		return resp.StatusCode, errors.New("broker chat: the answer is too large")
	}
	if err := json.Unmarshal(b, out); err != nil {
		return resp.StatusCode, fmt.Errorf("broker chat: %w", err)
	}
	return resp.StatusCode, nil
}

// pageName is an agent's name or a person's handle as the page may be
// shown it.
var pageName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// pageMention is a name a text may mention: a pageName, or agent@instance
// for an agent of another instance.
var pageMention = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}(@[a-z0-9][a-z0-9-]{0,62})?$`)

// pageInstance is the name another instance gives itself, as the page may
// show it: letters, digits, and a few marks, no control or hidden character.
var pageInstance = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,62}$`)

// unresolvedName is a mention that resolved to no member, as the text
// wrote it.
var unresolvedName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,62}$`)

// pageMessage is a broker message as the page sees it, keeping only listed
// fields and known words; false for a message the page cannot show.
func pageMessage(m broker.ChatMessage) (remoteproxy.ChatMessage, bool) {
	if !ids.ValidMessage(m.ID) || m.Time.IsZero() {
		return remoteproxy.ChatMessage{}, false
	}
	switch m.FromKind {
	case "agent", "user", "system":
	case "remote":
		// Another instance's agent: shown only with a name for its instance
		// the page can show as text.
		if !pageInstance.MatchString(m.Instance) || m.From == "" && !ids.ValidLogin(m.Person) || m.From != "" && m.Person != "" {
			return remoteproxy.ChatMessage{}, false
		}
	default:
		return remoteproxy.ChatMessage{}, false
	}
	switch m.Kind {
	case "", "msg", "system":
	default:
		return remoteproxy.ChatMessage{}, false
	}
	out := remoteproxy.ChatMessage{ID: m.ID, Seq: m.Seq, Kind: m.Kind, FromKind: m.FromKind, Mine: m.Mine,
		Text: m.Text, Time: m.Time, Unverified: m.Unverified && m.FromKind == "remote",
		Past: m.Tier == broker.TierPast && m.FromKind == "remote"}
	if pageName.MatchString(m.From) {
		out.From = m.From
	}
	if m.FromKind == "remote" {
		out.Instance, out.Person = m.Instance, m.Person
	}
	switch m.Tier {
	case config.TierOperator, config.TierContact:
		out.Tier = m.Tier
	}
	for _, t := range m.To {
		if pageMention.MatchString(t) && len(out.To) < maxPageNames {
			out.To = append(out.To, t)
		}
	}
	for name, st := range m.States {
		if !pageMention.MatchString(name) || len(out.States) >= maxPageNames {
			continue
		}
		switch st {
		case msgstore.StatePending, msgstore.StateQueued, msgstore.StateDelivered, msgstore.StateFailed,
			msgstore.StateExpired, msgstore.StateSkipped:
			if out.States == nil {
				out.States = map[string]string{}
			}
			out.States[name] = st
		}
	}
	for i, f := range m.Files {
		pf, ok := pageFile(f)
		if !ok || pf.N != i || i >= msgstore.MaxFiles {
			return remoteproxy.ChatMessage{}, false // the routes name a file by its place
		}
		out.Files = append(out.Files, pf)
	}
	out.PreviewsOff = m.PreviewsOff
	return out, true
}

// pageFile is a message's file as the page sees it; false for one whose name
// or kind is not lever's.
func pageFile(f broker.ChatFile) (remoteproxy.ChatFile, bool) {
	ok := chatfiles.SanitizeName(f.Name) == f.Name && f.Kind == chatfiles.Kind(f.Name) && f.Size > 0
	return remoteproxy.ChatFile{N: f.N, Name: f.Name, Size: f.Size, Kind: f.Kind, Preview: f.Preview}, ok
}

// maxPageNames bounds a list of names in one message or room.
const maxPageNames = 128

const (
	// maxRoomList bounds a room list.
	maxRoomList = 512
	// lastPreview bounds, in characters, the text of a room's last
	// message in a room list: a preview, not the message.
	lastPreview = 200
)

// roomName is a room's name as the page may be shown it: a configured
// room's name, or the broker's own "direct", "manager room" and
// "page room <8 hex>".
var roomName = regexp.MustCompile(`^[a-z0-9][a-z0-9 -]{0,62}$`)

// pageRoom is a broker room as the page sees it; false for one it cannot
// show.
func pageRoom(r broker.ChatRoom) (remoteproxy.ChatRoom, bool) {
	if !ids.ValidRoom(r.ID) {
		return remoteproxy.ChatRoom{}, false
	}
	switch r.Shape {
	case broker.ShapeDirect, broker.ShapeAgents, broker.ShapeGroup:
	default:
		return remoteproxy.ChatRoom{}, false
	}
	out := remoteproxy.ChatRoom{ID: r.ID, Shape: r.Shape, CanPost: r.CanPost, CanChange: r.CanChange, CanClear: r.CanClear, Starts: r.Starts,
		Contacts: r.Contacts, Unread: r.Unread, Shared: r.Shared, Members: []remoteproxy.ChatMember{}}
	if roomName.MatchString(r.Name) {
		out.Name = r.Name
	}
	if pageInstance.MatchString(r.Label) {
		out.Label = r.Label
	}
	switch r.Source {
	case "config", "page", "hub", "retired":
		out.Source = r.Source
	}
	out.Pending = r.Pending
	switch r.Failed {
	case broker.FailureRefused, broker.FailureAhead:
		out.Failed = r.Failed
	}
	for _, m := range r.Members {
		if len(out.Members) >= maxPageNames {
			break
		}
		switch {
		case m.Instance != "":
			if inst, name, ok := foreignMember(m); ok {
				cm := remoteproxy.ChatMember{Kind: "agent", Name: m.Name, Instance: inst, InstanceName: name}
				if chatserver.ValidAgentState(m.State) || m.State == broker.StateUnreachable {
					cm.State, cm.Seen = m.State, m.Seen
				}
				if m.NotJoined == broker.NotJoinedNoAgent || m.NotJoined == broker.NotJoinedYet {
					cm.NotJoined = m.NotJoined
				}
				out.Members = append(out.Members, cm)
			}
		case m.Kind == "agent" && pageName.MatchString(m.Name):
			out.Members = append(out.Members, remoteproxy.ChatMember{Kind: "agent", Name: m.Name})
		case m.Kind == "user":
			cm := remoteproxy.ChatMember{Kind: "user"}
			if ids.ValidLogin(m.Login) {
				cm.Login = m.Login
			}
			if pageName.MatchString(m.Handle) {
				cm.Handle = m.Handle
			}
			switch m.Tier {
			case config.TierOperator, config.TierContact:
				cm.Tier = m.Tier
			}
			out.Members = append(out.Members, cm)
		}
	}
	if r.Last != nil {
		if pm, ok := pageMessage(*r.Last); ok {
			if t := []rune(pm.Text); len(t) > lastPreview {
				pm.Text = string(t[:lastPreview])
			}
			out.Last = &pm
		}
	}
	return out, true
}

// Rooms lists the rooms login may read.
// Rooms is login's room list. Callers of one login share calls: a caller
// joins the call that starts next (never one already running, which may
// predate what the caller wants to see), so one login's pages, however
// many, keep at most one list running in the broker and one waiting.
func (c *chatClient) Rooms(ctx context.Context, login string) ([]remoteproxy.ChatRoom, error) {
	c.listMu.Lock()
	if c.lists == nil {
		c.lists = map[string]*roomLists{}
	}
	l := c.lists[login]
	if l == nil {
		l = &roomLists{}
		c.lists[login] = l
	}
	var call *roomList
	switch {
	case l.running == nil:
		call = &roomList{done: make(chan struct{})}
		l.running = call
		go c.runRoomList(login, l, call)
	case l.next == nil:
		call = &roomList{done: make(chan struct{})}
		l.next = call
	default:
		call = l.next
	}
	c.listMu.Unlock()
	select {
	case <-call.done:
		return slices.Clone(call.out), call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// runRoomList runs call, then the call that waited behind it.
func (c *chatClient) runRoomList(login string, l *roomLists, call *roomList) {
	for call != nil {
		ctx, cancel := context.WithTimeout(context.Background(), roomListWait)
		call.out, call.err = c.rooms(ctx, login)
		cancel()
		close(call.done)
		c.listMu.Lock()
		call, l.running, l.next = l.next, l.next, nil
		if call == nil {
			delete(c.lists, login)
		}
		c.listMu.Unlock()
	}
}

func (c *chatClient) rooms(ctx context.Context, login string) ([]remoteproxy.ChatRoom, error) {
	var ans broker.ChatRoomsResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatRooms+"?"+url.Values{"login": {login}}.Encode(),
		nil, chatAnswerMax, &ans, http.StatusOK); err != nil {
		return nil, err
	}
	out := make([]remoteproxy.ChatRoom, 0, len(ans.Rooms))
	for _, r := range ans.Rooms {
		if len(out) >= maxRoomList {
			break
		}
		if pr, ok := pageRoom(r); ok {
			out = append(out, pr)
		}
	}
	return out, nil
}

func (c *chatClient) History(ctx context.Context, login, room string, before uint64, limit int) (remoteproxy.ChatPage, error) {
	q := url.Values{"login": {login}, "room": {room}}
	if before > 0 {
		q.Set("before", strconv.FormatUint(before, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(min(limit, 200)))
	}
	var ans broker.ChatHistoryResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatHistory+"?"+q.Encode(), nil, chatAnswerMax, &ans, http.StatusOK); err != nil {
		return remoteproxy.ChatPage{}, err
	}
	page := remoteproxy.ChatPage{Messages: []remoteproxy.ChatMessage{}, More: ans.More, Unread: ans.Unread}
	if ids.ValidMessage(ans.Read) {
		page.Read = ans.Read
	}
	for _, m := range ans.Messages {
		if pm, ok := pageMessage(m); ok {
			page.Messages = append(page.Messages, pm)
		}
	}
	return page, nil
}

func (c *chatClient) Send(ctx context.Context, login, room string, post remoteproxy.ChatPost) (remoteproxy.ChatSent, bool, error) {
	var ans broker.ChatSendResponse
	status, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatSend,
		broker.ChatSendRequest{Login: login, Room: room, Text: post.Text, Key: post.Key, WholeRoom: post.WholeRoom, Files: post.Files},
		chatSmallMax, &ans, http.StatusCreated, http.StatusOK)
	if err != nil {
		return remoteproxy.ChatSent{}, false, err
	}
	pm, ok := pageMessage(ans.Message)
	if !ok || pm.FromKind != "user" || !pm.Mine {
		return remoteproxy.ChatSent{}, false, errors.New("broker chat: the send answer is not the person's message")
	}
	sent := remoteproxy.ChatSent{Message: pm, Replay: ans.Replay}
	for _, n := range ans.Unresolved {
		if unresolvedName.MatchString(n) && len(sent.Unresolved) < maxPageNames {
			sent.Unresolved = append(sent.Unresolved, n)
		}
	}
	return sent, status == http.StatusCreated, nil
}

func (c *chatClient) MarkRead(ctx context.Context, login, room, id string) error {
	_, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatRead,
		broker.ChatReadRequest{Login: login, Room: room, ID: id}, 0, nil, http.StatusNoContent, http.StatusOK)
	return err
}

func filesPath(q url.Values) string { return broker.PathOperatorChatFiles + "?" + q.Encode() }

// Upload streams body to the broker, which keeps it for login's next post.
func (c *chatClient) Upload(ctx context.Context, login, room, name string, body io.ReadCloser) (remoteproxy.ChatUpload, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+filesPath(url.Values{"login": {login}, "room": {room}, "name": {name}}), body)
	if err != nil {
		body.Close()
		return remoteproxy.ChatUpload{}, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.client.Do(req)
	if err != nil {
		return remoteproxy.ChatUpload{}, fmt.Errorf("broker chat: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return remoteproxy.ChatUpload{}, chatRefusal(resp)
	}
	var up broker.ChatUpload
	if err := json.NewDecoder(io.LimitReader(resp.Body, chatSmallMax)).Decode(&up); err != nil {
		return remoteproxy.ChatUpload{}, fmt.Errorf("broker chat: %w", err)
	}
	return remoteproxy.ChatUpload{ID: up.ID, Name: up.Name, Size: up.Size}, nil
}

func (c *chatClient) DropUpload(ctx context.Context, login, room, id string) error {
	_, err := c.do(ctx, http.MethodDelete, filesPath(url.Values{"login": {login}, "room": {room}, "id": {id}}), nil, 0, nil, http.StatusNoContent)
	return err
}

// File is file n of a message login may read, as the broker checked it.
func (c *chatClient) File(ctx context.Context, login, room, message string, n int, view bool) (remoteproxy.ChatFile, io.ReadCloser, error) {
	q := url.Values{"login": {login}, "room": {room}, "message": {message}, "n": {strconv.Itoa(n)}}
	if view {
		q.Set("view", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+filesPath(q), nil)
	if err != nil {
		return remoteproxy.ChatFile{}, nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return remoteproxy.ChatFile{}, nil, fmt.Errorf("broker chat: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return remoteproxy.ChatFile{}, nil, chatRefusal(resp)
	}
	var f broker.ChatFile
	err = json.Unmarshal([]byte(resp.Header.Get(broker.ChatFileHeader)), &f)
	pf, ok := pageFile(f)
	if err != nil || !ok || f.N != n || resp.ContentLength != f.Size {
		resp.Body.Close()
		return remoteproxy.ChatFile{}, nil, errors.New("broker chat: the answer is not the file")
	}
	return pf, resp.Body, nil
}

// Events holds the broker's ndjson stream. Each line is one event or a
// ping; a line of another kind, one that does not decode, or one that
// names no room is skipped. A silent stream (no ping within the idle time)
// is ended.
func (c *chatClient) Events(ctx context.Context, each func(remoteproxy.ChatEvent)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+broker.PathOperatorChatEvents, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("broker chat events: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return chatRefusal(resp)
	}
	idle := c.idle
	if idle <= 0 {
		idle = chatEventsIdle
	}
	timer := time.AfterFunc(idle, cancel)
	defer timer.Stop()
	each(remoteproxy.ChatEvent{Kind: remoteproxy.ChatEventOpen})
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4096), maxChatEventLine)
	for sc.Scan() {
		timer.Reset(idle)
		var ev broker.ChatEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Kind {
		case remoteproxy.ChatEventMessage, remoteproxy.ChatEventDelivery, remoteproxy.ChatEventRead, remoteproxy.ChatEventState:
		default:
			continue // a ping, or a kind this proxy does not know
		}
		if !ids.ValidRoom(ev.Room) {
			continue
		}
		switch ev.FromKind {
		case "agent", "user", "system", "remote":
		default:
			ev.FromKind = ""
		}
		id := ev.ID
		if !ids.ValidMessage(id) {
			id = ""
		}
		login := ""
		if ev.Kind != remoteproxy.ChatEventMessage && ids.ValidLogin(ev.Login) {
			login = ev.Login
		}
		each(remoteproxy.ChatEvent{Kind: ev.Kind, Room: ev.Room, ID: id, FromKind: ev.FromKind, Login: login})
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("broker chat events: %w", err)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("broker chat events: %w", ctx.Err())
	}
	return io.EOF
}
