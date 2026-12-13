package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/hubauth"
	"github.com/stevegeek/lever/internal/hubimport"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/state"
)

// The host side of apply's hub-chat-import step (plan 5.2): the done mark,
// the hub's agent ids, each login's own hub session through the jail, and
// the broker's import route on the operator socket. Nothing else calls
// internal/hubimport.

// hubChatImport wires the step. skip is --skip-chat-import.
func (w *applyWiring) hubChatImport(skip bool) *apply.HubChatImport {
	st := w.state
	return &apply.HubChatImport{
		Done:     func() (bool, error) { return chatImportDone(st) },
		MarkDone: func() error { return markChatImportDone(st) },
		Skip:     skip,
		HubAgents: func(ctx context.Context) (map[string]string, error) {
			return hubAgentIDs(ctx, st, w.hub())
		},
		Import: func(ctx context.Context, agents map[string]string) ([]apply.ChatImportRoom, error) {
			logins := chatImportLogins(w.app)
			if len(logins) == 0 || len(agents) == 0 {
				return nil, nil
			}
			sock, err := operatorSocket(w.app, st)
			if err != nil {
				return nil, err
			}
			return runChatImport(ctx, st, brokerImporter{sock: sock}, func(audit func(hubimport.AuditLine)) (hubimport.ImportSource, error) {
				return w.hubImportSource(ctx, logins, agents, audit)
			})
		},
	}
}

// runChatImport runs the import with the remote proxy's audit log as its
// sink: each login's hub sign-in and each room's import are recorded there.
func runChatImport(ctx context.Context, st state.State, imp hubimport.Importer, source func(audit func(hubimport.AuditLine)) (hubimport.ImportSource, error)) ([]apply.ChatImportRoom, error) {
	audit, closer, err := remoteproxy.OpenAudit(st.RemoteAudit())
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	src, err := source(audit)
	if err != nil {
		return nil, err
	}
	res, err := hubimport.ImportHubChats(ctx, src, imp, audit)
	return chatImportRooms(res), err
}

// chatImportDone reports whether the done mark exists.
func chatImportDone(st state.State) (bool, error) {
	_, err := os.Lstat(st.HubImportDone())
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// markChatImportDone writes the done mark in the chat server's state
// directory, which it makes (0700) when the server has not yet.
func markChatImportDone(st state.State) error {
	p := st.HubImportDone()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "%s\n", time.Now().UTC().Format(time.RFC3339))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// hubAgentIDs lists the hub's agent records of the recorded hub project,
// name to hub id, with the controller token: never through the tree's
// .scion/project-id.
func hubAgentIDs(ctx context.Context, st state.State, hc *hubapi.Client) (map[string]string, error) {
	rec, found, err := st.LoadHubIdentity()
	if err != nil {
		return nil, fmt.Errorf("reading the recorded hub project: %w", err)
	}
	if !found || rec.ProjectID == "" {
		return nil, brokerctl.ErrNoRecordedHubProject
	}
	recs, err := hc.AgentsByProjectID(ctx, rec.ProjectID)
	if err != nil {
		return nil, err
	}
	return hubAgentMap(recs)
}

// hubAgentMap maps the hub's records by name. A name the hub holds twice
// fails: lever cannot tell which record's DMs are the agent's.
func hubAgentMap(recs []hubapi.Agent) (map[string]string, error) {
	out := make(map[string]string, len(recs))
	for _, a := range recs {
		if _, dup := out[a.Slug]; dup {
			return nil, fmt.Errorf("the hub holds two agent records named %s, so lever cannot tell whose chat history is whose", agentrt.BoundedQuote(a.Slug))
		}
		out[a.Slug] = a.ID
	}
	return out, nil
}

// chatImportLogins are the logins whose hub history is imported:
// operators, and contacts while agent messages are off (a contact's DM
// holds agent rows the old fence never showed it).
func chatImportLogins(app *config.App) []string {
	var out []string
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierOperator || !app.AgentMessagesOn() {
			out = append(out, u.Login)
		}
	}
	return out
}

