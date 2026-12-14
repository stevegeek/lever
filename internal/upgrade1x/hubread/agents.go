package hubread

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Agent is one agent record of the hub: its id, its name and its phase.
// Phase is agent-reported text: label it before use, never echo it.
type Agent struct {
	ID    string `json:"id"`
	Slug  string `json:"slug"`
	Phase string `json:"phase"`
}

const (
	// agentPageLimit keeps a page well under maxAgentPage: a record
	// carries its task text, which has no size limit on the hub.
	agentPageLimit = 50
	maxAgentPage   = 8 << 20
	// agentPageCap bounds the cursor loop: a truncated list would read a
	// missing agent as none.
	agentPageCap = 20
)

// ListAgents lists the agent records of the hub project projectID with the
// controller token, through hub's dial: never by a project resolved
// through the tree, which the manager can write.
func ListAgents(ctx context.Context, hub Hub, token, projectID string) ([]Agent, error) {
	if projectID == "" {
		return nil, errors.New("no hub project id is recorded (hub-identity.json)")
	}
	if token == "" {
		return nil, errors.New("no controller token (controller.pat)")
	}
	client := &http.Client{Timeout: 45 * time.Second, CheckRedirect: noRedirect}
	if hub.DialContext != nil {
		client.Transport = jailTransport(hub.DialContext)
	}
	var out []Agent
	cursor := ""
	for range agentPageCap {
		q := url.Values{"limit": {fmt.Sprint(agentPageLimit)}, "projectId": {projectID}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		u := hub.Target.JoinPath("/api/v1/agents")
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("listing the hub's agents: %w", err)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxAgentPage+1))
		resp.Body.Close()
		switch {
		case err != nil:
			return nil, fmt.Errorf("listing the hub's agents: %w", err)
		case len(body) > maxAgentPage:
			return nil, errors.New("listing the hub's agents: a page is too large")
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("listing the hub's agents: HTTP %d", resp.StatusCode)
		}
		// The key is required: a hub that renamed it would read as no
		// agents at all.
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, fmt.Errorf("listing the hub's agents: %w", err)
		}
		field, ok := raw["agents"]
		if !ok {
			return nil, errors.New(`listing the hub's agents: the answer has no "agents" field`)
		}
		var page []Agent
		if err := json.Unmarshal(field, &page); err != nil {
			return nil, fmt.Errorf("listing the hub's agents: %w", err)
		}
		out = append(out, page...)
		next := ""
		if rc, ok := raw["nextCursor"]; ok {
			if err := json.Unmarshal(rc, &next); err != nil {
				return nil, fmt.Errorf("listing the hub's agents: %w", err)
			}
		}
		if next == "" {
			return out, nil
		}
		cursor = next
	}
	return nil, fmt.Errorf("the hub still had more agents after %d pages; refusing a truncated list", agentPageCap)
}
