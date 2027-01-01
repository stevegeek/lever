package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
	"github.com/stevegeek/lever/v2/internal/treebackup"
)

// errNoAnswer labels a keep-vm snapshot whose guest could not be synced.
var errNoAnswer = errors.New("the jail did not answer")

// newStopCmd powers the jail machine off but keeps its disk, so `lever start`
// can resume without a re-apply. Unlike `destroy`, it keeps the machine and
// staged runtime state.
//
// With --keep-vm the agents are suspended and the host daemons stopped, but
// the VM stays running (and keeps its memory): the next `lever start` starts
// only the broker and the manager.
func newStopCmd(factory BackendFactory) *cobra.Command {
	var machine, backendFlag *string
	var keepVM, noTreeBackup bool
	var lockWait time.Duration
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "Power off the jail, keeping its disk (fast `lever start` resume)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			// --keep-vm needs this instance's broker and agents, so it refuses a --machine
			// target rather than leave a foreign jail half stopped.
			if keepVM && *machine != "" {
				return usageError{errors.New("stop: --keep-vm acts on the current instance; run it from the instance root without --machine")}
			}
			// When targeting the current instance, stop the host broker too. Unlike
			// destroy, staged runtime state (bootstrap ticket, manifest) is kept.
			ia := loadInstanceApp()
			if errors.Is(ia.err, config.ErrHubConfig) {
				return errHubNoJail
			}
			if keepVM && ia.app == nil {
				return usageError{errors.New("stop: --keep-vm needs an instance: run it from the instance root (no lever.yaml found)")}
			}
			var appName string
			var st state.State // set alongside appName; valid whenever appName != ""
			if ia.app != nil {
				st = stateFor(ia.path)
				appName = ia.app.Name
				unlock, err := lockLifecycle(cmd.Context(), ia.app, st, "lever stop", 0, nil)
				if err != nil {
					if *machine == "" && brokerHoldsLock(st) {
						// The broker heals the manager under the lock: the power-off must
						// not wait on it. Stopping the broker ends its hold.
						cmd.PrintErrln("lever: the broker is changing the manager (a certificate heal); stopping the broker first.")
						stopHostDaemons(cmd, st)
					}
					unlock, err = lockLifecycle(cmd.Context(), ia.app, st, "lever stop", lockWait, lockNotice(cmd))
				}
				if err != nil {
					return err
				}
				defer unlock()
				if *machine == "" {
					stopHostDaemons(cmd, st)
				}
			}
			if *machine != "" {
				cmd.PrintErrln("note: --machine given; the broker is not stopped (run `lever stop` from the instance root to do that).")
			}

			m, b, err := resolveJailBackendFor(factory, ia, *machine, *backendFlag)
			if err != nil {
				return err
			}

			// Best-effort: suspend the manager and the workers before power-off. A
			// suspended record resumes on its conversation (`claude --continue` from
			// the persistent agent home). Gated on ResolveRunUser so a halted machine
			// is still stoppable. A suspend error only warns (the VM powers off
			// regardless).
			//
			// answered is set once the jail answers.
			answered := false
			// suspended stays true only while every suspend took: --keep-vm must not claim
			// otherwise, since those containers go on running in the VM.
			suspended := true
			// Only this instance's own machine holds its manager and workers:
			// --machine naming another jail must not suspend them through it
			// (as destroy, which locks only its own machine).
			if appName != "" && (*machine == "" || *machine == machineName(appName)) {
				if err := b.ResolveRunUser(cmd.Context()); err == nil {
					answered = true
					if !suspendAgents(cmd, b, ia.app, st) {
						suspended = false
					}
				}
			}

			// A tree snapshot only for this instance, never for a --machine target.
			snapshotTree := ia.app != nil && *machine == "" && !noTreeBackup
			if keepVM {
				err := stopKeepVM(cmd, answered, m, suspended)
				if snapshotTree {
					var syncErr error = errNoAnswer
					if answered {
						syncErr = guestSync(cmd.Context(), b)
					}
					treeSnapshotAt(cmd, ia.app, st, treebackup.TriggerKeepVM, quiescentKeepVM(suspended, syncErr))
				}
				return err
			}
			if err := b.Stop(cmd.Context()); err != nil {
				return err
			}
			cmd.Printf("machine %q stopped — disk preserved; run `lever start` to resume.\n", m)
			if snapshotTree {
				treeSnapshotAt(cmd, ia.app, st, treebackup.TriggerStop, quiescentAfterStop(b))
			}
			return nil
		},
	}
	machine, backendFlag = addJailTargetFlags(cmd)
	cmd.Flags().BoolVar(&noTreeBackup, "no-tree-backup", false, "do not take the tree snapshot this stop would take (tree_backup.at_stop)")
	addLockWaitFlag(cmd, &lockWait, 0)
	cmd.Flags().BoolVar(&keepVM, "keep-vm", false, "suspend the agents and stop the broker, but leave the VM running (it keeps its memory on the host); the next `lever start` skips the VM boot")
	return cmd
}

