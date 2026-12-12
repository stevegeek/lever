package scion

import (
	"context"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
)

// Message sends one message through scion message.
//
// Flags go first and both agent-controlled positionals sit behind --: cobra
// parses interspersed flags, so a body of exactly -b would become the
// broadcast flag and fan the send out to every agent, defeating the broker's
// per-recipient deny.
func (c *Client) Message(ctx context.Context, o agentrt.MsgOpts) error {
	args := []string{"message"}
	if o.Interrupt {
		args = append(args, "--interrupt")
	}
	args = append(args, projectFlag(o.Project)...)
	args = append(args, nonInteractive, "--", o.To, o.Body)
	// runValue: the CLI prints its confirmation on stdout, and stderr
	// carries warnings lever does not write.
	out, err := c.runValue(ctx, "", args...)
	if err != nil {
		return err
	}
	if heldSend(out) {
		return fmt.Errorf("scion message %s: %w", o.To, agentrt.ErrMessageHeld)
	}
	return nil
}

// heldSend matches the CLI's fixed confirmation of a held send at the start
// of a line, where the message body never appears.
func heldSend(out string) bool {
	for line := range strings.Lines(out) {
		if strings.HasPrefix(strings.TrimSpace(line), "Message accepted; it is held and will be delivered when the agent is ready") {
			return true
		}
	}
	return false
}

// Inbox reads the caller's event inbox via scion notifications, which exists
// in agent CLI mode where messages does not. unread=false adds --all. project
// scopes to a worker ("" is the caller's own inbox). Listing is a read: a user
// token needs inbox:read on a hub that has that scope, and nothing more.
func (c *Client) Inbox(ctx context.Context, unread bool, project string) ([]agentrt.Event, error) {
	args := []string{"notifications", "--json", nonInteractive}
	if !unread {
		args = append(args, "--all")
	}
	args = append(args, projectFlag(project)...)
	// runValue: stdout only, so stderr warnings cannot corrupt the JSON.
	out, err := c.runValue(ctx, "", args...)
	if err != nil {
		return nil, err
	}
	// scion wraps results in {"items":[...]}; tolerate a bare array too.
	var wrapped struct {
		Items []agentrt.Event `json:"items"`
	}
	if err := parseJSON(out, &wrapped); err == nil && wrapped.Items != nil {
		return wrapped.Items, nil
	}
	var arr []agentrt.Event
	if err := parseJSON(out, &arr); err != nil {
		return nil, err
	}
	return arr, nil
}
