package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// The remote proxy's room and start backends: the broker's page room
// routes and its spawn and list routes on the 0600 operator socket. Each
// call carries the login the proxy verified; the broker checks its tier.
// Answers are decoded as the broker's types (snake_case) and copied into
// the proxy's (camelCase, the page's), listed fields only, and a refusal keeps its status, its reason word and, for a
// confirm, the broker's question.

// roomAdminClient talks to the operator socket.
type roomAdminClient struct {
	client *http.Client
	base   string
}

// remoteAdmin is nil when the state directory is inside the tree: the
// broker then binds no operator socket.
func remoteAdmin(app *config.App, st state.State) *roomAdminClient {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return &roomAdminClient{client: udsClient(st.OperatorSock()), base: udsURL}
}

func remoteRoomAdmin(c *roomAdminClient) remoteproxy.RoomAdmin {
	if c == nil {
		return nil
	}
	return c
}

func remoteSpawner(app *config.App, c *roomAdminClient) remoteproxy.Spawner {
	if c == nil || len(app.Templates) == 0 {
		return nil
	}
	return c
}

func (c *roomAdminClient) do(ctx context.Context, method, path string, in, out any, ok int) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, chatSmallMax+1))
	if err != nil {
		return fmt.Errorf("broker: %w", err)
	}
	if len(raw) > chatSmallMax {
		return errors.New("broker: the answer is too large")
	}
	// 202: a change written on the instance that the chat server has yet
	// to take (the room says pending); it stands, as ok does.
	if resp.StatusCode != ok && !(resp.StatusCode == http.StatusAccepted && ok >= 200 && ok < 300) {
		ae := &remoteproxy.AdminError{Status: resp.StatusCode, Word: resp.Header.Get(broker.ReasonHeader)}
		if ae.Word == broker.ReasonRoomConfirm {
			var rf broker.ChatRefusal
			if json.Unmarshal(raw, &rf) == nil {
				ae.Confirm, ae.Token = rf.Note, rf.Token
			}
		}
		return ae
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func pageCandidates(in []broker.RoomCandidate) []remoteproxy.RoomCandidate {
	out := make([]remoteproxy.RoomCandidate, 0, len(in))
	for _, x := range in {
		out = append(out, remoteproxy.RoomCandidate{Kind: x.Kind, Name: x.Name, Label: x.Label, Role: x.Role, Handle: x.Handle, Tier: x.Tier, Login: x.Login})
	}
	return out
}

// adminRoom is the broker's room as the page's AdminRoom. An agent of
// another instance keeps its instance's id and its name made safe to show
// (foreignMember).
//
// The fields pass the same checks as the room list's (pageRoom): a name,
// source, handle or tier the page could not show is left out, and a
// member that is neither is dropped.
func adminRoom(r broker.ChatRoom) remoteproxy.AdminRoom {
	out := remoteproxy.AdminRoom{ID: r.ID, Shared: r.Shared, CanPost: r.CanPost, CanChange: r.CanChange,
		Contacts: r.Contacts, Members: make([]remoteproxy.AdminMember, 0, len(r.Members)), Pending: r.Pending}
	if roomName.MatchString(r.Name) {
		out.Name = r.Name
	}
	switch r.Source {
	case "config", "page", "hub", "retired":
		out.Source = r.Source
	}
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
				out.Members = append(out.Members, remoteproxy.AdminMember{Kind: "agent", Name: m.Name, Instance: inst, InstanceName: name})
			}
		case m.Kind == "agent" && pageName.MatchString(m.Name):
			out.Members = append(out.Members, remoteproxy.AdminMember{Kind: "agent", Name: m.Name})
		case m.Kind == "user":
			am := remoteproxy.AdminMember{Kind: "user"}
			if ids.ValidLogin(m.Login) {
				am.Login = m.Login
			}
			if pageName.MatchString(m.Handle) {
				am.Handle = m.Handle
			}
			switch m.Tier {
			case config.TierOperator, config.TierContact:
				am.Tier = m.Tier
			}
			out.Members = append(out.Members, am)
		}
	}
	return out
}

// foreignMember is an agent of another instance as a page may show it: its
// instance's id, and the name that instance gives itself when it is text
// the page can show ("" else); false for a member that is not an agent
// with an agent's name and an instance id.
func foreignMember(m broker.ChatMember) (inst, name string, ok bool) {
	if m.Kind != "agent" || !pageName.MatchString(m.Name) || !ids.ValidInstance(m.Instance) {
		return "", "", false
	}
	if pageInstance.MatchString(m.InstanceName) {
		name = m.InstanceName
	}
	return m.Instance, name, true
}

func (c *roomAdminClient) Candidates(ctx context.Context, login string) (remoteproxy.RoomCandidates, error) {
	var in broker.RoomCandidatesResponse
	err := c.do(ctx, http.MethodGet, broker.PathOperatorRoomsCands+"?login="+url.QueryEscape(login), nil, &in, http.StatusOK)
	return remoteproxy.RoomCandidates{Agents: pageCandidates(in.Agents), People: pageCandidates(in.People)}, err
}

