package scion

import (
	"bytes"
	"context"
	"encoding/json"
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

// messageModeSupported reports whether the installed scion accepts start
// --message-mode. Asked of the binary, uncached, as RolesSupported.
func (c *Client) messageModeSupported(ctx context.Context) (bool, error) {
	out, err := c.run(ctx, "", "start", "--help")
	if err != nil {
		return false, err
	}
	return strings.Contains(out, "--message-mode"), nil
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
// in size, and text matches such as IsBrokerUnavailable run on the error.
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

func (c *Client) Start(ctx context.Context, o agentrt.StartOpts) error {
	// Backstop for every caller, before any scion call.
	if err := agentrt.CheckTask(o.Task); err != nil {
		return err
	}
	if err := agentrt.CheckInstructions(o.Instructions); err != nil {
		return err
	}
	// Pin the agent role whenever the installed scion understands roles. An
	// older scion rejects --role, while a newer one defaults to full, so not
	// passing it there hands every agent create/lifecycle/secret-read
	// authority. Omitting it on a scion without roles widens nothing.
	supported, err := c.RolesSupported(ctx)
	role := ""
	switch {
	case err != nil:
		// Fail closed: guessing risks silently granting full authority.
		return fmt.Errorf("determining scion agent-role support: %w", err)
	case supported:
		role = EffectiveAgentRole(c.agentRole)
	case c.agentRole != "":
		return fmt.Errorf("scion.agent_role is %q but this scion has no --role flag "+
			"(it predates scion#1089); remove the setting or move to a newer pin", c.agentRole)
	}
	if o.MessageMode != "" {
		ok, err := c.messageModeSupported(ctx)
		if err != nil {
			return fmt.Errorf("determining scion message-mode support: %w", err)
		}
		if !ok {
			return fmt.Errorf("the agent needs scion message mode %q but this scion has no start --message-mode flag; move to a newer pin", o.MessageMode)
		}
	}
	args := startArgs(o, role)
	if !hasInlineConfig(o) {
		_, runErr := c.run(ctx, "", args...)
		return runErr
	}
	// JSON, not YAML: scion picks the JSON parser on a leading brace, and
	// json.Marshal escapes anything a manual can contain. Inline content, not
	// a file:// URI, so nothing depends on scion's working directory.
	body, err := json.Marshal(inlineAgentConfig{AgentInstructions: o.Instructions, Volumes: o.Volumes, Env: o.Env, Resources: resourceSpecOf(o.Resources)})
	if err != nil {
		return fmt.Errorf("encoding inline agent config: %w", err)
	}
	_, runErr := c.runStdin(ctx, bytes.NewReader(body), args...)
	return runErr
}

// startArgs builds the scion start argv for o; role "" omits --role.
//
// Every flag comes first and both positionals (worker name, then task) sit
// behind --: both are chosen by an untrusted caller, and scion parses
// interspersed flags, so a task like --config=<path> would author the
// worker's inline config (volumes, env, services). CheckTask is the second
// layer.
func startArgs(o agentrt.StartOpts, role string) []string {
	harness := o.Harness
	if harness == "" {
		harness = "claude"
	}
	args := projectFlag(o.Project)
	args = append(args, "start", "--harness", harness)
	if o.APIKey {
		// See StartOpts.APIKey.
		args = append(args, "--harness-auth", "api-key")
	} else {
		args = append(args, "--harness-auth", "oauth-token")
	}
	if role != "" {
		args = append(args, "--role", role)
	}
	if o.MessageMode != "" {
		args = append(args, "--message-mode", o.MessageMode)
	}
	if o.Image != "" {
		args = append(args, "--image", o.Image)
	}
	if o.Model != "" {
		// An empty --model would replace scion's default with an invalid value.
		args = append(args, "--model", o.Model)
	}
	if o.WorkspaceSubdir != "" {
		// Same flag as Workspace: scion branches on filepath.IsAbs.
		args = append(args, "--workspace", o.WorkspaceSubdir)
	} else if o.Workspace != "" {
		args = append(args, "--workspace", o.Workspace)
	}
	if hasInlineConfig(o) {
		args = append(args, "--config", "-")
	}
	return append(args, nonInteractive, "--", o.Worker, o.Task)
}

func hasInlineConfig(o agentrt.StartOpts) bool {
	return o.Instructions != "" || len(o.Volumes) > 0 || len(o.Env) > 0 || o.Resources != (agentrt.Resources{})
}

type resourceSpec struct {
	Limits resourceList `json:"limits"`
}

type resourceList struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

func resourceSpecOf(r agentrt.Resources) *resourceSpec {
	if r == (agentrt.Resources{}) {
		return nil
	}
	return &resourceSpec{Limits: resourceList{CPU: r.CPU, Memory: r.Memory}}
}

// inlineAgentConfig is the subset of scion's inline agent config lever sends.
// Any other field would silently override the template chain. Every field is
// omitempty: scion reads a present empty agent_instructions as
// inline-provided and would skip the template's instructions.
type inlineAgentConfig struct {
	AgentInstructions string                `json:"agent_instructions,omitempty"`
	Volumes           []agentrt.VolumeMount `json:"volumes,omitempty"`
	Env               map[string]string     `json:"env,omitempty"`
	Resources         *resourceSpec         `json:"resources,omitempty"`
}

func (c *Client) Resume(ctx context.Context, worker, project string) error {
	_, err := c.runResume(ctx, agentVerb("resume", worker, project)...)
	return err
}

// runResume runs a scion resume verb and returns its stdout. A failure the
// hub answered with a phase refusal (IsResumeTransitional) is told from
// scion's own error line alone, the last thing it writes on stderr, never
// from the warnings before it.
func (c *Client) runResume(ctx context.Context, args ...string) (string, error) {
	res, err := c.r.RunIn(ctx, "", c.env(), c.bin, args...)
	if err != nil {
		err = runErr(args, c.filterOutput(res.Stdout)+c.filterOutput(res.Stderr), err)
		if resumeRefusedForPhase(res.Stderr) {
			return "", markedErr{err, ErrResumeTransitional}
		}
		return "", err
	}
	c.filterOutput(res.Stderr) // logged, never matched
	return res.Stdout, nil
}

// markedErr is err, also matching mark under errors.Is, with err's text.
type markedErr struct{ err, mark error }

func (e markedErr) Error() string   { return e.err.Error() }
func (e markedErr) Unwrap() []error { return []error{e.err, e.mark} }

// ResumeTask resumes a stopped worker in a fresh session that runs task, and
// the hub stores task as the record's task for later fresh starts. On a
// suspended record the hub would instead add task to the continued session,
// so the caller must have seen the record stopped and hold off every other
// lifecycle change until this returns.
//
// Both positionals sit behind --, as in startArgs: scion parses interspersed
// flags.
func (c *Client) ResumeTask(ctx context.Context, worker, project, task string) error {
	if task == "" {
		return errors.New("scion resume: empty task (use Resume)")
	}
	if err := agentrt.CheckTask(task); err != nil {
		return err
	}
	// --json: in text mode the CLI writes its answer and the hub's warnings
	// on stderr, beside warnings lever does not write.
	args := append([]string{"resume", "--json"}, projectFlag(project)...)
	out, err := c.runResume(ctx, append(args, nonInteractive, "--", worker, task)...)
	if err != nil {
		return err
	}
	notApplied, err := taskNotApplied(out)
	if err != nil {
		return fmt.Errorf("scion resume %s: %w", worker, err)
	}
	if notApplied {
		return fmt.Errorf("scion resume %s: %w", worker, agentrt.ErrTaskNotApplied)
	}
	return nil
}

// resumeAnswer is the part of scion's --json answer to a resume that lever
// reads.
type resumeAnswer struct {
	Status   string   `json:"status"`
	Warnings []string `json:"warnings"`
	Details  struct {
		AlreadyRunning bool `json:"alreadyRunning"`
	} `json:"details"`
}

// taskNotApplied reads scion's --json answer to a resume with a task: the
// CLI's already-running flag, or the hub's warning, whole, in case a later
// scion drops the flag. An answer it cannot read is an error: the task may
// or may not have been applied.
func taskNotApplied(stdout string) (bool, error) {
	if strings.TrimSpace(stdout) == "" {
		return false, errors.New("scion gave no answer, so lever cannot tell whether the task was applied")
	}
	var a resumeAnswer
	if err := parseJSON(stdout, &a); err != nil || a.Status != "success" {
		return false, fmt.Errorf("lever cannot read scion's answer, so it cannot tell whether the task was applied (status %s, %v)", agentrt.BoundedQuote(a.Status), err)
	}
	if a.Details.AlreadyRunning {
		return true, nil
	}
	for _, w := range a.Warnings {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(w)), "agent is already running; task was not applied") {
			return true, nil
		}
	}
	return false, nil
}

