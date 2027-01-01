package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// hookStdinCap bounds what a status hook reads of Claude Code's hook input.
const hookStdinCap = 64 << 10

// hookTimeout bounds a status hook's whole post to the gateway.
const hookTimeout = 2 * time.Second

// errHookSkipped is Hook's answer when it posts nothing on purpose.
var errHookSkipped = errors.New("hook: nothing to report")

// Hook is lever's status hook (`lever-agent hook <event>`, written by
// WriteManagedSettings): it posts {"event": event} to the gateway's
// PathAgentStatus, which adds this agent's certificate. pane is $TMUX_PANE.
//
// Outside a tmux pane (a `claude -p` by hand or through podman exec) it posts
// nothing, as the claude-ready hook writes nothing. For session_start it
// reads at most hookStdinCap of the hook input and uses only its source: a
// session start after a compaction posts nothing. The post has a 2 s bound.
//
// The error is for tests only. The caller always exits 0 and prints nothing:
// Claude Code adds a SessionStart or UserPromptSubmit hook's output to the
// conversation, and a failing hook must never block a turn.
func Hook(ctx context.Context, event string, stdin io.Reader, pane, gatewayURL string) error {
	if pane == "" || !validPaneID(pane) {
		return errHookSkipped
	}
	if !slices.Contains(wire.StatusEvents, event) {
		return errHookSkipped
	}
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()
	if event == wire.StatusEventSessionStart && stdin != nil && hookSource(ctx, stdin) == "compact" {
		return errHookSkipped
	}
	body, _ := json.Marshal(wire.StatusReport{Event: event})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gatewayURL+wire.PathAgentStatus, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// No proxy from the environment: the gateway is on loopback.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: hookTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return errors.New("hook: " + resp.Status)
	}
	return nil
}

// hookSource is the hook input's source, "" when the input cannot be read
// within ctx, is over hookStdinCap, or is not the JSON Claude Code sends.
func hookSource(ctx context.Context, stdin io.Reader) string {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(stdin, hookStdinCap+1))
		ch <- result{b, err}
	}()
	var res result
	select {
	case res = <-ch:
	case <-ctx.Done():
		return ""
	}
	if res.err != nil || len(res.b) > hookStdinCap {
		return ""
	}
	var in struct {
		Source string `json:"source"`
	}
	if json.Unmarshal(res.b, &in) != nil {
		return ""
	}
	return in.Source
}
