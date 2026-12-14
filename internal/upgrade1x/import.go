package upgrade1x

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/podmanrt"
)

// ImportOpts are import's switches.
type ImportOpts struct {
	// SkipChat goes on without writing the chat history (it then stays only
	// in the bundle and the hub database copy).
	SkipChat bool
}

// backupReason is the reason the conversation backups import saves carry.
const backupReason = "upgrade-1x"

// Import carries the exported 1.x instance over to 2.0. Its steps, each
// skipped once its mark is in the bundle:
//
//  1. agents: every agent the hub held that 2.0 knows (the manager, the
//     config workers, the registered spawned agents) gets its record, held:
//     its conversation from the bundle is saved as a backup, its home is
//     moved from scion's path, and its record written as its create would
//     build it, suspended (stopped, with a fresh next start, when the hub
//     read it stopped or no home was found). No agent's verbs work until
//     step 4 (the records file's gate holds them). A hub record 2.0 does
//     not know is not moved: its home goes with ~/.scion, and its
//     conversation is in the bundle.
//  2. chat: each DM is written into the local chat store as imported rows,
//     each signed with the instance's identity in the import form.
//  3. vm: once the hub database copy on the host is checked against the
//     VM's (copied again first if the hub changed it since export), scion's
//     server is stopped, its containers removed, and ~/.scion,
//     /usr/local/bin/scion and /usr/local/share/scion removed.
//  4. the holds are released, the 1.x hub files are removed from the state
//     directory, and the bundle is marked imported.
func Import(ctx context.Context, e *Env, opts ImportOpts) error {
	if err := e.check(false); err != nil {
		return err
	}
	st := e.State
	// Before any step: the state directory inside the tree would put the
	// records, the chat and the bundle where agents can write.
	if inside, err := brokerctl.StateInsideTreeErr(e.App, st); err != nil || inside {
		return errors.New("the state directory is inside the tree, where agents could change it; keep lever.yaml outside the tree. Nothing was changed")
	}
	dir := BundleDir(st)
	instanceID, err := st.ReadInstanceID()
	if err != nil {
		return fmt.Errorf("reading the instance id: %w (is this the 1.x instance's directory?)", err)
	}
	m, err := verifyBundle(dir, instanceID)
	if errors.Is(err, errNoBundle) {
		if ok, _ := exists(partialDir(st)); ok {
			return fmt.Errorf("the export did not finish (%s); with Lever 1.x installed, run `lever-upgrade-1x export` again first", partialDir(st))
		}
		return fmt.Errorf("there is no export bundle in %s: with Lever 1.x installed and up, run `lever-upgrade-1x export` first", dir)
	}
	if err != nil {
		return fmt.Errorf("%w; nothing was changed", err)
	}
	if done, err := marked(dir, markImported); err != nil {
		return err
	} else if done {
		e.logf("this instance was imported already; run `lever up`")
		return nil
	}
	unlock, err := hostledger.TryLockFileAs(st.ConversationLock(), "lever-upgrade-1x import")
	if errors.Is(err, hostledger.ErrLocked) {
		return errors.New("another lever command is changing this instance; run import again once it has finished")
	}
	if err != nil {
		return err
	}
	defer unlock()
	var hub HubData
	if err := readJSON(dir, hubFile, &hub); err != nil {
		return err
	}
	if hub.Manager != e.App.Name {
		return fmt.Errorf("the bundle is of manager %q, but lever.yaml names %q; put the name back for the upgrade", hub.Manager, e.App.Name)
	}
	pr, err := e.Runtime()
	if err != nil {
		return fmt.Errorf("the agent runtime: %w", err)
	}
	if pr == nil {
		return errors.New("internal error: no agent runtime")
	}
	steps := []struct {
		mark string
		run  func() error
	}{
		{markAgents, func() error { return e.importAgents(ctx, dir, hub, pr) }},
		{markChat, func() error { return e.importChat(dir, opts) }},
		{markVM, func() error { return e.cleanVM(ctx, dir, m, instanceID) }},
		{markHolds, func() error { return e.releaseHolds(hub, pr) }},
	}
	for _, s := range steps {
		if done, err := marked(dir, s.mark); err != nil {
			return err
		} else if done {
			continue
		}
		if err := s.run(); err != nil {
			return fmt.Errorf("%w. Every step done so far is kept; run `lever-upgrade-1x import` again to go on", err)
		}
		if err := mark(dir, s.mark); err != nil {
			return err
		}
	}
	if err := mark(dir, markImported); err != nil {
		return err
	}
	e.logf("the upgrade is done. Delete lever.yaml's scion: block and remote.landing if it still has them, then run `lever up`. The bundle stays in %s (it holds the hub database copy, for a rollback)", dir)
	return nil
}

