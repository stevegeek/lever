package host

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/httpjson"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

// The chat page's lifecycle buttons, on the host side (plan 4.5). The
// manager's Start, Suspend and Restart are hidden `lever manager
// start|suspend|restart --by chat` runs that the proxy starts detached, as
// it starts `lever conversation new --by chat`: each takes the lifecycle
// lock and goes through apply.EnsureManager, never a broker verb. A worker's
// buttons are the broker's worker routes, with the login (remoteAgentVerb).

// Exit codes of the manager runs beside exitConversationBusy (5),
// exitConversationLocked (6) and exitConversationNotRunning (7).
const (
	// exitConfigChanged: lever.yaml is not the config the instance was last
	// brought up on; nothing was changed.
	exitConfigChanged = 13
	// exitManagerNoRecord: Start found no manager record; `lever start` makes
	// one.
	exitManagerNoRecord = 14
	// exitManagerSuspendedStartFailed: a restart suspended the manager and
	// its start failed: the manager is suspended, its conversation kept.
	exitManagerSuspendedStartFailed = 15
)

var (
	errConfigChanged   = errors.New("lever.yaml changed since the last apply; run `lever apply` on the host. Nothing was changed")
	errManagerNoRecord = errors.New("the manager has no record; `lever start` starts it. Nothing was changed")
)

// configApplied reports whether app, as loaded from lever.yaml now, is the
// config the last bring-up that ran the whole plan converged on, with this
// lever binary. A button must not be a way to apply half of an edited
// config, or to bring up a new binary's shape of the manager: ManagerKeep
// reshapes it from the config on disk. No record, one lever cannot read, or
// one with no digest is not applied.
func configApplied(app *config.App, st state.State) bool {
	l, err := st.LoadLifecycle()
	if err != nil || l.LastConverge == nil {
		return false
	}
	last := l.LastConverge
	digest := convergeDigest(app)
	return digest != "" && last.Config == digest && last.Version == cli.VersionString()
}

// managerVerbs are the hidden command's verbs.
var managerVerbs = []string{remoteproxy.VerbStart, remoteproxy.VerbSuspend, remoteproxy.VerbRestart}

func newManagerCmd(bf BackendFactory) *cobra.Command {
	c := &cobra.Command{
		Use:    "manager",
		Short:  "The chat page's manager buttons (for lever's own use)",
		Hidden: true,
	}
	for _, verb := range managerVerbs {
		c.AddCommand(newManagerVerbCmd(bf, verb))
	}
	return c
}

func newManagerVerbCmd(bf BackendFactory, verb string) *cobra.Command {
	var force bool
	var by, progressMode string
	var lockWait time.Duration
	c := &cobra.Command{
		Use:   verb + " [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "The chat page's " + verb + " of the manager",
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if by != "chat" {
				return errors.New("--by chat is required: this command is the chat page's")
			}
			path, app, err := loadAppPath(args)
			if err != nil {
				return err
			}
			st := stateFor(path)
			unlock, err := lockConversation(cmd.Context(), app, st, "lever manager "+verb, " from the chat page", lockWait, lockNotice(cmd))
			if err != nil {
				return err
			}
			defer unlock()
			b, err := bf(app.Backend, machineName(app.Name))
			if err != nil {
				return err
			}
			if err := b.ResolveRunUser(cmd.Context()); err != nil {
				return cli.WithExitCode(fmt.Errorf("the jail is not up (%v): nothing was started or changed", err), exitConversationNotRunning)
			}
			if !configApplied(app, st) {
				return cli.WithExitCode(errConfigChanged, exitConfigChanged)
			}
			run, pctx, err := startBringup(cmd, app, st, "manager-"+verb, progressMode)
			if err != nil {
				return err
			}
			defer run.finishOnReturn(&err)
			ctx, stop := applySignalContext(pctx)
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, conversationNewDeadline)
			defer cancel()
			run.rep.Group("jail", 0)
			w, err := buildApplyDeps(ctx, app, path, bf, applyOpts{Cmd: cmd, Rep: run.rep, Locked: true})
			if err != nil {
				return err
			}
			run.rep.Group("manager", 0)
			step := run.rep.Start(verb)
			err = managerVerb(ctx, app, w.deps, verb, force)
			step.Done(err)
			if err != nil {
				return err
			}
			stop()
			run.finish(nil)
			cmd.Printf("manager %q: %s done.\n", app.Name, verb)
			return nil
		},
	}
	c.Flags().BoolVar(&force, "force", false, "interrupt a turn the manager is in the middle of")
	c.Flags().StringVar(&by, "by", "", "the caller that asks (chat)")
	c.Flags().StringVar(&progressMode, "progress", "", progressFlagUsage)
	addLockWaitFlag(c, &lockWait, 0)
	return c
}