// agentVerb is the argv of a scion verb on one agent, with extra flags.
func agentVerb(verb, agent, project string, flags ...string) []string {
	args := append([]string{verb, agent}, flags...)
	args = append(args, projectFlag(project)...)
	return append(args, nonInteractive)
}

// ResumeForce is Resume with scion's --force (scion >= 68507153), the only
// verb that recovers a record from phase "error"; it refuses phase
// "running".
func (c *Client) ResumeForce(ctx context.Context, worker, project string) error {
	_, err := c.runResume(ctx, agentVerb("resume", worker, project, "--force")...)
	return err
}

func (c *Client) Stop(ctx context.Context, worker, project string) error {
	_, err := c.run(ctx, "", agentVerb("stop", worker, project)...)
	return err
}
func (c *Client) Suspend(ctx context.Context, worker, project string) error {
	_, err := c.run(ctx, "", agentVerb("suspend", worker, project)...)
	return err
}

// ResetAuth gives a running agent a new hub token without a restart (scion
// reset-auth). The hub mints it from the agent's stored role and scopes, so
// no user or controller authority moves into the container. It is the one
// recovery for an expired agent token, which cannot refresh itself.
func (c *Client) ResetAuth(ctx context.Context, agent, project string) error {
	_, err := c.run(ctx, "", agentVerb("reset-auth", agent, project)...)
	return err
}

// AttachArgv returns the in-jail argv to attach interactively. The caller
// execs it to hand over the TTY, bypassing env().
//
// It pins the endpoint with an env SCION_HUB_ENDPOINT= prefix, or scion would
// fall back to the endpoint persisted in the jail's project config, which can
// name another port (a link made against a throwaway hub). It must not embed the
// controller PAT: the argv lands on a host command line readable via ps. The
// caller stages the token in the guest instead (jail.StageHubToken).
func (c *Client) AttachArgv(worker, project string) []string {
	argv := append([]string{c.bin, "attach", worker}, projectFlag(project)...)
	if c.hubEndpoint != "" {
		argv = append([]string{"env", "SCION_HUB_ENDPOINT=" + c.hubEndpoint}, argv...)
	}
	return argv
}

// HubToken is the controller PAT this client authenticates with ("" when none
// is set), for the attach path, which cannot use env().
func (c *Client) HubToken() string { return c.currentHubToken() }
