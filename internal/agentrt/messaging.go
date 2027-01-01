package agentrt

import (
	"errors"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/internal/termsafe"
)

// MsgOpts is one message for a runtime to deliver.
type MsgOpts struct {
	To        string // "agent:<name>" or a bare agent name; a "user:" address has no route
	Body      string
	Interrupt bool
	Project   string
}

// Event is a typed agent event; the core relays it verbatim, so it is kept
// as a dynamic map. ID() is the dedup key the bridge uses.
type Event map[string]any

func (e Event) ID() string { id, _ := e["id"].(string); return id }

// WorkerReportedPrefix starts every event message lever relays. The broker builds
// a notification's message from fields the watched agent sets, so the text is
// the worker's, never lever's statement.
const WorkerReportedPrefix = "worker-reported: "

const maxEventMessage = 1024

// ExcerptPrefix starts a notification's "excerpt": text another principal
// wrote (an artifact review's summary note), data like a worker's message.
const ExcerptPrefix = "excerpt-reported: "

// maxEventField bounds the other string fields of a notification (kind,
// resourceType, resourceId and the like): an agent can shape what they hold.
const maxEventField = 128

// WorkerReported returns a copy of e that is safe to show the manager as data:
// "message" sanitized to one line, bounded and marked with
// WorkerReportedPrefix, "excerpt" the same with ExcerptPrefix, "status"
// passed through StatusLabel, every other string field and every key sanitized
// and bounded, and nested objects and arrays dropped. It must stay idempotent:
// the broker and lever-manager both apply it.
func WorkerReported(e Event) Event {
	out := make(Event, len(e))
	for k, v := range e {
		switch x := v.(type) {
		case string:
			v = boundedText(termsafe.Sanitize(x), maxEventField)
		case bool, float64, int, int64, nil:
		default:
			// A nested object or array could carry text past the
			// sanitizing; lever's notifications hold none, so drop it.
			v = nil
		}
		clean := boundedText(termsafe.Sanitize(k), maxEventField)
		if clean != k && (clean == "message" || clean == "excerpt" || clean == "status") {
			// A key that only becomes a marked field once sanitized would
			// pass unmarked: markText and StatusLabel read the raw keys.
			continue
		}
		out[clean] = v
	}
	markText(e, out, "message", WorkerReportedPrefix)
	markText(e, out, "excerpt", ExcerptPrefix)
	if st, has := e["status"]; has {
		s, _ := st.(string)
		out["status"] = StatusLabel(s)
	}
	return out
}

// markText sets out[key] to e[key] sanitized to one line, bounded and marked
// with prefix, when e has the key.
func markText(e, out Event, key, prefix string) {
	if msg, ok := e[key].(string); ok {
		msg = termsafe.Sanitize(strings.TrimPrefix(msg, prefix))
		out[key] = prefix + boundedText(msg, maxEventMessage-len(prefix))
	} else if _, has := e[key]; has {
		out[key] = prefix
	}
}

// boundedText cuts s to at most limit bytes, ending a cut text with "…".
func boundedText(s string, limit int) string {
	if len(s) > limit {
		return strings.ToValidUTF8(s[:limit-len("…")], "") + "…"
	}
	return s
}

// StatusLabel is a notification status when it is one the broker produces, ""
// when empty, else UNRECOGNISED. The broker derives it from fields the watched
// agent can post as any text.
func StatusLabel(status string) string {
	lower := strings.ToLower(status)
	switch {
	case status == "":
		return ""
	case status != strings.ToUpper(lower):
		// Statuses are upper-case; any other casing is not one.
	case status == "DELETED", status == "DELIVERY_FAILED":
		return status
	case ActivityLabel(lower) == lower, PhaseLabel(lower) == lower:
		return status
	}
	return strings.ToUpper(LabelUnrecognised)
}

// Delivery errors of a runtime that pastes messages into an agent's pane
// itself (the podman runtime). Only ErrNotRunning, ErrNotReady and
// ErrNotDelivered promise that nothing reached the agent; ErrDeliveryUnknown
// must never be retried, since the text may already sit in the prompt and a
// second paste would duplicate it.
//
// ErrQuestion is an ErrNotReady: claude waits for an answer in its terminal,
// which the pasted text and its Enter would give. So is ErrNoAnswer: the
// agent's container did not answer in time, which says nothing of claude.
var (
	ErrNotRunning            = errors.New("the agent is not running; nothing was delivered")
	ErrNotReady              = errors.New("the agent's claude is not ready for input; nothing was delivered")
	ErrQuestion              = fmt.Errorf("a question in its terminal waits for an answer: %w", ErrNotReady)
	ErrNoAnswer        error = noAnswer{}
	ErrNotDelivered          = errors.New("the message was not delivered; nothing was pasted")
	ErrDeliveryUnknown       = errors.New("the message may have been delivered; do not send it again")
)

type noAnswer struct{}

func (noAnswer) Error() string {
	return "the agent's container did not answer in time; nothing was delivered"
}
func (noAnswer) Unwrap() error { return ErrNotReady }
