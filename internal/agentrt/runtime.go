// Package agentrt is Lever's own model of an agent runtime: the agent record
// and its phases, the start options, messages and events, and the interfaces
// the broker and apply drive agents through. Lever's podman runtime
// (internal/podmanrt) implements them.
package agentrt

import (
	"context"
	"errors"
)

// Runtime is the lifecycle of agent records: list them, create one, and move
// one between running, suspended and stopped.
type Runtime interface {
	List(ctx context.Context, project string) ([]Agent, error)
	Start(ctx context.Context, o StartOpts) error
	Resume(ctx context.Context, agent, project string) error
	// ResumeTask resumes a stopped record in a new session that runs task;
	// on a record that is not stopped the task is added to the session it
	// continues instead.
	ResumeTask(ctx context.Context, agent, project, task string) error
	Stop(ctx context.Context, agent, project string) error
	Suspend(ctx context.Context, agent, project string) error
}

// Messenger delivers messages into agents. Their events are the broker's
// event log, which no runtime serves.
type Messenger interface {
	Message(ctx context.Context, o MsgOpts) error
}

// Refusals of a Reimage, whatever the runtime.
var (
	// ErrAgentRunning: the agent has a container, so its image cannot change.
	ErrAgentRunning = errors.New("the agent is running: suspend it first, its image changes at the next start")
	// ErrImageNotLoaded: the guest does not hold the image.
	ErrImageNotLoaded = errors.New("the image is not loaded in the guest")
)

// ReimageResult is what a Reimage changed: the image the record had (and
// podman's id of it, when known) and the one it has now.
type ReimageResult struct {
	Was, WasID string
	Now, NowID string
}

// ImageLabeler is a runtime that can read a label of an image the guest
// holds: "" when the image has no such label.
type ImageLabeler interface {
	ImageLabel(ctx context.Context, image, label string) (string, error)
}

// Reimager is a runtime that can put a stopped agent's record on another
// image, keeping the rest of it.
type Reimager interface {
	Reimage(ctx context.Context, agent, image string) (ReimageResult, error)
}