// ensureManager is a seam: tests record the intents.
var ensureManager = apply.EnsureManager

// managerVerb runs one manager verb through apply.EnsureManager, with the
// lifecycle lock already held (d.ManagerLock is apply.HeldManagerLock):
//
//	start    ManagerKeep, only over a record that exists (a manager with
//	         none is `lever start`'s to create, with its checks)
//	suspend  ManagerPark, only over a running manager, refused while it
//	         reports a turn unless force
//	restart  ManagerPark then ManagerKeep in the one hold of the lock: a
//	         new container on the same conversation
//
// Each check reads the manager under the lock, before anything changes.
func managerVerb(ctx context.Context, app *config.App, d apply.Deps, verb string, force bool) error {
	jp := apply.JailPath(app.Tree, app.Tree, d.JailMount)
	read := func() (*agentrt.Agent, error) {
		if d.ManagerVerbs == nil {
			return nil, errors.New("internal error: the manager's lifecycle is not wired")
		}
		agents, err := d.ManagerVerbs.List(ctx, jp)
		if err != nil {
			return nil, fmt.Errorf("reading the manager's record: %w", err)
		}
		return agentrt.FindAgent(agents, app.Name), nil
	}
	running := func() error {
		a, err := read()
		switch {
		case err != nil:
			return err
		case a == nil:
			return cli.WithExitCode(errManagerNoRecord, exitManagerNoRecord)
		case a.Phase != agentrt.PhaseRunning:
			return cli.WithExitCode(errConvNotRunning, exitConversationNotRunning)
		case !force && apply.ManagerBusy(a.Activity):
			return cli.WithExitCode(errConvBusy, exitConversationBusy)
		}
		return nil
	}
	subject := "lever manager " + verb
	switch verb {
	case remoteproxy.VerbStart:
		_, err := ensureManager(ctx, app, d, apply.ManagerRequest{Intent: apply.ManagerKeep, Subject: subject, UnderLock: func() error {
			a, err := read()
			if err == nil && a == nil {
				return cli.WithExitCode(errManagerNoRecord, exitManagerNoRecord)
			}
			return err
		}})
		return err
	case remoteproxy.VerbSuspend:
		_, err := ensureManager(ctx, app, d, apply.ManagerRequest{Intent: apply.ManagerPark, Subject: subject, UnderLock: running})
		return err
	case remoteproxy.VerbRestart:
		if _, err := ensureManager(ctx, app, d, apply.ManagerRequest{Intent: apply.ManagerPark, Subject: subject, UnderLock: running}); err != nil {
			return err
		}
		if _, err := ensureManager(ctx, app, d, apply.ManagerRequest{Intent: apply.ManagerKeep, Subject: subject}); err != nil {
			// The suspend held: the page says so, not a bare failure.
			return cli.WithExitCode(fmt.Errorf("the manager was suspended and did not start again (its conversation is kept; the page's Start or `lever start` starts it): %w", err), exitManagerSuspendedStartFailed)
		}
		return nil
	}
	return fmt.Errorf("unknown manager verb %q", verb)
}

// remoteManagerVerb backs the page's manager Start, Suspend and Restart:
// `lever manager VERB --by chat` as the host user, detached so it outlives
// the proxy. It runs only for a login lever.yaml makes an operator,
// whatever the proxy decided. Nil when the state directory is inside the
// tree: lever keeps no lifecycle record there to check the config against.
func remoteManagerVerb(app *config.App, st state.State, configPath string) func(ctx context.Context, login, verb string, force bool) error {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	return func(ctx context.Context, login, verb string, force bool) error {
		if remoteLoginTier(app, login) != config.TierOperator {
			return remoteproxy.ErrConversationNotAllowed
		}
		known := false
		for _, v := range managerVerbs {
			known = known || v == verb
		}
		if !known {
			return fmt.Errorf("unknown manager verb %q", verb)
		}
		args := []string{"manager", verb, "--by", "chat", "--progress", "plain", "--wait", unattendedLockWait["chat"].String()}
		if force {
			args = append(args, "--force")
		}
		code, err := startManagerRun(ctx, st, configPath, args)
		switch {
		case err != nil:
			return err
		case code == 0:
			return nil
		}
		return detachedExit("lever manager "+verb, code, st)
	}
}