// moved are the agents import moves: the hub's records 2.0 knows, but the
// manager, sorted.
func (e *Env) moved(hub HubData, ad *broker.Adoptions) (names, left []string) {
	for _, a := range hub.Agents {
		switch {
		case a.Name == hub.Manager:
		case ad.Known(a.Name):
			names = append(names, a.Name)
		default:
			left = append(left, a.Name)
		}
	}
	slices.Sort(names)
	return names, left
}

func (e *Env) adoptions() (*broker.Adoptions, error) {
	agents, err := brokerctl.LoadAgents(e.State)
	if err != nil {
		return nil, err
	}
	return broker.NewAdoptions(brokerctl.WorkerSpecs(e.App, e.JailMount, e.JailUID),
		brokerctl.TemplateSpecs(e.App, e.JailMount, e.JailUID, e.Version), agents,
		e.App.Tree, e.JailMount, e.App.ManagerAgentImage()), nil
}

// importAgents is step 1.
func (e *Env) importAgents(ctx context.Context, dir string, hub HubData, pr *podmanrt.Runtime) error {
	ad, err := e.adoptions()
	if err != nil {
		return err
	}
	names, left := e.moved(hub, ad)
	for _, n := range left {
		e.logf("warning: the hub held a record lever does not know (%s); it is not moved, and its home goes with ~/.scion (its conversation, if any, is in the bundle as %s)", n, convFile(n))
	}
	// The gate holds every agent to move until the holds are released.
	if err := pr.BeginMigration(names); err != nil {
		return fmt.Errorf("holding the agents: %w", err)
	}
	if err := e.refuseRunningScionAgents(ctx); err != nil {
		return err
	}
	phase := map[string]string{}
	for _, a := range hub.Agents {
		phase[a.Name] = agentrt.PhaseLabel(a.Phase)
	}
	var failed []string
	for _, name := range names {
		if err := e.moveAgent(ctx, dir, name, phase[name], ad, pr); err != nil {
			e.logf("%s was not moved: %v", name, err)
			failed = append(failed, name)
		}
	}
	if _, inHub := phase[hub.Manager]; inHub {
		if err := e.moveManager(ctx, dir, pr); err != nil {
			e.logf("manager %s was not moved: %v", hub.Manager, err)
			failed = append(failed, hub.Manager)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d agent(s) were not moved (%s)", len(failed), strings.Join(failed, ", "))
	}
	// The enrolment ticket scion's start of the manager staged in the tree.
	if err := clearTreeTicket(e.App.Tree); err != nil {
		e.logf("warning: removing the enrolment ticket scion's start left in the tree (.lever/bootstrap.json): %v; nothing of lever's reads it", err)
	}
	return nil
}

// refuseRunningScionAgents refuses while any of scion's containers runs:
// export's stop suspends every agent, and a home must not move under one.
func (e *Env) refuseRunningScionAgents(ctx context.Context) error {
	rows, err := scionContainers(ctx, e.Jail)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.live() {
			return fmt.Errorf("a scion agent container still runs in the VM (%s); stop the 1.x instance (export stops it) before import", safe(r.name))
		}
	}
	return nil
}