// stopKeepVM leaves the VM running. answered is false when the jail did not
// answer: nothing was suspended, and a VM that is up after all still runs
// its agents, so that is an error naming plain `lever stop`. A suspend that
// did not take is an error: that container keeps running.
func stopKeepVM(cmd *cobra.Command, answered bool, machine string, suspended bool) error {
	if !answered {
		return fmt.Errorf("stop --keep-vm: machine %q did not answer, so no agent was suspended; if it is running, `lever stop` powers it off (and `lever start` starts it again)", machine)
	}
	if !suspended {
		return fmt.Errorf("stop --keep-vm: machine %q left running with the broker stopped, but not every agent was suspended (warnings above); its container goes on running in the VM. `lever stop` powers the VM off", machine)
	}
	cmd.Printf("machine %q left running — agents suspended, broker stopped; the VM keeps its memory on the host. Run `lever start` to resume, or `lever stop` to power it off.\n", machine)
	return nil
}

// suspendAgents suspends the manager, then every running worker and
// spawned agent, on the one podman runtime. It reports whether every
// needed suspend took.
func suspendAgents(cmd *cobra.Command, b backend.Backend, app *config.App, st state.State) bool {
	rt, verbs, err := stopRuntime(b, app, st)
	if errors.Is(err, brokerctl.ErrStateInTree) {
		// No agent runs with the state directory inside the tree: lever start
		// refuses to start one there.
		return true
	}
	if err != nil {
		cmd.PrintErrf("lever: warning: the agent runtime cannot be reached (%s); no agent was suspended\n", termsafe.Sanitize(err.Error()))
		return false
	}
	if verbs == nil {
		// Before the first `lever start`: no agent has run.
		return true
	}
	ok := true
	if serr := parkManager(cmd.Context(), cmd, app, verbs, b.MountDest()); serr != nil {
		ok = reportManagerSuspendError(cmd, rt, app.Name, b.MountDest(), serr)
	}
	// After the manager, under its own budget, so a slow worker pass cannot
	// cost the manager its suspend.
	reg, rerr := brokerctl.LoadAgents(st)
	if rerr != nil {
		cmd.PrintErrf("lever: warning: the spawned-agent registry cannot be read (%s); no spawned agent was suspended\n", termsafe.Sanitize(rerr.Error()))
	}
	agents, runs := splitRuns(reg)
	if !suspendRunningWorkers(cmd, rt, app, b.MountDest(), agents, runs) {
		ok = false
	}
	return ok
}

// stopRuntime is the runtime lever stop suspends the agents on: the worker
// pass's and the manager's verbs, nil before the first `lever start`. A test
// seam.
var stopRuntime = func(b backend.Backend, app *config.App, st state.State) (workerSuspender, apply.ManagerRuntime, error) {
	rt, pr, err := hostRuntime(b, app, st)
	if err != nil || pr == nil {
		return rt, nil, err
	}
	return rt, pr, nil
}

