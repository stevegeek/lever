package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/termsafe"
)

// Tail: a bounded, read-only view of an agent's screen. The broker reads
// the pane of the agent's tmux window (the same capture the live panel
// uses), cleans it, and answers text only. The text is the agent's own and
// hostile: it is bounded in lines and bytes before anyone reads it, every
// escape sequence and control character is removed, and nothing here ever
// interprets it.

// PathOperatorAgentTail is `lever agent tail` and remote-verb `tail` on the
// operator socket.
const PathOperatorAgentTail = "/operator/agent/tail"

// Tail limits.
const (
	// TailDefaultLines is the rows read without --lines.
	TailDefaultLines = 40
	// TailMaxLines is the most rows one tail may ask for.
	TailMaxLines = 200
	// tailMaxBytes caps the answer's text: the last bytes that fit, from a
	// whole row.
	tailMaxBytes = 32 << 10
	// tailRateLimit is a remote caller's tails a minute.
	tailRateLimit = 30
	// tailBudget bounds one capture.
	tailBudget = 5 * time.Second
)

// TailRequest is the body of PathOperatorAgentTail.
type TailRequest struct {
	Name  string `json:"name"`
	Lines int    `json:"lines,omitempty"` // 0: TailDefaultLines
	By    string `json:"by,omitempty"`
}

// TailResponse answers a tail: the agent's last rows, cleaned.
type TailResponse struct {
	Name string `json:"name"`
	// Text is the rows, joined by newlines; at most tailMaxBytes.
	Text string `json:"text"`
	// Lines is how many rows Text holds.
	Lines int `json:"lines"`
	// Truncated says rows were dropped from the top to fit the byte cap.
	Truncated bool `json:"truncated,omitempty"`
}

// cleanPane makes captured pane text safe to relay: each row is sanitized
// (termsafe turns a newline into a replacement character, so rows are cut
// first), trailing blank rows are dropped, and at most lines rows and
// maxBytes bytes are kept, from the bottom. truncated says rows were lost.
func cleanPane(text string, lines, maxBytes int) (out string, n int, truncated bool) {
	rows := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := range rows {
		rows[i] = strings.TrimRight(termsafe.Sanitize(rows[i]), " \t")
	}
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	if len(rows) > lines {
		rows, truncated = rows[len(rows)-lines:], true
	}
	size, keep := 0, len(rows)
	for keep > 0 {
		add := len(rows[keep-1]) + 1
		if size+add > maxBytes {
			truncated = true
			break
		}
		size += add
		keep--
	}
	rows = rows[keep:]
	return strings.Join(rows, "\n"), len(rows), truncated
}

func (b *Broker) tailCheckRate() *rateWindow {
	b.tailRateOnce.Do(func() { b.tailRate = newRateWindow(tailRateLimit) })
	return b.tailRate
}

func (b *Broker) handleOperatorAgentTail(w http.ResponseWriter, r *http.Request) {
	var req TailRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.audit("agent", operatorActor, "deny", "tail: bad body")
		refuse(w, ReasonBadRequest, "bad request: "+firstLineOf(err.Error()), http.StatusBadRequest)
		return
	}
	if !b.checkBy(w, "tail", req.By) {
		return
	}
	actor := cmp.Or(req.By, operatorActor)
	verb := "tail " + boundedLogin(req.Name)
	lines := cmp.Or(req.Lines, TailDefaultLines)
	if lines < 1 || lines > TailMaxLines {
		b.audit("agent", actor, "deny", verb+": bad line count")
		refuse(w, ReasonBadRequest, fmt.Sprintf("bad request: lines must be 1 to %d", TailMaxLines), http.StatusBadRequest)
		return
	}
	if req.By != "" {
		if ok, wait := b.tailCheckRate().take(actor, time.Now()); !ok {
			b.audit("agent", actor, "deny", verb+": rate limited")
			refuse(w, ReasonRateLimited, fmt.Sprintf("rate limited: try again in %ds", int(wait.Seconds())+1), http.StatusTooManyRequests)
			return
		}
	}
	if req.By != "" {
		// A remote caller reads only the agents it spawned.
		rec, ok := b.workers.record(req.Name)
		if !ok || rec.State == AgentSpawning || rec.State == AgentDestroyed || rec.CreatedBy != req.By {
			b.audit("agent", actor, "deny", verb+": not a spawned agent of the caller's")
			refuse(w, ReasonNotSpawned, "no spawned agent "+boundedLogin(req.Name)+" of yours", http.StatusNotFound)
			return
		}
	} else if !IsAgentName(req.Name) || !b.paneAgent(req.Name) {
		b.audit("agent", actor, "deny", verb+": not an agent")
		refuse(w, ReasonNotSpawned, "no agent "+boundedLogin(req.Name), http.StatusNotFound)
		return
	}
	// A command run has no agent and no screen to read.
	if b.refuseCommandRun(w, actor, "tail", req.Name) {
		return
	}
	if b.capturePane == nil {
		refuse(w, ReasonRuntimeUnavailable, "the broker cannot read an agent's screen", http.StatusBadGateway)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), tailBudget)
	defer cancel()
	text, err := b.capturePane(ctx, req.Name, lines)
	if err != nil {
		if errors.Is(err, jail.ErrNotRunning) {
			b.audit("agent", actor, "deny", verb+": not running")
			refuse(w, ReasonNotRunning, "the agent is not running", http.StatusConflict)
			return
		}
		b.audit("agent", actor, "error", verb+": capture failed")
		refuse(w, ReasonRuntimeError, "the agent's screen could not be read", http.StatusBadGateway)
		return
	}
	out, n, truncated := cleanPane(text, lines, tailMaxBytes)
	b.audit("agent", actor, "allow", fmt.Sprintf("%s: %d rows, %d bytes", verb, n, len(out)))
	writeJSON(w, TailResponse{Name: req.Name, Text: out, Lines: n, Truncated: truncated})
}