// hubImportSource builds the hub half: the hub's address inside the guest,
// reached through the jail, and the login driver that signs each login in
// to the hub as itself.
func (w *applyWiring) hubImportSource(ctx context.Context, logins []string, agents map[string]string, audit func(hubimport.AuditLine)) (hubimport.ImportSource, error) {
	target, err := url.Parse(scion.DefaultHubEndpoint)
	if err != nil {
		return hubimport.ImportSource{}, err
	}
	backendName, machine, runUser := w.app.Backend, machineName(w.app.Name), w.b.RunUser()
	prefix := func() []string {
		argv, err := registry.JailArgv(backendName, machine, runUser)
		if err != nil {
			return nil
		}
		return argv
	}
	dial := hubimport.JailDial(prefix)
	login, err := loadRemoteHubLogin(w.app, w.state, func() (hubauth.Clock, error) {
		return guestClock(ctx, prefix, proc.RealRunner{}, time.Now)
	})
	if err != nil {
		return hubimport.ImportSource{}, err
	}
	driver := hubimport.NewLoginDriver(hubimport.LoginConfig{Hub: target, DialContext: dial, Sign: login.sign, HubUserID: login.hubUserID, Audit: audit})
	return hubimport.HubImportSource(hubimport.Hub{Target: target, DialContext: dial}, driver, logins, agents), nil
}

// brokerImporter is the broker half of the import: its import route on the
// operator socket.
type brokerImporter struct{ sock string }

// chatImportRetryFor is how long an import the broker answers with chat
// unavailable (503) is tried again: the chat server may still be starting
// after the broker came up. chatImportRetryEvery is the pause between tries.
var (
	chatImportRetryFor   = 30 * time.Second
	chatImportRetryEvery = time.Second
)

func (b brokerImporter) Import(ctx context.Context, login, agent string, rows []hubimport.Row) (int, int, error) {
	req := broker.ChatImportRequest{Login: login, Agent: agent, Rows: make([]broker.ChatImportRow, 0, len(rows))}
	for _, r := range rows {
		req.Rows = append(req.Rows, broker.ChatImportRow{Source: r.Source, From: r.From, Text: r.Text, Time: r.Time})
	}
	var resp broker.ChatImportResponse
	deadline := time.Now().Add(chatImportRetryFor)
	err := operatorPost(ctx, b.sock, broker.PathOperatorChatImport, req, &resp)
	for {
		var ref *operatorRefusal
		if !errors.As(err, &ref) || ref.Status != http.StatusServiceUnavailable || ref.Reason != broker.ReasonChatUnavailable || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return 0, 0, ctx.Err()
		case <-time.After(chatImportRetryEvery):
		}
		err = operatorPost(ctx, b.sock, broker.PathOperatorChatImport, req, &resp)
	}
	if ref, ok := operatorFailure(err, broker.PathOperatorChatImport); ok {
		switch {
		case ref.Status == http.StatusForbidden && ref.Reason == broker.ReasonChatNotAllowed:
			return 0, 0, &hubimport.Refused{Reason: "the room does not exist for this login"}
		case ref.Status == http.StatusForbidden && ref.Reason == broker.ReasonChatImportOff:
			return 0, 0, &hubimport.Refused{Reason: "a contact gets no import while agent messages are on"}
		}
		if ref.Reason != "" {
			return 0, 0, fmt.Errorf("%w (reason %s)", ref, ref.Reason)
		}
		return 0, 0, ref
	}
	if err != nil {
		return 0, 0, err
	}
	return resp.Imported, resp.Skipped, nil
}

// chatImportRooms is the import's results for apply.
func chatImportRooms(res []hubimport.RoomResult) []apply.ChatImportRoom {
	out := make([]apply.ChatImportRoom, 0, len(res))
	for _, r := range res {
		out = append(out, apply.ChatImportRoom{Login: r.Login, Agent: r.Agent, Imported: r.Imported, Skipped: r.Skipped, Note: r.Note})
	}
	return out
}

// stage1StoreNotice is the one line `lever up` and `lever apply` print
// while a pre-release build's message store is still in the state
// directory (plan 5.1): it is not read, not moved and not deleted.
func stage1StoreNotice(st state.State) string {
	if _, err := os.Lstat(st.MsgStore()); err != nil {
		return ""
	}
	return fmt.Sprintf("lever: chat history from a pre-release build is in %s and is not shown.", st.MsgStore())
}
