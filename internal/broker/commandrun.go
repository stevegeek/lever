package broker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/cmdrun"
)

// A command run is an instance of a template of kind command: its fixed
// command, from the config, runs once in a container of the template's
// image, with no agent, no credential and no broker identity. It is no
// worker to any route (agentRegistry.usable): it is spawned, listed,
// fetched and destroyed, and nothing else. How it ended is the runtime's
// reading of podman, copied into its record here (AgentRecord.Run), so it
// stays listed after the runtime's record is deleted with the run.

// KindCommand is AgentRecord.Kind of a command run.
const KindCommand = "command"

// PhaseFinished is a command run's phase once it has a result.
const PhaseFinished = "finished"

// RunOutputFile is where fetch puts a command run's output in its tar: no
// result the run leaves in ResultsDir can have that name.
const RunOutputFile = "lever-run/output.log"

// archiveOutputFile is a destroyed run's output in its archive directory.
const archiveOutputFile = "output.log"

// CommandStart is a command run's start: everything from its template.
type CommandStart struct {
	Name, Image  string
	Workspace    string // tree-relative
	Command      []string
	Memory, CPU  string // as agentrt.Resources spells them
	EgressClosed bool
	Input        bool
	Timeout      time.Duration
	// Mounts are the template's caches, each read-only below the tree.
	Mounts []agentrt.VolumeMount
}

// CommandRuntime runs command runs. A command template's spawn is refused on
// a runtime without it.
type CommandRuntime interface {
	StartCommand(ctx context.Context, o CommandStart) error
	// SettleCommand reads how a run stands; done once it has ended, with
	// its result saved by the runtime. A run the runtime holds no record of
	// is done, lost (cmdrun.Lost): nothing can run it any more.
	SettleCommand(ctx context.Context, name string) (res cmdrun.Result, done bool, err error)
	// StopCommand ends a run as ending (cmdrun.EndedDeadline or
	// EndedStopped); one that ended first keeps its own result. One with no
	// record is lost, as for SettleCommand.
	StopCommand(ctx context.Context, name, ending string) (cmdrun.Result, error)
	// CommandOutput is a run's output so far, bounded; nil when it has none
	// or no record.
	CommandOutput(ctx context.Context, name string) ([]byte, error)
}

// IsCommand reports whether rec is a command run.
func (rec AgentRecord) IsCommand() bool { return rec.Kind == KindCommand }

// IsCommand reports whether t's instances are command runs.
func (t TemplateSpec) IsCommand() bool { return len(t.Command) > 0 }

func kindOf(t TemplateSpec) string {
	if t.IsCommand() {
		return KindCommand
	}
	return ""
}

func (b *Broker) commandRuntime() (CommandRuntime, bool) {
	cr, ok := b.runtime.(CommandRuntime)
	return cr, ok
}

// commandRun reports whether name is a command run's record (any state).
func (b *Broker) commandRun(name string) bool {
	rec, ok := b.workers.record(name)
	return ok && rec.IsCommand()
}

// refuseCommandRun refuses verb on name when it is a command run, and
// reports whether it did.
func (b *Broker) refuseCommandRun(w http.ResponseWriter, actor, verb, name string) bool {
	if !b.commandRun(name) {
		return false
	}
	b.audit("worker", actor, "deny", verb+" "+name+": a command run")
	refuse(w, ReasonCommandRun, name+" is a command run: it runs its command once and is not an agent, so it cannot be "+verbWord(verb)+"; list, fetch and destroy it", http.StatusConflict)
	return true
}

// verbWord is verb as the past participle a refusal uses.
func verbWord(verb string) string {
	switch verb {
	case "resume", "start":
		return verb + "ed again"
	case "suspend", "recycle", "restore":
		return verb + "d"
	case "stop":
		return "stopped this way (destroy it with stop)"
	case "note":
		return "sent a message"
	case "terminal":
		return "opened in a terminal"
	}
	return "reached with " + verb
}