// reportManagerSuspendError reports a failed manager suspend, unless the
// record already reads suspended, which changes nothing for the next
// resume. It reports whether the manager is suspended after all.
func reportManagerSuspendError(cmd *cobra.Command, rt workerSuspender, name, project string, serr error) bool {
	lctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	agents, err := rt.List(lctx, project)
	cancel()
	if err == nil {
		if a := agentrt.FindAgent(agents, name); a != nil && a.Phase == agentrt.PhaseSuspended {
			cmd.Printf("manager %q is already suspended.\n", name)
			return true
		}
	}
	cmd.PrintErrf("lever: warning: suspending manager %q failed (its conversation may not resume cleanly on next start): %s\n", name, termsafe.Sanitize(firstLine(serr.Error())))
	return false
}

// parkManager halts the manager before the power-off, through its
// lifecycle (apply.ManagerPark: one suspend, or a stop when its next start
// is fresh, so it stays fresh), under the lifecycle lock stop holds. On the
// podman runtime the record says whether the next start is fresh. It
// returns the verb's error.
func parkManager(ctx context.Context, cmd *cobra.Command, app *config.App, verbs apply.ManagerRuntime, project string) error {
	d := apply.Deps{
		ManagerVerbs: verbs, JailMount: project, ManagerLock: apply.HeldManagerLock,
		Log: func(format string, args ...any) { logLine(cmd.ErrOrStderr(), "lever stop: "+format, args...) },
	}
	if pr, ok := verbs.(*podmanrt.Runtime); ok {
		d.ManagerRecord = brokerctl.ManagerRecord(pr, app.Name)
	}
	_, err := apply.EnsureManager(ctx, app, d, apply.ManagerRequest{Intent: apply.ManagerPark, Subject: "lever stop"})
	return err
}

// The worker pass: one list, then up to workerSuspendParallel suspends at a
// time, each under its own timeout, so one hung worker cannot cost the others
// their suspend.
const (
	workerListTimeout     = 15 * time.Second
	workerSuspendTimeout  = 20 * time.Second
	workerSuspendParallel = 4
)

type workerSuspender interface {
	List(ctx context.Context, project string) ([]agentrt.Agent, error)
	Suspend(ctx context.Context, worker, project string) error
	Stop(ctx context.Context, worker, project string) error
}

// splitRuns is liveSpawned in two: the agents, and the command runs, which
// are never suspended (they run once).
func splitRuns(st broker.AgentsState) (agents, runs []string) {
	live := liveSpawned(st)
	for _, r := range st.Agents {
		if slices.Contains(live, r.Name) && r.IsCommand() {
			runs = append(runs, r.Name)
		}
	}
	for _, n := range live {
		if !slices.Contains(runs, n) {
			agents = append(agents, n)
		}
	}
	return agents, runs
}