// detachedExit maps a detached run's exit code to the proxy's refusals.
func detachedExit(what string, code int, st state.State) error {
	switch code {
	case exitConversationBusy:
		return remoteproxy.ErrConversationBusy
	case exitConversationLocked:
		return remoteproxy.ErrConversationLocked
	case exitConfigChanged:
		return remoteproxy.ErrConfigChanged
	case exitManagerNoRecord:
		return remoteproxy.ErrManagerNoRecord
	case exitConversationNotRunning:
		return remoteproxy.ErrManagerNotRunning
	case exitManagerSuspendedStartFailed:
		return remoteproxy.ErrManagerSuspendedStartFailed
	}
	// Every run the page starts writes to the one log, whatever its verb.
	return fmt.Errorf("%s exited %d (see %s, the log of the chat page's runs)", what, code, filepath.Join(st.BringupLogDir(), conversationNewLog))
}

// startManagerRun is a seam: tests must not start a real `lever` process.
var startManagerRun = runDetached

// pageVerbPath is the operator socket's route of each page verb on a worker
// or a spawned agent (broker/operator_lifecycle.go).
var pageVerbPath = map[string]string{
	remoteproxy.VerbStart:           broker.PathOperatorWorkerStart,
	remoteproxy.VerbSuspend:         broker.PathOperatorWorkerSuspend,
	remoteproxy.VerbStop:            broker.PathOperatorWorkerStop,
	remoteproxy.VerbRestart:         broker.PathOperatorWorkerRestart,
	remoteproxy.VerbNewConversation: broker.PathOperatorWorkerSessionSwitch,
}

// remoteAgentVerb asks the broker's operator socket to run a page verb on a
// worker or spawned agent for the login; the broker decides its tier. Nil
// when the state directory is inside the tree: the broker binds no
// operator socket then.
func remoteAgentVerb(app *config.App, st state.State) func(ctx context.Context, login, agent, verb string, newConv bool) error {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	client := udsClient(st.OperatorSock())
	return func(ctx context.Context, login, agent, verb string, newConv bool) error {
		path, ok := pageVerbPath[verb]
		if !ok {
			return fmt.Errorf("unknown verb %q", verb)
		}
		rec := &reasonRecorder{base: client.Transport}
		c := *client
		c.Transport = rec
		if err := httpjson.Post(ctx, &c, udsURL+path, broker.PageVerbRequest{Worker: agent, Login: login, NewConversation: newConv}, nil); err != nil {
			return &remoteproxy.WakeError{Status: httpjson.Status(err), Reason: rec.reason, Changed: rec.changed, Err: err}
		}
		return nil
	}
}

// remoteManagerLine asks the broker's operator socket to write the system
// line of a manager button that ran; the broker decides the login's tier.
// Nil when the state directory is inside the tree.
func remoteManagerLine(app *config.App, st state.State) func(ctx context.Context, login, verb string) error {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	client := udsClient(st.OperatorSock())
	return func(ctx context.Context, login, verb string) error {
		return httpjson.Post(ctx, client, udsURL+broker.PathOperatorManagerLine, broker.ManagerLineRequest{Login: login, Verb: verb}, nil)
	}
}

// remoteAgentInfo reads one agent's info from the broker for the login,
// and adds the instance's network posture. Nil when the state directory is
// inside the tree.
func remoteAgentInfo(app *config.App, st state.State) func(ctx context.Context, login, agent string) (remoteproxy.AgentInfo, error) {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	client := udsClient(st.OperatorSock())
	network := "open"
	if app.ClosedInternetEgress() {
		network = "closed"
	}
	return func(ctx context.Context, login, agent string) (remoteproxy.AgentInfo, error) {
		var b broker.AgentInfo
		q := url.Values{"login": {login}, "agent": {agent}}
		if err := httpjson.Get(ctx, client, udsURL+broker.PathOperatorAgentsInfo+"?"+q.Encode(), &b); err != nil {
			return remoteproxy.AgentInfo{}, &remoteproxy.WakeError{Status: httpjson.Status(err), Err: err}
		}
		info := pageAgentInfo(b)
		info.Network = network
		return info, nil
	}
}

// pageAgentInfo copies the broker's info answer (snake_case) into the
// page's (camelCase, plan 4.6), field by field.
func pageAgentInfo(b broker.AgentInfo) remoteproxy.AgentInfo {
	return remoteproxy.AgentInfo{
		Name: b.Name, Role: b.Role, Template: b.Template, StartedBy: b.StartedBy, Created: b.Created,
		State: b.State, Activity: b.Activity, ActivitySince: b.ActivitySince, Doing: b.Doing, Model: b.Model,
		ContextTokens: b.ContextTokens, ContextWindow: b.ContextWindow, TodayTokens: b.TodayTokens,
		UpSince: b.UpSince, Restarts: b.Restarts, Rooms: b.Rooms, Folder: b.Folder, FolderWritable: b.FolderWritable,
		Queued: b.Queued,
	}
}