// spawnCommandRun starts command run rec of template t, its caller holding
// rec's lock. It answers like startFreshWorker: 200 when the run started.
func (b *Broker) spawnCommandRun(ctx context.Context, w http.ResponseWriter, t TemplateSpec, rec AgentRecord, spec WorkerSpec, actor string) {
	cr, ok := b.commandRuntime()
	if !ok {
		b.audit("worker", actor, "error", "start "+rec.Name+": the runtime runs no command")
		refuse(w, ReasonRuntimeUnavailable, "the agent runtime cannot run a command", http.StatusBadGateway)
		return
	}
	if spec.Image == "" {
		b.audit("worker", actor, "deny", "start "+rec.Name+": no image is configured")
		refuse(w, ReasonImageUnqualified, "template "+t.Name+" has no image configured, so its command has nothing to run in; nothing was changed", http.StatusConflict)
		return
	}
	// A run's caches are checked as an agent's are at its start: first the
	// manager's mounts that keep them in place, then on the host.
	if len(spec.Cache) > 0 {
		if err := b.checkSharedAccess(ctx, spec, false); err != nil {
			b.audit("worker", actor, "deny", "start "+rec.Name+": "+err.Error())
			refuse(w, ReasonSharedAccess, "forbidden: "+sharedAccessHint(rec.Name, err), http.StatusForbidden)
			return
		}
		if err := b.verifyCacheSources(spec); err != nil {
			b.audit("worker", actor, "deny", "start "+rec.Name+": "+err.Error())
			refuse(w, ReasonWorkspaceUnsafe, cacheDirText(rec.Name, err), http.StatusForbidden)
			return
		}
	}
	var mounts []agentrt.VolumeMount
	for _, m := range spec.Cache {
		mounts = append(mounts, m.Volume)
	}
	release, ok := b.admitOrRefuse(ctx, w, actor, "start", rec.Name)
	if !ok {
		return
	}
	defer release()
	// The deadline holds without the broker: podman ends the run at it.
	timeout := time.Duration(0)
	if !rec.Deadline.IsZero() {
		timeout = max(rec.Deadline.Sub(b.now()), time.Second)
	}
	err := cr.StartCommand(ctx, CommandStart{Name: rec.Name, Image: spec.Image, Workspace: spec.WorkspaceSubdir, Command: t.Command,
		Memory: spec.Resources.Memory, CPU: spec.Resources.CPU, EgressClosed: t.EgressClosed || b.jailClosed, Input: rec.Input != "", Timeout: timeout, Mounts: mounts})
	if err != nil {
		b.audit("worker", actor, "error", "start "+rec.Name+": "+err.Error())
		if b.refuseMigrationErr(w, actor, "start", rec.Name, err) {
			return
		}
		refuse(w, ReasonRuntimeError, "runtime error", http.StatusBadGateway)
		return
	}
	b.audit("worker", actor, "allow", "start "+rec.Name+": command run")
	writeJSON(w, map[string]string{"worker": rec.Name, "phase": agentrt.PhaseRunning})
}

// settleRun copies name's result into its record once the runtime has one,
// and reports whether it has. The caller holds name's lock, or the copy is
// one a later call repeats: the runtime keeps the first result it saved.
func (b *Broker) settleRun(ctx context.Context, name string) (bool, error) {
	rec, ok := b.workers.record(name)
	if !ok || !rec.IsCommand() {
		return false, nil
	}
	if rec.Run != nil {
		return true, nil
	}
	cr, ok := b.commandRuntime()
	if !ok {
		return false, errors.New("the agent runtime cannot run a command")
	}
	res, done, err := cr.SettleCommand(ctx, name)
	if err != nil || !done {
		return false, err
	}
	return true, b.saveRun(name, res)
}

func (b *Broker) saveRun(name string, res cmdrun.Result) error {
	_, err := b.workers.update(name, func(r *AgentRecord) {
		if r.Run == nil {
			r.Run = &res
		}
	})
	if err == nil {
		b.audit("agent", brokerActor, "allow", fmt.Sprintf("command run %s ended: %s (%s)", name, res.Result, res.EndedBy))
	}
	return err
}

// settleRuns settles every unsettled active run that agents (the runtime's
// list) does not show running or starting, skipping one whose lock is held
// (a verb on it settles it, or the next pass does).
func (b *Broker) settleRuns(ctx context.Context, agents []agentrt.Agent) {
	for _, rec := range b.workers.recordList() {
		if !rec.IsCommand() || rec.Run != nil || rec.State != AgentActive {
			continue
		}
		if a := agentrt.FindAgent(agents, rec.Name); a != nil {
			if p := agentrt.PhaseLabel(a.Phase); p == agentrt.PhaseRunning || comingUp(p) {
				continue
			}
		}
		unlock, ok := b.tryLockWorker(rec.Name)
		if !ok {
			continue
		}
		if _, err := b.settleRun(ctx, rec.Name); err != nil {
			b.audit("agent", brokerActor, "error", "command run "+rec.Name+": reading how it stands: "+err.Error())
		}
		unlock()
	}
}

