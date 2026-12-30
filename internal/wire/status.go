package wire

import (
	"errors"
	"slices"
)

// PathAgentStatus is the jail route an agent reports its status on: a
// Claude Code hook event (lever-agent hook) or a report_status call. The
// caller is the certificate's CN; the body names no agent.
const PathAgentStatus = "/agent/status"

// StatusHookPrefix starts the command of each of lever's status hooks; the
// event name follows it.
const StatusHookPrefix = "lever-agent hook "

// Hook events, one per Claude Code hook lever writes.
const (
	StatusEventSessionStart = "session_start"
	StatusEventPrompt       = "prompt"
	StatusEventStop         = "stop"
	StatusEventNotification = "notification"
	StatusEventTool         = "tool"
	// StatusEventQuestion: claude is about to ask in its terminal.
	StatusEventQuestion = "question"
)

// Statuses an agent reports with report_status.
const (
	StatusBlocked       = "blocked"
	StatusAskUser       = "ask_user"
	StatusTaskCompleted = "task_completed"
	StatusIdle          = "idle"
)

// StatusEvents and StatusValues are the fixed lists; anything else is
// refused.
var (
	StatusEvents = []string{StatusEventSessionStart, StatusEventPrompt, StatusEventStop, StatusEventNotification, StatusEventTool, StatusEventQuestion}
	StatusValues = []string{StatusBlocked, StatusAskUser, StatusTaskCompleted, StatusIdle}
)

// MaxStatusMessage bounds StatusReport.Message, in bytes.
const MaxStatusMessage = 1024

// StatusReport is the body of POST PathAgentStatus: exactly one of Event and
// Status. Message goes with a Status only.
type StatusReport struct {
	Event   string `json:"event,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

// Validate refuses a report that is not exactly one value from the fixed
// lists, or whose message is too long or rides on a hook event.
func (r StatusReport) Validate() error {
	switch {
	case r.Event == "" && r.Status == "":
		return errors.New("one of event and status is required")
	case r.Event != "" && r.Status != "":
		return errors.New("give event or status, not both")
	case r.Event != "" && !slices.Contains(StatusEvents, r.Event):
		return errors.New("unknown event")
	case r.Event != "" && r.Message != "":
		return errors.New("a hook event carries no message")
	case r.Status != "" && !slices.Contains(StatusValues, r.Status):
		return errors.New("status must be one of blocked, ask_user, task_completed, idle")
	case len(r.Message) > MaxStatusMessage:
		return errors.New("message is longer than 1024 bytes")
	}
	return nil
}