// moveAgent moves one worker or spawned agent, as stage 3's migration did
// it, with the bundle in place of the hub.
func (e *Env) moveAgent(ctx context.Context, dir, name, phase string, ad *broker.Adoptions, pr *podmanrt.Runtime) error {
	if _, ok, err := pr.Record(name); err != nil {
		return err
	} else if ok {
		return nil // an earlier run moved it
	}
	a, err := ad.For(name)
	if err != nil {
		return err
	}
	if phase == agentrt.PhaseStopped {
		a.Fresh, a.Stopped = true, true
	}
	// The record is checked before anything changes.
	if _, err := pr.AdoptRecord(a.Opts, adoptKind(a), adoptDesired(a), adoptNext(a)); err != nil {
		return err
	}
	backup, err := e.saveBackup(dir, name, filepath.Join(e.State.AgentConversations(), name))
	if err != nil {
		return fmt.Errorf("saving its conversation backup: %w", err)
	}
	mv, err := moveHome(ctx, e.Jail, e.JailMount, name, pr.HomeDir(name))
	if err != nil {
		return err
	}
	if mv == homeCreatedEmpty {
		a.Fresh = true
	} else if err := e.scrubHome(ctx, name, pr.HomeDir(name)); err != nil {
		return err
	}
	rec, err := pr.AdoptRecord(a.Opts, adoptKind(a), adoptDesired(a), adoptNext(a))
	if err != nil {
		return err
	}
	if err := pr.Adopt(rec, a.Opts.Instructions); err != nil {
		return err
	}
	e.logMoved(name, backup, adoptNext(a))
	return nil
}

// moveManager moves the manager. Its record is held (AdoptManager) until
// the holds are released.
func (e *Env) moveManager(ctx context.Context, dir string, pr *podmanrt.Runtime) error {
	name := e.App.Name
	if _, ok, err := pr.Record(name); err != nil {
		return err
	} else if ok {
		return nil
	}
	spec, err := apply.ManagerSpecFor(e.App, e.JailMount)
	if err != nil {
		return err
	}
	backup, err := e.saveBackup(dir, name, filepath.Join(e.State.Dir, convbackup.DirName))
	if err != nil {
		return fmt.Errorf("saving its conversation backup: %w", err)
	}
	mv, err := moveHome(ctx, e.Jail, e.JailMount, name, pr.HomeDir(name))
	if err != nil {
		return err
	}
	if mv != homeCreatedEmpty {
		if err := e.scrubHome(ctx, name, pr.HomeDir(name)); err != nil {
			return err
		}
	}
	// A hub phase of stopped continues too: scion records it when the VM
	// powers off under the manager.
	desired, next := podmanrt.DesiredSuspended, podmanrt.NextContinue
	if mv == homeCreatedEmpty {
		desired, next = podmanrt.DesiredStopped, podmanrt.NextFresh
	}
	if err := pr.AdoptManager(spec, desired, next); err != nil {
		return err
	}
	e.logMoved("manager "+name, backup, next)
	return nil
}

func (e *Env) logMoved(what, backup, next string) {
	b := "nothing to back up"
	if backup != "" {
		b = "conversation backed up as " + backup
	}
	e.logf("moved %s (%s); it is not running, and its next start is %s", what, b, next)
}

func adoptKind(a broker.AgentAdoption) string {
	if a.Spawned {
		return podmanrt.KindSpawned
	}
	return podmanrt.KindWorker
}

func adoptDesired(a broker.AgentAdoption) string {
	if a.Stopped {
		return podmanrt.DesiredStopped
	}
	return podmanrt.DesiredSuspended
}

func adoptNext(a broker.AgentAdoption) string {
	if a.Fresh {
		return podmanrt.NextFresh
	}
	return podmanrt.NextContinue
}

