// Package agentrt is Lever's own model of an agent runtime: the agent record
// and its phases, the start options, messages and events, and the interfaces
// the broker and apply drive agents through. Scion is one implementation
// (internal/scion); Lever's podman runtime replaces it.
package agentrt

import "context"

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
	// ResumeForce recovers an error-phase record; it refuses phase running.
	ResumeForce(ctx context.Context, agent, project string) error
	Stop(ctx context.Context, agent, project string) error
	Suspend(ctx context.Context, agent, project string) error
}

// Messenger delivers messages into agents and reads the event inbox.
type Messenger interface {
	Message(ctx context.Context, o MsgOpts) error
	Inbox(ctx context.Context, unread bool, project string) ([]Event, error)
}
