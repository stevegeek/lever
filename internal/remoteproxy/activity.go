package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/config"
)

// The recent-activity route: POST /lever/api/agents/<name>/activity answers
// an operator the last lines of the agent's Claude Code pane, as plain text.
//
// The proxy asks the broker, on its 0600 operator socket, for one capture
// of the agent's pane (Config.AgentPane): the broker runs one fixed tmux
// command in the agent's container, for the manager as for a worker.
// Nothing of the request reaches the broker but the agent's name, matched
// against config and the login's lists first. A contact never gets here:
// the proxy refuses it first.
//
// The pane holds whatever the agent printed. The answer is cleaned here
// (escape sequences, control and bidi characters gone) and bounded in lines
// and bytes; the page writes it as text only.

// Activity audit decisions. The pane's text never goes into the audit line.
const (
	DecisionActivity     Decision = "agent-activity"
	DecisionDenyActivity Decision = "deny-agent-activity"
)

const (
	chatActivitySuffix = "/activity"
	// activityRows is how far back into the pane's history the capture
	// starts; the visible screen comes on top.
	activityRows = 200
	// The cleaned answer keeps at most this many of the last lines, each cut
	// to activityLineRunes, and at most activityMaxBytes in all.
	activityMaxLines  = 400
	activityLineRunes = 2000
	activityMaxBytes  = 64 << 10
	// activityEscapeRunes bounds one escape sequence.
	activityEscapeRunes = 64
	// activityMaxCapture bounds the capture: a wide pane times the rows is
	// far below it, and anything above is refused, not cut. The broker caps
	// it the same.
	activityMaxCapture = 1 << 20
	activityBudget     = 20 * time.Second
	// One capture per agent per activityEvery, across logins, and at most
	// activityInFlight at a time: each one is a process in a container.
	activityEvery    = 2 * time.Second
	activityInFlight = 2
)

// The errors Config.AgentPane answers with besides its own.
var (
	// ErrPaneNotRunning: the agent's container is not running.
	ErrPaneNotRunning = errors.New("the agent is not running")
	// ErrPaneTooLarge: the capture is over its limit.
	ErrPaneTooLarge = errors.New("the pane capture is over its limit")
)

// activityTarget reports a well-formed activity path's agent name.
func activityTarget(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, chatAgentsPrefix)
	if !ok {
		return "", false
	}
	n, ok := strings.CutSuffix(rest, chatActivitySuffix)
	if !ok || !agentNameRE.MatchString(n) {
		return "", false
	}
	return n, true
}

type activityLimiter struct {
	mu       sync.Mutex
	last     map[string]time.Time
	busy     map[string]bool // agents with a capture under way
	inFlight int
	now      func() time.Time
}

// take reserves a capture of name; release must follow a true answer.
func (l *activityLimiter) take(name string) (ok bool, wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	if t, seen := l.last[name]; seen && now.Sub(t) < activityEvery {
		return false, activityEvery - now.Sub(t)
	}
	// A capture that hangs holds its agent, never the other slot too.
	if l.busy[name] || l.inFlight >= activityInFlight {
		return false, activityEvery
	}
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	maps.DeleteFunc(l.last, func(_ string, t time.Time) bool { return now.Sub(t) >= activityEvery })
	l.last[name] = now
	if l.busy == nil {
		l.busy = map[string]bool{}
	}
	l.busy[name] = true
	l.inFlight++
	return true, 0
}

func (l *activityLimiter) release(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.busy, name)
	l.inFlight--
}