// suspendRunningWorkers suspends every configured worker and spawned agent
// the runtime shows running or coming up. A worker left running across the power-off comes back in phase
// error with a never-started container, whose resume answers 409. Best-effort:
// failures warn and the caller powers off regardless. It reports whether every
// needed suspend took (false on a failed list).
//
// A command run still going is stopped instead: it ends as stopped, and its
// result and output wait for its fetch and destroy.
func suspendRunningWorkers(cmd *cobra.Command, sc workerSuspender, app *config.App, project string, spawned, runs []string) bool {
	if len(app.Workers) == 0 && len(spawned) == 0 && len(runs) == 0 {
		return true
	}
	lctx, cancel := context.WithTimeout(cmd.Context(), workerListTimeout)
	agents, err := sc.List(lctx, project)
	cancel()
	if err != nil {
		cmd.PrintErrf("lever: warning: listing agents failed, no worker was suspended (a running worker may not resume cleanly on next start): %s\n", termsafe.Sanitize(firstLine(err.Error())))
		return false
	}
	var names []string
	for _, wk := range app.Workers {
		if a := agentrt.FindAgent(agents, wk.Name); a != nil && suspendBeforeStop(a.Phase) {
			names = append(names, wk.Name)
		}
	}
	// Spawned agents too, by the registry (an agent whose template was
	// removed included).
	for _, n := range spawned {
		if a := agentrt.FindAgent(agents, n); a != nil && suspendBeforeStop(a.Phase) {
			names = append(names, n)
		}
	}
	var stop []string
	for _, n := range runs {
		if a := agentrt.FindAgent(agents, n); a != nil && suspendBeforeStop(a.Phase) {
			stop = append(stop, n)
		}
	}
	ok := true
	for i, err := range haltWorkers(cmd.Context(), sc.Stop, stop, project, workerSuspendParallel, workerSuspendTimeout) {
		if err != nil {
			ok = false
			cmd.PrintErrf("lever: warning: stop of command run %q failed (with the VM down it ends as unknown): %s\n", stop[i], termsafe.Sanitize(firstLine(err.Error())))
			continue
		}
		cmd.Printf("command run %q stopped — it ended as stopped and is never started again; fetch and destroy it.\n", stop[i])
	}
	errs := suspendWorkers(cmd.Context(), sc, names, project, workerSuspendParallel, workerSuspendTimeout)
	// Reported in config order, whatever order the suspends finished in.
	for i, name := range names {
		if errs[i] != nil {
			ok = false
			cmd.PrintErrf("lever: warning: suspend of worker %q failed (it may not resume cleanly on next start): %s\n", name, termsafe.Sanitize(firstLine(errs[i].Error())))
			continue
		}
		if slices.Contains(spawned, name) {
			cmd.Printf("agent %q suspended — it stays suspended after `lever start`; resume it with `lever worker resume %s`.\n", name, name)
			continue
		}
		cmd.Printf("worker %q suspended — it stays suspended after `lever start`; resume it from the manager (`lever-manager agent resume %s`).\n", name, name)
	}
	return ok
}

func suspendWorkers(ctx context.Context, sc workerSuspender, names []string, project string, parallel int, timeout time.Duration) []error {
	return haltWorkers(ctx, sc.Suspend, names, project, parallel, timeout)
}

// haltWorkers runs halt on each of names, at most parallel at once and each
// within timeout; errs is in names' order.
func haltWorkers(ctx context.Context, halt func(context.Context, string, string) error, names []string, project string, parallel int, timeout time.Duration) []error {
	errs := make([]error, len(names))
	sem := make(chan struct{}, max(1, parallel))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			sctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			errs[i] = halt(sctx, name, project)
		}()
	}
	wg.Wait()
	return errs
}

// suspendBeforeStop reports a phase whose container is up or coming up
// (podmanrt's "starting": a start still within its window).
func suspendBeforeStop(phase string) bool {
	switch phase {
	case agentrt.PhaseRunning, "starting":
		return true
	}
	return false
}

// stopHostDaemons stops the broker and the remote proxy; both are idempotent.
// Failures only warn: the VM-side teardown must still run.
func stopHostDaemons(cmd *cobra.Command, st state.State) {
	if err := brokerctl.StopBroker(st); err != nil {
		cmd.PrintErrf("lever: warning: stopping broker: %v\n", err)
	}
	if err := brokerctl.StopRemoteProxy(st); err != nil {
		cmd.PrintErrf("lever: warning: stopping remote proxy: %v\n", err)
	}
}

// brokerHoldsLock reports whether the lifecycle lock's holder is the broker
// (brokerctl's managerLock names it so). Only lever processes write the
// holder: the lock file is in the state directory, outside the tree.
func brokerHoldsLock(st state.State) bool {
	return strings.HasPrefix(hostledger.LockHolder(st.ConversationLock()), "the broker's ")
}