// endRun ends command run name as ending and records its result. The
// caller holds name's lock.
func (b *Broker) endRun(ctx context.Context, name, ending string) error {
	if done, err := b.settleRun(ctx, name); err != nil || done {
		return err
	}
	cr, ok := b.commandRuntime()
	if !ok {
		return errors.New("the agent runtime cannot run a command")
	}
	res, err := cr.StopCommand(ctx, name, ending)
	if err != nil {
		return err
	}
	return b.saveRun(name, res)
}

// runOutput is a live run's output, nil when it has none.
func (b *Broker) runOutput(ctx context.Context, name string) ([]byte, error) {
	cr, ok := b.commandRuntime()
	if !ok {
		return nil, errors.New("the agent runtime cannot run a command")
	}
	out, err := cr.CommandOutput(ctx, name)
	if len(out) > cmdrun.OutputMax {
		return nil, errors.New("the output read back is past its bound")
	}
	return out, err
}

// archiveRunOutput writes rec's output into its archive directory (0600,
// through a temporary file, renamed), before the runtime's delete removes
// it. It returns a warning, or "".
func (b *Broker) archiveRunOutput(ctx context.Context, rec AgentRecord) string {
	out, err := b.runOutput(ctx, rec.Name)
	if err != nil {
		return "the run's output was not archived: " + err.Error()
	}
	if out == nil {
		return ""
	}
	dir, err := b.agentArchiveDir(rec.Name, true)
	if err != nil {
		return "the run's output was not archived: " + err.Error()
	}
	tmp, dst := path.Join(dir, ".tmp-"+archiveOutputFile), path.Join(dir, archiveOutputFile)
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err == nil {
		_, err = f.Write(out)
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "the run's output was not archived: " + err.Error()
	}
	return ""
}

// archivedRunOutput is a destroyed run's archived output, nil when none was
// kept.
func (b *Broker) archivedRunOutput(rec AgentRecord) ([]byte, error) {
	if b.archiveDir == "" || !archiveNameRE.MatchString(rec.Name) {
		return nil, nil
	}
	if _, err := os.Lstat(path.Join(b.archiveDir, rec.Name)); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	dir, err := b.agentArchiveDir(rec.Name, false)
	if err != nil {
		return nil, err
	}
	src, err := regularSource(path.Join(dir, archiveOutputFile))
	if err != nil || src == nil {
		return nil, err
	}
	if src.bytes > cmdrun.OutputMax {
		return nil, errors.New("the archived output is past its bound")
	}
	rc, err := src.open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	out := make([]byte, src.bytes)
	if _, err := io.ReadFull(rc, out); err != nil {
		return nil, err
	}
	return out, nil
}

// commandSpawnOK refuses what a command run's spawn cannot take: a spawner
// other than the operator or a remote caller, a task, a choice of grants,
// a restore, and no input from a template that takes one.
func (b *Broker) commandSpawnOK(w http.ResponseWriter, actor, verb, spawner string, t TemplateSpec, req SpawnRequest, x spawnExtras) bool {
	deny := func(reason, msg string) bool {
		b.audit("agent", actor, "deny", verb+": "+msg)
		refuse(w, reason, msg, http.StatusBadRequest)
		return false
	}
	switch {
	case spawner != "operator" || x.as != "":
		return deny(ReasonCommandRun, "template "+t.Name+" runs a command: only the operator and remote callers start one")
	case x.seed != nil || x.restoredFrom != "":
		return deny(ReasonCommandRun, "template "+t.Name+" runs a command: a run is never restored; spawn a new one")
	case req.Task != "":
		return deny(ReasonCommandRun, "template "+t.Name+" runs the command lever.yaml gives it: a spawn of it takes no task or brief")
	case req.Obtain != nil:
		return deny(ReasonCommandRun, "template "+t.Name+" runs a command, which holds no grants: a spawn of it takes no --obtain")
	case t.InputRoot != "" && req.Input == "":
		return deny(ReasonBadInput, "template "+t.Name+" sets input_root: a spawn of it names its --input")
	}
	return true
}
