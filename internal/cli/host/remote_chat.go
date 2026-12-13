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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
)

// The remote proxy's chat backend: the broker's web chat routes on its 0600
// operator socket, the host user's own channel. The broker decides every
// request by its rooms table; this client only carries the login the proxy
// verified, and turns the broker's answers into the page's shapes, keeping
// only listed fields and known words.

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

	mu    sync.Mutex
	chats map[string][2]string // room id -> login and agent, for the events stream
}

// chatRefusal is the broker's refusal: its status and reason header.
func chatRefusal(resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, chatSmallMax))
	return &remoteproxy.ChatError{Status: resp.StatusCode, Word: resp.Header.Get(broker.ReasonHeader)}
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

// The page still speaks of chats of a person and an agent; the broker
// speaks of rooms. Until the page's room routes (stage 4 package 7), this
// client maps a (login, agent) chat to the room of two the broker lists
// for the login, and keeps the ids it has seen so the events stream can
// name the chat. Paging back (before) is not carried yet: the newest page
// is answered, and a page before it is empty.

// dmRoom is the id of the room of two of login and agent, from the rooms
// the broker lists for reader: login's own, or an operator reading all.
func (c *chatClient) dmRoom(ctx context.Context, reader, login, agent string) (string, error) {
	list, err := c.rooms(ctx, reader)
	if err != nil {
		return "", err
	}
	for _, r := range list {
		l, a, ok := dmParties(r)
		if l == "" {
			l = reader // a person who is no operator lists only its own rooms
		}
		if ok && a == agent && strings.EqualFold(l, login) {
			return r.ID, nil
		}
	}
	return "", &remoteproxy.ChatError{Status: http.StatusForbidden, Word: broker.ReasonChatNotAllowed}
}

// dmParties is the login and the agent of a room of two, when the member
// list names the login (an operator's reading, or the reader itself).
func dmParties(r broker.ChatRoom) (login, agent string, ok bool) {
	if r.Kind != "dm" || len(r.Members) != 2 {
		return "", "", false
	}
	for _, m := range r.Members {
		switch m.Kind {
		case "agent":
			agent = m.Name
		case "user":
			login = m.Login
		}
	}
	return login, agent, agent != ""
}

// rooms lists the rooms reader may read, and records each room of two it
// can name for the events stream.
func (c *chatClient) rooms(ctx context.Context, reader string) ([]broker.ChatRoom, error) {
	var ans broker.ChatRoomsResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatRooms+"?"+url.Values{"login": {reader}}.Encode(),
		nil, chatAnswerMax, &ans, http.StatusOK); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.chats == nil {
		c.chats = map[string][2]string{}
	}
	for _, r := range ans.Rooms {
		login, agent, ok := dmParties(r)
		if login == "" {
			login = reader // a person who is no operator lists only its own rooms
		}
		if ok && len(c.chats) < maxChatRooms {
			c.chats[r.ID] = [2]string{strings.ToLower(login), agent}
		}
	}
	return ans.Rooms, nil
}

// maxChatRooms bounds the ids the client keeps.
const maxChatRooms = 4096

func dmAgent(r broker.ChatRoom) string {
	for _, m := range r.Members {
		if m.Kind == "agent" {
			return m.Name
		}
	}
	return ""
}

// pageMessage is a message as the page sees it: from the person ("in") or
// the agent ("out"); a system line is not shown yet. The delivery state of
// a person's post is its one agent's, in the page's three words.
func pageMessage(m broker.ChatMessage) (remoteproxy.ChatMessage, bool) {
	var dir string
	switch m.FromKind {
	case "user":
		dir = "in"
	case "agent":
		dir = "out"
	default:
		return remoteproxy.ChatMessage{}, false
	}
	if m.ID == "" || m.Time.IsZero() {
		return remoteproxy.ChatMessage{}, false
	}
	out := remoteproxy.ChatMessage{ID: m.ID, Dir: dir, Text: m.Text, Time: m.Time, Imported: m.Imported}
	if dir == "in" && !m.Imported {
		for _, st := range m.States {
			switch st {
			case "pending", "queued":
				out.Delivery = "pending"
			case "delivered":
				out.Delivery = "ok"
			default:
				out.Delivery = "failed"
			}
		}
	}
	return out, true
}