type activityAnswer struct {
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

func (g *gate) serveActivity(w http.ResponseWriter, r *http.Request, line *AuditLine, v viewer, name string) {
	refuse := func(status int, word string, extra map[string]string) {
		line.Reason = word
		body := map[string]string{"error": word}
		maps.Copy(body, extra)
		g.answerWakeJSON(w, r, line, DecisionDenyActivity, status, body)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		refuse(http.StatusMethodNotAllowed, "method", nil)
		return
	}
	// A POST, from the page only: each read runs a process in the agent's
	// container, and a cross-site form must not start one.
	if !sameOriginWrite(r, g.cfg.ServeHost) {
		refuse(http.StatusForbidden, "origin", nil)
		return
	}
	// One answer for a contact, a hidden agent and a name that does not
	// exist.
	if v.tier != config.TierOperator || !v.mayMessage(name) {
		refuse(http.StatusForbidden, "not-allowed", nil)
		return
	}
	line.Agent = name
	if ok, wait := g.activity.take(name); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		refuse(http.StatusTooManyRequests, "rate-limited", nil)
		return
	}
	defer g.activity.release(name)
	ctx, cancel := context.WithTimeout(r.Context(), activityBudget)
	defer cancel()
	recs, err := g.records(ctx)
	rec, found := recs[name]
	if found && !usableRecord(rec) {
		rec, found, err = AgentRecord{}, false, errBadUserID
	}
	if state, _ := agentState(rec, found, err != nil); state != "running" {
		refuse(http.StatusConflict, "not-running", map[string]string{"state": state})
		return
	}
	if g.cfg.AgentPane == nil {
		refuse(http.StatusBadGateway, "unavailable", nil)
		return
	}
	out, err := g.cfg.AgentPane(ctx, name)
	switch {
	case errors.Is(err, ErrPaneNotRunning):
		refuse(http.StatusConflict, "not-running", map[string]string{"state": "error"})
		return
	case errors.Is(err, ErrPaneTooLarge) || err == nil && len(out) > activityMaxCapture:
		refuse(http.StatusBadGateway, "too-large", nil)
		return
	case err != nil:
		// The broker's answer carries no text from the container.
		line.Error = truncateAudit(err.Error())
		refuse(http.StatusBadGateway, "unavailable", nil)
		return
	}
	text, truncated := cleanActivity(out)
	body, _ := json.Marshal(activityAnswer{Text: text, Truncated: truncated})
	g.answerChat(w, line, DecisionActivity, http.StatusOK, func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, append(body, '\n'), r)
}

// cleanActivity reduces captured pane text to printable lines: escape
// sequences (CSI, OSC, DCS and the rest, 7- and 8-bit) and every other
// control character go, as do format characters (bidi, zero-width, tags) and
// line separators, which could make one line read as another. A tab stays.
// Then the trailing blanks of each line and the blank lines at the ends go,
// and the last lines that fit the limits are kept.
//
// tmux stores a C1 introducer the agent prints as a plain cell and writes it
// back out, so a sequence never outlives its line or activityEscapeRunes: an
// unterminated one would otherwise hide every later line.
func cleanActivity(s string) (string, bool) {
	var b strings.Builder
	b.Grow(min(len(s), activityMaxCapture))
	const (
		text = iota
		escape
		csi
		str     // OSC, DCS, SOS, PM, APC: up to BEL or ST
		strEsc  // ESC inside a string
		escTail // intermediates of a two-character sequence
	)
	state, seq := text, 0
	for _, c := range s {
		if state != text {
			seq++
			if c == '\n' || seq > activityEscapeRunes {
				state = text
			}
		}
		switch state {
		case escape:
			switch {
			case c == '[':
				state = csi
			case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
				state = str
			case c >= 0x20 && c <= 0x2f:
				state = escTail
			default:
				state = text
			}
			continue
		case escTail:
			if c < 0x20 || c > 0x2f {
				state = text
			}
			continue
		case csi:
			if c >= 0x40 && c <= 0x7e || c > 0x7e {
				state = text
			}
			continue
		case str:
			switch c {
			case 0x07, 0x9c:
				state = text
			case 0x1b:
				state = strEsc
			}
			continue
		case strEsc:
			state = str
			if c == '\\' {
				state = text
			}
			continue
		}
		switch {
		case c == 0x1b:
			state, seq = escape, 0
		case c == 0x9b:
			state, seq = csi, 0
		case c == 0x90 || c == 0x9d || c == 0x98 || c == 0x9e || c == 0x9f:
			state, seq = str, 0
		case c == '\n' || c == '\t':
			b.WriteRune(c)
		case c < 0x20 || c >= 0x7f && c <= 0x9f:
		case c == 0x2028 || c == 0x2029 || unicode.Is(unicode.Cf, c):
		default:
			b.WriteRune(c)
		}
	}
	lines := strings.Split(b.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	truncated := false
	if len(lines) > activityMaxLines {
		lines, truncated = lines[len(lines)-activityMaxLines:], true
	}
	for i, l := range lines {
		if utf8.RuneCountInString(l) > activityLineRunes {
			lines[i], truncated = string([]rune(l)[:activityLineRunes])+"…", true
		}
	}
	size := 0
	start := len(lines)
	for start > 0 && size+len(lines[start-1])+1 <= activityMaxBytes {
		size += len(lines[start-1]) + 1
		start--
	}
	if start > 0 {
		truncated = true
	}
	return strings.Join(lines[start:], "\n"), truncated
}
