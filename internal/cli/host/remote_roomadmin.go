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

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
)

// The remote proxy's room and start backends: the broker's page room
// routes and its spawn and list routes on the 0600 operator socket. Each
// call carries the login the proxy verified; the broker checks its tier.
// Answers are decoded into the proxy's types, which keep listed fields
// only, and a refusal keeps its status, its reason word and, for a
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
	if resp.StatusCode != ok {
		ae := &remoteproxy.AdminError{Status: resp.StatusCode, Word: resp.Header.Get(broker.ReasonHeader)}
		if ae.Word == broker.ReasonRoomConfirm {
			var rf broker.ChatRefusal
			if json.Unmarshal(raw, &rf) == nil {
				ae.Confirm, ae.Token = rf.Note, rf.Token
			}
		}
		return ae
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (c *roomAdminClient) Candidates(ctx context.Context, login string) (remoteproxy.RoomCandidates, error) {
	var out remoteproxy.RoomCandidates
	err := c.do(ctx, http.MethodGet, broker.PathOperatorRoomsCands+"?login="+url.QueryEscape(login), nil, &out, http.StatusOK)
	return out, err
}

func (c *roomAdminClient) Create(ctx context.Context, login string, req remoteproxy.RoomCreate) (remoteproxy.AdminRoom, error) {
	var out remoteproxy.AdminRoom
	err := c.do(ctx, http.MethodPost, broker.PathOperatorRoomsCreate, broker.RoomCreateRequest{Login: login, Name: req.Name,
		Agents: req.Agents, People: req.People, Token: req.Token}, &out, http.StatusCreated)
	return out, err
}

func (c *roomAdminClient) Member(ctx context.Context, login, room string, add bool, req remoteproxy.RoomMember) (remoteproxy.AdminRoom, error) {
	path := broker.PathOperatorRoomsRemove
	if add {
		path = broker.PathOperatorRoomsAdd
	}
	var out remoteproxy.AdminRoom
	err := c.do(ctx, http.MethodPost, path, broker.RoomMemberRequest{Login: login, Room: room, Agent: req.Agent, Person: req.Person,
		Token: req.Token}, &out, http.StatusOK)
	return out, err
}

func (c *roomAdminClient) Delete(ctx context.Context, login, room string) error {
	return c.do(ctx, http.MethodPost, broker.PathOperatorRoomsDelete, broker.RoomDeleteRequest{Login: login, Room: room}, nil, http.StatusNoContent)
}

func (c *roomAdminClient) Templates(ctx context.Context, login string) ([]remoteproxy.TemplateInfo, error) {
	var resp struct {
		Templates []remoteproxy.TemplateInfo `json:"templates"`
	}
	err := c.do(ctx, http.MethodGet, broker.PathOperatorAgentList+"?registry=1&login="+url.QueryEscape(login), nil, &resp, http.StatusOK)
	return resp.Templates, err
}

func (c *roomAdminClient) Spawn(ctx context.Context, login string, req remoteproxy.SpawnBody) (remoteproxy.SpawnResult, error) {
	var out remoteproxy.SpawnResult
	// No login would be the host's own spawn, with no tier check.
	if login == "" {
		return out, &remoteproxy.AdminError{Status: http.StatusForbidden, Word: "not-allowed"}
	}
	err := c.do(ctx, http.MethodPost, broker.PathOperatorAgentSpawn, broker.SpawnRequest{Login: login, Template: req.Template,
		Task: req.Task, Label: req.Label, Memory: req.Memory}, &out, http.StatusOK)
	return out, err
}
