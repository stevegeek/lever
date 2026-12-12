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
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/msgstore"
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

// remoteImportLogins are the logins whose hub history is imported:
// operators, and contacts while agent messages are off (plan 2.6).
func remoteImportLogins(app *config.App) []string {
	var out []string
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierOperator || !app.AgentMessagesOn() {
			out = append(out, u.Login)
		}
	}
	return out
}

type chatClient struct {
	client *http.Client // no timeout: the events stream is long; each call has its context
	base   string
	idle   time.Duration // chatEventsIdle when zero (tests)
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

// pageMessage is a stored message as the page sees it, or false for one
// the page must not show: a sender that is neither a person nor an agent,
// or no id or time. Dir comes from the sender alone: the broker already
// keeps a room to its own two parties.
func pageMessage(m msgstore.Message) (remoteproxy.ChatMessage, bool) {
	var dir string
	switch {
	case strings.HasPrefix(m.From, "user:"):
		dir = "in"
	case strings.HasPrefix(m.From, "agent:"):
		dir = "out"
	default:
		return remoteproxy.ChatMessage{}, false
	}
	if m.ID == "" || m.Time.IsZero() {
		return remoteproxy.ChatMessage{}, false
	}
	out := remoteproxy.ChatMessage{ID: m.ID, Dir: dir, Text: m.Text, Time: m.Time, Imported: m.Imported}
	switch m.Delivery {
	case msgstore.DeliveryPending, msgstore.DeliveryOK, msgstore.DeliveryFailed:
		if dir == "in" && !m.Imported {
			out.Delivery = m.Delivery
		}
	}
	return out, true
}

func (c *chatClient) Send(ctx context.Context, login, agent, key, text string) (remoteproxy.ChatMessage, bool, error) {
	var m msgstore.Message
	status, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatSend,
		broker.ChatSendRequest{Login: login, Agent: agent, Text: text, Key: key}, chatSmallMax, &m, http.StatusCreated, http.StatusOK)
	if err != nil {
		return remoteproxy.ChatMessage{}, false, err
	}
	pm, ok := pageMessage(m)
	if !ok || pm.Dir != "in" {
		return remoteproxy.ChatMessage{}, false, errors.New("broker chat: the send answer is not the person's message")
	}
	return pm, status == http.StatusCreated, nil
}

func (c *chatClient) History(ctx context.Context, reader, login, agent, before string, limit int) (remoteproxy.ChatPage, error) {
	q := url.Values{"reader": {reader}, "login": {login}, "agent": {agent}}
	if before != "" {
		q.Set("before", before)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var ans broker.ChatHistoryResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatHistory+"?"+q.Encode(), nil, chatAnswerMax, &ans, http.StatusOK); err != nil {
		return remoteproxy.ChatPage{}, err
	}
	page := remoteproxy.ChatPage{Messages: make([]remoteproxy.ChatMessage, 0, len(ans.Messages)), More: ans.More, Unread: ans.Unread}
	for _, m := range ans.Messages {
		if pm, ok := pageMessage(m); ok {
			page.Messages = append(page.Messages, pm)
		}
	}
	return page, nil
}

func (c *chatClient) MarkRead(ctx context.Context, login, agent, id string) error {
	_, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatRead,
		broker.ChatReadRequest{Login: login, Agent: agent, ID: id}, 0, nil, http.StatusNoContent, http.StatusOK)
	return err
}

func (c *chatClient) Summary(ctx context.Context, login string) (map[string]remoteproxy.ChatAgentSummary, error) {
	var ans broker.ChatSummaryResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatSummary+"?"+url.Values{"login": {login}}.Encode(),
		nil, chatSmallMax, &ans, http.StatusOK); err != nil {
		return nil, err
	}
	if ans.Agents == nil {
		return nil, errors.New("broker chat: the summary names no agents list")
	}
	out := make(map[string]remoteproxy.ChatAgentSummary, len(ans.Agents))
	for name, s := range ans.Agents {
		sum := remoteproxy.ChatAgentSummary{Unread: max(s.Unread, 0)}
		if s.LastOther != nil && s.LastOther.ID != "" && !s.LastOther.Time.IsZero() {
			sum.LastOther, sum.LastID = s.LastOther.Time, s.LastOther.ID
		}
		out[name] = sum
	}
	return out, nil
}

func (c *chatClient) Imported(ctx context.Context, login string) ([]string, error) {
	var ans broker.ChatImportedResponse
	if _, err := c.do(ctx, http.MethodGet, broker.PathOperatorChatImport+"?"+url.Values{"login": {login}}.Encode(),
		nil, chatSmallMax, &ans, http.StatusOK); err != nil {
		return nil, err
	}
	if ans.Agents == nil {
		return nil, errors.New("broker chat: the import answer names no agents list")
	}
	return ans.Agents, nil
}

// Import sends only each row's side, text and time: the broker gives every
// row its id and marks it imported.
func (c *chatClient) Import(ctx context.Context, login, agent string, msgs []remoteproxy.ChatMessage) error {
	req := broker.ChatImportRequest{Login: login, Agent: agent, Messages: make([]msgstore.Message, 0, len(msgs))}
	for _, m := range msgs {
		from := "agent"
		if m.Dir == "in" {
			from = "user"
		}
		req.Messages = append(req.Messages, msgstore.Message{From: from, Text: m.Text, Time: m.Time})
	}
	_, err := c.do(ctx, http.MethodPost, broker.PathOperatorChatImport, req, 0, nil, http.StatusOK)
	return err
}

// Events holds the broker's ndjson stream. Each line is one event or a
// ping; a line of another kind, or that does not decode, is skipped. A
// silent stream (no ping within the idle time) is ended.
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
		case remoteproxy.ChatEventMessage, remoteproxy.ChatEventDelivery, remoteproxy.ChatEventRead, remoteproxy.ChatEventImport:
		default:
			continue // a ping, or a kind this proxy does not know
		}
		if ev.Login == "" || ev.Agent == "" {
			continue
		}
		each(remoteproxy.ChatEvent{Kind: ev.Kind, Login: ev.Login, Agent: ev.Agent, ID: ev.ID,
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
