package apply

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/progress"
	"github.com/stevegeek/lever/internal/termsafe"
)

// HubChatImport is what the hub-chat-import step needs (plan 5.2): the
// one-time copy of the hub's chat history onto the chat server, before
// migrate-agents deletes the hub's agent records it reads. lever wires it
// from internal/hubimport and the broker's operator socket.
type HubChatImport struct {
	// Done reports whether the done mark exists: the import ran (or was
	// skipped by the operator) on an earlier run.
	Done func() (bool, error)
	// MarkDone writes the done mark.
	MarkDone func() error
	// Skip: the operator asked to go on without the import
	// (`lever up --skip-chat-import`). The step writes the done mark and
	// imports nothing.
	Skip bool
	// HubAgents lists the hub's agent records, name to hub agent id, with
	// the controller token.
	HubAgents func(ctx context.Context) (map[string]string, error)
	// Import reads each login's DM with each of agents from the hub, with
	// that login's own hub session, and hands the rows to the broker,
	// which checks, signs and posts them. An error stops the step.
	Import func(ctx context.Context, agents map[string]string) ([]ChatImportRoom, error)
}

// ChatImportRoom is what the import did with one room (or one login, with
// Agent ""): rows imported and skipped, or why it was skipped.
type ChatImportRoom struct {
	Login, Agent      string
	Imported, Skipped int
	Note              string
}

// hubChatImport runs the hub-chat-import step. It runs only while no done
// mark exists. A hub that lists no agent record has nothing to import: the
// done mark is written once migrate-agents completes, so a fresh install
// never imports later. Otherwise it imports the
// DMs with the manager and the config workers, prints one line for each
// room, and writes the done mark. A failure stops the apply here, before
// any agent is moved off scion: the history would otherwise be lost with
// the hub's records.
func (r *run) hubChatImport(ctx context.Context) error {
	h := r.d.HubChatImport
	if h == nil {
		progress.From(ctx).Note("skipped: not wired")
		return nil
	}
	if h.Done == nil || h.MarkDone == nil || h.HubAgents == nil || h.Import == nil {
		return errors.New("internal error: the hub chat import is not wired")
	}
	done, err := h.Done()
	if err != nil {
		return fmt.Errorf("reading the hub chat import's done mark: %w", err)
	}
	if done {
		progress.From(ctx).Note("done earlier")
		return nil
	}
	if h.Skip {
		if err := h.MarkDone(); err != nil {
			return fmt.Errorf("writing the hub chat import's done mark: %w", err)
		}
		r.d.Log("lever: the hub's chat history was not imported, as asked (--skip-chat-import); it is not imported later")
		progress.From(ctx).Note("skipped, as asked")
		return nil
	}
	all, err := h.HubAgents(ctx)
	if err != nil {
		return fmt.Errorf("listing the hub's agents for the chat import: %s; run `lever up` again, or `lever up --skip-chat-import` to go on without the hub's chat history", termsafe.Sanitize(err.Error()))
	}
	if len(all) == 0 {
		r.chatImportNoRecords = true
		progress.From(ctx).Note("the hub holds no agent records")
		return nil
	}
	agents := map[string]string{}
	for _, name := range r.chatImportAgents() {
		id, ok := all[name]
		if !ok {
			r.d.Log("lever: chat import: %s: the hub holds no record of it, so none of its chat history is imported", termsafe.Sanitize(name))
			continue
		}
		agents[name] = id
	}
	rooms, err := h.Import(ctx, agents)
	r.logChatImport(rooms)
	if err != nil {
		return fmt.Errorf("the hub's chat history could not be imported (%s), so no agent is moved off scion. Fix what it names and run `lever up` again (rooms already imported are not copied twice), or run `lever up --skip-chat-import` to go on without it", termsafe.Sanitize(err.Error()))
	}
	if err := h.MarkDone(); err != nil {
		return fmt.Errorf("writing the hub chat import's done mark: %w", err)
	}
	imported := 0
	for _, rm := range rooms {
		imported += rm.Imported
	}
	progress.From(ctx).Note(fmt.Sprintf("%d messages", imported))
	return nil
}

// chatImportAgents are the agents whose DMs are imported: the manager and
// the config workers.
func (r *run) chatImportAgents() []string {
	out := []string{r.app.Name}
	for _, g := range r.app.Workers {
		out = append(out, g.Name)
	}
	return out
}

// logChatImport prints one line for each room: its count, or why it was
// skipped.
func (r *run) logChatImport(rooms []ChatImportRoom) {
	for _, rm := range rooms {
		login, agent, note := termsafe.Sanitize(rm.Login), termsafe.Sanitize(rm.Agent), termsafe.Sanitize(rm.Note)
		switch {
		case agent == "":
			r.d.Log("lever: chat import: %s: skipped (%s)", login, note)
		case note != "":
			r.d.Log("lever: chat import: %s with %s: skipped (%s)", login, agent, note)
		case rm.Skipped > 0:
			r.d.Log("lever: chat import: %s with %s: %d messages imported, %d skipped", login, agent, rm.Imported, rm.Skipped)
		default:
			r.d.Log("lever: chat import: %s with %s: %d messages imported", login, agent, rm.Imported)
		}
	}
}

// markChatImportNoRecords writes the done mark after migrate-agents
// completed, when this run's hub-chat-import found no agent record on the
// hub.
func (r *run) markChatImportNoRecords() error {
	h := r.d.HubChatImport
	if !r.chatImportNoRecords || h == nil || h.MarkDone == nil {
		return nil
	}
	if err := h.MarkDone(); err != nil {
		return fmt.Errorf("writing the hub chat import's done mark: %w", err)
	}
	r.chatImportNoRecords = false
	return nil
}