func (c *chatClient) Send(ctx context.Context, login, agent, key, text string) (remoteproxy.ChatMessage, bool, error) {
	room, err := c.dmRoom(ctx, login, login, agent)
	if err != nil {
		return remoteproxy.ChatMessage{}, false, err
	}
	var ans broker.ChatSendResponse
	status, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatSend,
		broker.ChatSendRequest{Login: login, Room: room, Text: text, Key: key}, chatSmallMax, &ans, http.StatusCreated, http.StatusOK)
	if err != nil {
		return remoteproxy.ChatMessage{}, false, err
	}
	pm, ok := pageMessage(ans.Message)
	if !ok || pm.Dir != "in" || !ans.Message.Mine {
		return remoteproxy.ChatMessage{}, false, errors.New("broker chat: the send answer is not the person's message")
	}
	return pm, status == http.StatusCreated, nil
}

func (c *chatClient) History(ctx context.Context, reader, login, agent, before string, limit int) (remoteproxy.ChatPage, error) {
	room, err := c.dmRoom(ctx, reader, login, agent)
	if err != nil {
		return remoteproxy.ChatPage{}, err
	}
	page := remoteproxy.ChatPage{Messages: []remoteproxy.ChatMessage{}}
	if before != "" {
		return page, nil
	}
	q := url.Values{"login": {reader}, "room": {room}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(min(limit, 200)))
	}
	var ans broker.ChatHistoryResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatHistory+"?"+q.Encode(), nil, chatAnswerMax, &ans, http.StatusOK); err != nil {
		return remoteproxy.ChatPage{}, err
	}
	page.More = ans.More
	for _, m := range ans.Messages {
		if pm, ok := pageMessage(m); ok {
			page.Messages = append(page.Messages, pm)
		}
	}
	return page, nil
}

func (c *chatClient) MarkRead(ctx context.Context, login, agent, id string) error {
	room, err := c.dmRoom(ctx, login, login, agent)
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, broker.PathOperatorChatRead,
		broker.ChatReadRequest{Login: login, Room: room, ID: id}, 0, nil, http.StatusNoContent, http.StatusOK)
	return err
}

// Summary answers for every room of two login is a member of.
func (c *chatClient) Summary(ctx context.Context, login string) (map[string]remoteproxy.ChatAgentSummary, error) {
	list, err := c.rooms(ctx, login)
	if err != nil {
		return nil, err
	}
	out := map[string]remoteproxy.ChatAgentSummary{}
	for _, r := range list {
		agent := dmAgent(r)
		if r.Kind != "dm" || !r.CanPost || agent == "" {
			continue
		}
		sum := remoteproxy.ChatAgentSummary{Unread: max(r.Unread, 0)}
		if l := r.Last; l != nil && l.FromKind == "agent" && l.ID != "" && !l.Time.IsZero() {
			sum.LastOther, sum.LastID = l.Time, l.ID
		}
		out[agent] = sum
	}
	return out, nil
}

// Events holds the broker's ndjson stream. Each line is one event or a
// ping; a line of another kind, one that does not decode, or one for a room
// this client cannot name is skipped. A silent stream (no ping within the
// idle time) is ended.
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
		case remoteproxy.ChatEventMessage, remoteproxy.ChatEventDelivery, remoteproxy.ChatEventRead:
		default:
			continue // a ping, or a kind this proxy does not know
		}
		c.mu.Lock()
		chat, ok := c.chats[ev.Room]
		c.mu.Unlock()
		if !ok {
			continue
		}
		each(remoteproxy.ChatEvent{Kind: ev.Kind, Login: chat[0], Agent: chat[1], ID: ev.ID,
			FromAgent: strings.HasPrefix(ev.From, "agent:")})
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("broker chat events: %w", err)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("broker chat events: %w", ctx.Err())
	}
	return io.EOF
}
