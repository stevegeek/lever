package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// The live output stream (plan 4.3): GET /lever/api/agents/{agent}/live, a
// server-sent event stream for operators (the row's ActLive; the broker
// decides the tier and the agent again). The broker captures the pane and
// sends each changed capture; here every capture is cleaned
// (cleanActivity: escapes, controls, format characters and line separators
// gone, at most activityMaxLines lines, activityLineRunes a line,
// activityMaxBytes in all) and sent only when the cleaned text changes. The
// page writes it as text nodes only.
//
// Events: "pane" with {"text", "truncated", "at"} ("too_large" with no text
// when a capture was refused for its size; "stale" when the last capture
// failed and text is the last good one), "gone" when the agent stops, and
// a comment every chatEventsKeepAlive. "truncated" means a line was cut or
// the byte cap dropped lines; older lines past activityMaxLines are dropped
// without it. The stream opens with "retry: 5000" for the browser's
// reconnect. It ends after liveStreamMax and the page reconnects; the page
// closes it on gone and backs off on a refusal (429). One audit line when
// it opens and one when it closes; never the text.

// LiveFrame is one capture of an agent's pane, as the broker sent it.
type LiveFrame struct {
	// Text is the raw capture: cleaned here before it leaves.
	Text     string
	TooLarge bool
	// Stale: the last capture failed; Text is the last good one.
	Stale bool
	At    time.Time
	// Gone: the agent stopped; the stream ends.
	Gone bool
}

// LiveError is the broker's refusal of a live stream: its status and its
// reason word.
type LiveError struct {
	Status int
	Reason string
	Err    error
}

func (e *LiveError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "live output refused"
}

func (e *LiveError) Unwrap() error { return e.Err }

// liveStreamMax ends a stream; the page reconnects.
const liveStreamMax = 30 * time.Minute

// LiveMaxCapture is the largest capture sent on; a larger one is refused as
// too large. It is the broker's LiveCaptureLimit (a cli/host test holds
// them equal).
const LiveMaxCapture = 256 << 10

// DecisionLive audits the open and the close of a live stream (Reason
// "open" or "close"); DecisionDenyLive a refused one.
const (
	DecisionLive     Decision = "live"
	DecisionDenyLive Decision = "deny-live"
)

// liveRefusal is the page's status and fixed word for a backend error.
func liveRefusal(err error) (int, string) {
	var le *LiveError
	if errors.As(err, &le) {
		switch le.Status {
		case http.StatusTooManyRequests:
			return http.StatusTooManyRequests, "rate"
		case http.StatusForbidden:
			return http.StatusForbidden, "not-allowed"
		}
	}
	return http.StatusServiceUnavailable, "unavailable"
}

// liveEvent is the page's view of a pane frame.
type liveEvent struct {
	Text      string    `json:"text"`
	Truncated bool      `json:"truncated"`
	TooLarge  bool      `json:"too_large,omitempty"`
	Stale     bool      `json:"stale,omitempty"`
	At        time.Time `json:"at"`
}

// serveLive streams agent's pane to an operator login.
func (g *gate) serveLive(w http.ResponseWriter, r *http.Request, line *AuditLine, login, agent string) {
	line.Agent = agent
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		line.Reason = "method"
		g.answerPlain(w, r, line, DecisionDenyLive, http.StatusMethodNotAllowed, "method")
		return
	}
	if g.cfg.Live == nil {
		line.Reason = "unavailable"
		g.answerPlain(w, r, line, DecisionDenyLive, http.StatusServiceUnavailable, "unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), liveStreamMax)
	defer cancel()
	frames, err := g.cfg.Live(ctx, login, agent)
	if err != nil {
		status, word := liveRefusal(err)
		line.Reason, line.Error = word, truncateAudit(err.Error())
		g.answerPlain(w, r, line, DecisionDenyLive, status, word)
		return
	}
	rc := http.NewResponseController(w)
	// The server's write timeout would end a long stream.
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Content-Security-Policy", g.chat.csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	line.Decision, line.Status, line.Reason = DecisionLive, http.StatusOK, "open"
	g.audit(*line)
	defer func() {
		closed := *line
		closed.Time, closed.Reason = time.Now().UTC(), "close"
		g.audit(closed)
	}()
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte("retry: 5000\n\n")); err != nil || rc.Flush() != nil {
		return
	}
	beat := time.NewTicker(g.eventsKeepAlive())
	defer beat.Stop()
	var last *liveEvent
	for {
		var msg string
		gone := false
		select {
		case <-ctx.Done():
			return
		case <-beat.C:
			msg = ": keep-alive\n\n"
		case f, open := <-frames:
			if !open {
				return
			}
			if f.Gone {
				msg, gone = "event: gone\ndata: {}\n\n", true
				break
			}
			// A capture over the limit is refused, not cut, here as in the
			// broker.
			tooLarge := f.TooLarge || len(f.Text) > LiveMaxCapture
			ev := liveEvent{At: f.At.UTC(), TooLarge: tooLarge, Stale: f.Stale}
			if !tooLarge {
				ev.Text, ev.Truncated = cleanActivity(f.Text)
			}
			if last != nil && last.Text == ev.Text && last.Truncated == ev.Truncated && last.TooLarge == ev.TooLarge && last.Stale == ev.Stale {
				continue
			}
			last = &ev
			b, _ := json.Marshal(ev)
			msg = "event: pane\ndata: " + string(b) + "\n\n"
		}
		// A browser that stops reading must not hold the stream: each write
		// has its own deadline.
		_ = rc.SetWriteDeadline(time.Now().Add(2 * g.eventsKeepAlive()))
		if _, err := w.Write([]byte(msg)); err != nil || rc.Flush() != nil {
			return
		}
		if gone {
			return
		}
	}
}