// saveBackup saves agent's conversation from the bundle into the backup
// store storeDir, once: a backup of this reason is not saved twice. ""
// when the bundle holds none.
func (e *Env) saveBackup(dir, agent, storeDir string) (string, error) {
	p := filepath.Join(dir, convFile(agent))
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	store := convbackup.Store{Dir: storeDir}
	if list, err := store.List(); err == nil {
		for _, m := range list {
			if m.Reason == backupReason && m.Agent == agent {
				return m.ID, nil
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(storeDir), 0o700); err != nil {
		return "", err
	}
	m, err := store.Save(convbackup.Meta{Agent: agent, Created: e.now().UTC(), Reason: backupReason, Version: e.Version},
		func(w io.Writer) (convbackup.Stats, error) {
			return convbackup.Copy(w, f, "projects", convbackup.DefaultLimits)
		})
	if err != nil {
		return "", err
	}
	return m.ID, nil
}

// clearTreeTicket removes the enrolment ticket scion's manager start
// staged in the tree (<tree>/.lever/bootstrap.json), and .lever when it is
// then empty. The tree is agent-writable, so no link on the way is
// followed.
func clearTreeTicket(tree string) error {
	if fi, err := os.Lstat(filepath.Join(tree, ".lever", "bootstrap.json")); err == nil && fi.IsDir() {
		return nil
	}
	err := fsutil.RemoveInTreeNoLinks(tree, ".lever/bootstrap.json")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		if fi, lerr := os.Lstat(filepath.Join(tree, ".lever")); lerr == nil && !fi.IsDir() {
			return nil
		}
		return err
	}
	if fi, lerr := os.Lstat(filepath.Join(tree, ".lever")); lerr == nil && fi.IsDir() {
		_ = fsutil.RemoveInTreeNoLinks(tree, ".lever")
	}
	return nil
}

// cleanVM is step 3.
func (e *Env) cleanVM(ctx context.Context, dir string, m Manifest, instanceID string) error {
	if res, err := runScript(ctx, e.Jail, guestTimeout, stopHubScript, opStopHub); err != nil {
		return fmt.Errorf("stopping scion's server: %w", exitError(res, err))
	}
	// Once the removal has started, the VM's files may be partly gone: the
	// copy on the host is then the one to keep, and is only checked.
	removing, err := marked(dir, markVMRemoving)
	if err != nil {
		return err
	}
	if !removing {
		if m, err = e.syncHubDB(ctx, dir, m, instanceID); err != nil {
			return err
		}
		if err := mark(dir, markVMRemoving); err != nil {
			return err
		}
	}
	// The copy on the host is checked once more, just before the original
	// goes.
	for _, name := range hubDBFiles {
		want, ok := m.Files[name]
		if !ok {
			continue
		}
		got, err := sha256File(filepath.Join(dir, name))
		if err != nil || got != want {
			return fmt.Errorf("the hub database copy %s does not match the manifest; nothing was removed", filepath.Join(dir, name))
		}
	}
	if err := removeScionContainers(ctx, e.Jail); err != nil {
		return err
	}
	if res, err := runScript(ctx, e.Jail, 5*time.Minute, removeScionScript, opRemoveScion); err != nil {
		return fmt.Errorf("removing ~/.scion in the VM: %w", exitError(res, err))
	}
	if res, err := runScript(ctx, e.Root, guestTimeout, removeBinScript, opRemoveBinRoot); err != nil {
		return fmt.Errorf("removing %s and %s in the VM: %w", scionBin, scionShare, exitError(res, err))
	}
	e.logf("removed scion from the VM (its containers, ~/.scion with the hub database, %s, %s)", scionBin, scionShare)
	return nil
}

// syncHubDB checks the bundle's copy of the hub database against the VM's
// files, with the hub stopped. When the hub wrote to them after export, the
// copy is taken again: the copy on the host must be the last state.
func (e *Env) syncHubDB(ctx context.Context, dir string, m Manifest, instanceID string) (Manifest, error) {
	sums, err := hubDBHashes(ctx, e.Jail)
	if err != nil {
		return m, err
	}
	if _, ok := sums["hub.db"]; !ok {
		return m, errors.New("there is no hub database in the VM (~/.scion/hub.db), though nothing of scion was removed yet; nothing was removed")
	}
	if !sameHubDB(sums, m) {
		// The hub wrote to its database after export: the copy on the host
		// must be the last state, so it is taken again (the hub is stopped
		// now).
		e.logf("the hub database changed since export; copying it again")
		if err := e.copyHubDB(ctx, dir); err != nil {
			return m, err
		}
		if err := writeManifest(dir, instanceID, e.now()); err != nil {
			return m, err
		}
		if m, err = verifyBundle(dir, instanceID); err != nil {
			return m, err
		}
		if !sameHubDB(sums, m) {
			return m, errors.New("the copy of the hub database does not match the VM's")
		}
	}
	return m, nil
}

// sameHubDB reports whether the VM's hub database files are the ones the
// manifest lists.
func sameHubDB(vm map[string]string, m Manifest) bool {
	for _, name := range hubDBFiles {
		if vm[name] != m.Files[name] {
			return false
		}
	}
	return true
}

// releaseHolds is step 4.
func (e *Env) releaseHolds(hub HubData, pr *podmanrt.Runtime) error {
	// The 1.x hub files go first: the gate done is what lets lever up run.
	var errs []error
	for _, f := range hubStateFiles {
		if err := removeIfPresent(filepath.Join(e.State.Dir, f)); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if err := pr.ReleaseManagerHold(hub.Manager); err != nil {
		return err
	}
	return pr.SetMigrationDone()
}
