package scion

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/proc"
)

// agentRoleBaseline is the role lever wants for every agent: heartbeat and
// self-token-refresh, with no agent create/lifecycle or secret scope. Worker
// dispatch runs host-side under the controller PAT, so nothing needs more.
const agentRoleBaseline = "baseline"

// EffectiveAgentRole is the role lever stamps on every agent it creates and
// the ceiling it asks the hub to enforce on the project: the configured
// scion.agent_role, else baseline. The stamp and the ceiling must not
// disagree.
func EffectiveAgentRole(configured string) string {
	if configured != "" {
		return configured
	}
	return agentRoleBaseline
}

// RolesSupported reports whether the installed scion accepts start --role.
// hubapi.VerifyAgentRole also needs it to judge an existing record's empty
// stored role.
//
// It asks the binary rather than the pin: too eager breaks scions without
// roles, too shy hands agents full authority on scions whose default role is
// full.
//
// The answer is deliberately not cached: scion.source and scion.binary are
// paths, so the artifact can change under a long-lived broker without a
// config change, and one stale "no --role" would disarm both the --role stamp
// and VerifyAgentRole silently. The probe is one local scion start --help.
func (c *Client) RolesSupported(ctx context.Context) (bool, error) {
	out, err := c.run(ctx, "", "start", "--help")
	if err != nil {
		return false, err
	}
	return strings.Contains(out, "--role"), nil
}

// List lists the agents in project. Empty stdout is an empty slice.
func (c *Client) List(ctx context.Context, project string) ([]agentrt.Agent, error) {
	args := append([]string{"list", "--format", "json"}, projectFlag(project)...)
	args = append(args, nonInteractive)
	// runValue: stderr warnings after the JSON would break the parse.
	out, err := c.runValue(ctx, "", args...)
	if err != nil {
		return nil, listErr(err)
	}
	var agents []agentrt.Agent
	if err := parseJSON(out, &agents); err != nil {
		return nil, err
	}
	return agents, nil
}

// listErr keeps none of the capped output: it is agent-written, up to the cap
// in size.
func listErr(err error) error {
	if errors.Is(err, proc.ErrOutputLimit) && !errors.Is(err, agentrt.ErrAgentListTooLarge) {
		return fmt.Errorf("%w (%w)", agentrt.ErrAgentListTooLarge, proc.ErrOutputLimit)
	}
	return err
}

// deleteAcceptedNotice is scion delete's line for that case
// (cmd/hub_delete_wait.go hubDeletePendingMessage).
const deleteAcceptedNotice = "delete accepted; cannot observe completion"

// Delete removes an agent's record entirely, with its containers and files. It
// fails with ErrDeleteUnconfirmed rather than report a delete nobody saw
// finish; a caller that must know re-lists either way.
func (c *Client) Delete(ctx context.Context, worker, project string) error {
	out, err := c.run(ctx, "", agentVerb("delete", worker, project)...)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, deleteAcceptedNotice) {
			return fmt.Errorf("scion delete %s: %w: %s", worker, agentrt.ErrDeleteUnconfirmed, boundSummary(strings.TrimSpace(line), 300))
		}
	}
	return nil
}

// agentVerb is the argv of a scion verb on one agent, with extra flags.
func agentVerb(verb, agent, project string, flags ...string) []string {
	args := append([]string{verb, agent}, flags...)
	args = append(args, projectFlag(project)...)
	return append(args, nonInteractive)
}

// Suspend suspends an agent. Only the migration of an agent off scion calls
// it.
func (c *Client) Suspend(ctx context.Context, worker, project string) error {
	_, err := c.run(ctx, "", agentVerb("suspend", worker, project)...)
	return err
}