func (c *roomAdminClient) Create(ctx context.Context, login string, req remoteproxy.RoomCreate) (remoteproxy.AdminRoom, error) {
	var in broker.ChatRoom
	breq := broker.RoomCreateRequest{Login: login, Name: req.Name, Agents: req.Agents, People: req.People, Token: req.Token}
	for _, s := range req.Shared {
		breq.Shared = append(breq.Shared, broker.RoomInstance{Instance: s.Instance, Agents: s.Agents})
	}
	err := c.do(ctx, http.MethodPost, broker.PathOperatorRoomsCreate, breq, &in, http.StatusCreated)
	return adminRoom(in), err
}

func (c *roomAdminClient) Member(ctx context.Context, login, room string, add bool, req remoteproxy.RoomMember) (remoteproxy.AdminRoom, error) {
	path := broker.PathOperatorRoomsRemove
	if add {
		path = broker.PathOperatorRoomsAdd
	}
	var in broker.ChatRoom
	err := c.do(ctx, http.MethodPost, path, broker.RoomMemberRequest{Login: login, Room: room, Agent: req.Agent, Person: req.Person,
		Instance: req.Instance, Agents: req.Agents, Token: req.Token}, &in, http.StatusOK)
	return adminRoom(in), err
}

// Instances is the broker's list of the central server's other instances,
// listed fields only, each checked again: an instance id, a name the page
// can show (else none), a fingerprint of 32 hex digits, agents by name and state.
func (c *roomAdminClient) Instances(ctx context.Context, login string) (remoteproxy.RoomInstances, error) {
	var in broker.RoomInstancesResponse
	err := c.do(ctx, http.MethodGet, broker.PathOperatorRoomsInstances+"?login="+url.QueryEscape(login), nil, &in, http.StatusOK)
	out := remoteproxy.RoomInstances{Instances: []remoteproxy.RoomInstanceInfo{}}
	for _, x := range in.Instances {
		if !ids.ValidInstance(x.ID) || !hexFingerprint.MatchString(x.Fingerprint) || len(out.Instances) >= maxRoomList {
			continue
		}
		ri := remoteproxy.RoomInstanceInfo{ID: x.ID, Fingerprint: x.Fingerprint, Pinned: x.Pinned, OfferedAt: x.OfferedAt, Fresh: x.Fresh}
		if pageInstance.MatchString(x.Name) {
			ri.Name = x.Name
		}
		for _, a := range x.Offered {
			if pageName.MatchString(a.Name) && chatserver.ValidAgentState(a.State) && len(ri.Offered) < chatserver.MaxOfferAgents {
				ri.Offered = append(ri.Offered, remoteproxy.OfferedAgent{Name: a.Name, Label: termsafe.Sanitize(a.Label), State: a.State})
			}
		}
		out.Instances = append(out.Instances, ri)
	}
	return out, err
}

// hexFingerprint is a key's fingerprint as the broker answers it.
var hexFingerprint = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (c *roomAdminClient) Delete(ctx context.Context, login, room string, force bool) error {
	return c.do(ctx, http.MethodPost, broker.PathOperatorRoomsDelete, broker.RoomDeleteRequest{Login: login, Room: room, Force: force}, nil, http.StatusNoContent)
}

func (c *roomAdminClient) Rename(ctx context.Context, login, room, name string) (remoteproxy.AdminRoom, error) {
	var in broker.ChatRoom
	err := c.do(ctx, http.MethodPost, broker.PathOperatorRoomsRename, broker.RoomRenameRequest{Login: login, Room: room, Name: name}, &in, http.StatusOK)
	return adminRoom(in), err
}

func (c *roomAdminClient) Clear(ctx context.Context, login, room string) (bool, error) {
	var in broker.RoomClearResponse
	err := c.do(ctx, http.MethodPost, broker.PathOperatorRoomsClear, broker.RoomClearRequest{Login: login, Room: room}, &in, http.StatusOK)
	return in.Pending, err
}

func (c *roomAdminClient) Templates(ctx context.Context, login string) ([]remoteproxy.TemplateInfo, error) {
	var resp broker.AgentListResponse
	err := c.do(ctx, http.MethodGet, broker.PathOperatorAgentList+"?registry=1&login="+url.QueryEscape(login), nil, &resp, http.StatusOK)
	out := make([]remoteproxy.TemplateInfo, 0, len(resp.Templates))
	for _, t := range resp.Templates {
		ti := remoteproxy.TemplateInfo{Name: t.Name, MaxInstances: t.MaxInstances, Instances: t.Instances, MaxRunning: t.MaxRunning,
			Running: t.Running, MemoryDefault: t.MemoryDefault}
		for _, m := range t.MemorySizes {
			ti.MemorySizes = append(ti.MemorySizes, remoteproxy.TemplateMemory{Name: m.Name, Bytes: m.Bytes})
		}
		out = append(out, ti)
	}
	return out, err
}

func (c *roomAdminClient) Spawn(ctx context.Context, login string, req remoteproxy.SpawnBody) (remoteproxy.SpawnResult, error) {
	// No login would be the host's own spawn, with no tier check.
	if login == "" {
		return remoteproxy.SpawnResult{}, &remoteproxy.AdminError{Status: http.StatusForbidden, Word: "not-allowed"}
	}
	var in broker.SpawnResponse
	err := c.do(ctx, http.MethodPost, broker.PathOperatorAgentSpawn, broker.SpawnRequest{Login: login, Template: req.Template,
		Task: req.Task, Label: req.Label, Memory: req.Memory}, &in, http.StatusOK)
	return remoteproxy.SpawnResult{Name: in.Name, Template: in.Template, Label: in.Label, Phase: in.Phase, Memory: in.Memory}, err
}
