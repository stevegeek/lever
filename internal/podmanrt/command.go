package podmanrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/backend/guest"
	"github.com/stevegeek/lever/v2/internal/cmdrun"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// A command run (KindCommand) is one fixed command, from the config, run in
// a container of the template's image with podman's own init (catatonit) as
// its first process: no lever-agent, no home mount, no start directory, no
// credential, and no env but HOME, USER, LOGNAME and PATH. Its only mounts
// are its workspace, its input and its template's caches (both read-only),
// checked from the guest before anything of the image runs, as an agent's
// are. Closed egress is --network none: with no broker identity it needs no
// address at all.
//
// It is started once. The record is saved before podman create, the
// container id and the guest's boot key before podman start, and the output
// directory is made by the start itself and refused if it exists, so no
// path starts the command a second time. How it ended is read from podman
// (exit status, OOM kill, times, a stop from outside) and from the status
// the attach recorded at the end of the stream, and saved in the record
// before the container is removed; a container that is gone, seen in
// another boot of the guest, or ended with no attach status, ended unseen
// and is unknown, never passed.
//
// Its output (stdout and stderr together) goes from podman's attach stream,
// outside the container, to two files beside its home in the guest: the
// first cmdrun.OutputKeep bytes and the last OutputKeep+1, the last renamed
// into place at the end, then the status. The attaching process is detached
// from the call that starts it, so the output is kept while no broker runs.

// ErrRunsOnce refuses a start, resume or suspend of a command run.
var ErrRunsOnce = errors.New("podmanrt: a command run is started once and never again; it can only be stopped or deleted")

// CommandOpts is a command run's shape: everything from its template.
type CommandOpts struct {
	Name, Image string
	// Workspace is tree-relative.
	Workspace string
	Command   []string
	// Memory and CPU as agentrt.Resources spells them.
	Memory, CPU  string
	EgressClosed bool
	Input        bool
	// Mounts are the template's caches, each read-only below the tree.
	Mounts []Mount
	// Timeout is podman's --timeout: past it conmon kills the container,
	// whether a broker runs or not.
	Timeout time.Duration
}

// commandStopTimeout is the grace a stop gives the command before SIGKILL.
const commandStopTimeout = "10"

// commandOutputDir is where the output files are, beside the home.
const commandOutputDir = "output"

// Waits of a command run's start, and of the attach's record of its end.
var (
	startedWait = time.Minute
	startedPoll = 250 * time.Millisecond
	// attachGrace is how long after the container's end the attach may take
	// to record its status; a run with none past it ended unseen.
	attachGrace = 30 * time.Second
	// outputWait is how long a read of a run that ended within attachGrace
	// waits for the end of its output; outputPoll how often it looks.
	outputWait = 10 * time.Second
	outputPoll = 500 * time.Millisecond
)

// bootKeyRE is guest.ParseBootKey's: the boot id and pid 1's start time.
var bootKeyRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}:[0-9]{1,20}$`)

func (r Record) checkCommand() error {
	if err := cmdrun.CheckCommand(r.Command); err != nil {
		return err
	}
	run := r.Run
	switch {
	case run == nil:
		return errors.New("a command run has no run state")
	case r.Model != "" || len(r.Env) > 0:
		return errors.New("a command run has no model or env")
	case slices.ContainsFunc(r.Mounts, func(m Mount) bool { return !isCommandCache(m) }):
		return errors.New("a command run's only extra mounts are its template's caches, each read-only at /cache/<name>")
	case run.TimeoutSeconds < 1:
		return errors.New("a command run needs a timeout")
	case run.ContainerID != "" && !containerIDRE.MatchString(run.ContainerID):
		return errors.New("invalid container id")
	case run.BootID != "" && !bootKeyRE.MatchString(run.BootID):
		return errors.New("invalid boot key")
	case !slices.Contains([]string{"", cmdrun.EndedDeadline, cmdrun.EndedStopped}, run.Ending):
		return fmt.Errorf("invalid ending %q", run.Ending)
	}
	if run.Result != nil {
		if err := run.Result.Check(); err != nil {
			return fmt.Errorf("result: %w", err)
		}
	}
	return nil
}

// commandArgv is podman's argv (without "podman") for rec's one create. As
// runArgv, every value is checked and each flag's value is one element; the
// command follows the image, after "--".
func commandArgv(c Config, rec Record, workspace string) ([]string, error) {
	fail := func(err error) ([]string, error) {
		return nil, fmt.Errorf("podmanrt: command argv for %q: %w", rec.Name, err)
	}
	if rec.Kind != KindCommand {
		return fail(errors.New("not a command run"))
	}
	if err := rec.check(); err != nil {
		return fail(err)
	}
	if rec.StartID == "" {
		return fail(errors.New("no start id"))
	}
	if !imageRE.MatchString(rec.Image) {
		return fail(fmt.Errorf("invalid image %q", rec.Image))
	}
	if !instanceIDRE.MatchString(c.InstanceID) || !projectRE.MatchString(c.Project) || !uidRE.MatchString(c.UID) {
		return fail(errors.New("invalid runtime config"))
	}
	if err := checkMountPath(workspace); err != nil {
		return fail(fmt.Errorf("workspace: %w", err))
	}
	if err := checkMountPath(c.Tree); err != nil {
		return fail(fmt.Errorf("tree: %w", err))
	}
	if workspace == c.Tree || !within(workspace, c.Tree) {
		return fail(fmt.Errorf("workspace %q is not a directory below the tree", workspace))
	}
	// The home is not mounted, but its directory holds the output, which
	// nothing in the tree may reach.
	if err := checkGuestHome(c.GuestHome); err != nil {
		return fail(err)
	}
	home := homeDir(c, rec.Name)
	if err := checkMountPath(home); err != nil {
		return fail(err)
	}
	if within(home, c.Tree) || within(c.Tree, home) {
		return fail(fmt.Errorf("the run's home and the tree overlap"))
	}
	trees, err := treeMountPlan(c, rec)
	if err != nil {
		return fail(err)
	}
	if rec.MemoryBytes < 0 {
		return fail(errors.New("negative memory limit"))
	}
	cpus, err := cpusFlag(rec.CPUs)
	if err != nil {
		return fail(err)
	}
	argv := []string{"create",
		"--name", ContainerName(c.Project, rec.Name),
		"--label", LabelInstance + "=" + c.InstanceID,
		"--label", LabelAgent + "=" + rec.Name,
		"--label", LabelRecord + "=" + rec.ID,
		"--label", LabelStart + "=" + rec.StartID,
		"--pull=never",
		jail.KeepIDUserns,
		"--user", "1000:1000",
		"--workdir", agentrt.ContainerWorkspace,
		// podman's init reaps what the command leaves and passes its status
		// on; when it ends, the kernel kills every other process of the
		// container's PID namespace.
		"--init",
		// The image's entrypoint is not run: the command is the whole argv.
		"--entrypoint=",
		"--cap-drop=all",
		"--security-opt", "no-new-privileges",
		// The output is read from the attach stream (startAttachedScript).
		"--log-driver", "none",
		"--timeout", strconv.FormatInt(rec.Run.TimeoutSeconds, 10),
		"--stop-signal", "SIGTERM", "--stop-timeout", commandStopTimeout,
	}
	if rec.Egress == EgressClosed {
		argv = append(argv, "--network", "none")
	}
	if rec.MemoryBytes > 0 {
		argv = append(argv, "--memory", strconv.FormatInt(rec.MemoryBytes, 10))
	}
	if cpus != "" {
		argv = append(argv, "--cpus", cpus)
	}
	extra, err := commandExtraMounts(c, rec)
	if err != nil {
		return fail(err)
	}
	argv = append(argv,
		"--env", "HOME="+containerHome, "--env", "USER="+jail.AgentUser, "--env", "LOGNAME="+jail.AgentUser,
		"--env", "PATH="+wire.AgentPATH,
		"--mount", bindMount(workspace, agentrt.ContainerWorkspace, false),
	)
	for _, m := range trees {
		argv = append(argv, "--mount", bindMount(m.Source, m.Target, m.ReadOnly))
	}
	for _, m := range extra {
		argv = append(argv, "--mount", bindMount(m.Source, m.Target, true))
	}
	argv = append(argv, "--", rec.Image)
	return append(argv, rec.Command...), nil
}

// commandMounts is what the mount check expects of a command run: its
// workspace, its input and its caches.
func commandMounts(c Config, rec Record, workspace string) ([]jail.LiveMount, error) {
	want := []jail.LiveMount{{Target: agentrt.ContainerWorkspace, Source: workspace}}
	trees, err := treeMountPlan(c, rec)
	if err != nil {
		return nil, err
	}
	for _, m := range trees {
		want = append(want, jail.LiveMount{Target: m.Target, Source: m.Source, ReadOnly: m.ReadOnly})
	}
	extra, err := commandExtraMounts(c, rec)
	if err != nil {
		return nil, err
	}
	for _, m := range extra {
		want = append(want, jail.LiveMount{Target: m.Target, Source: m.Source, ReadOnly: true})
	}
	return want, nil
}

// isCommandCache reports whether m is a mount a command run may hold: a
// template cache, read-only at /cache/<name> (one name: not /cache itself,
// nothing deeper, nowhere else).
func isCommandCache(m Mount) bool {
	name, ok := strings.CutPrefix(m.Target, cacheMountRoot+"/")
	return m.ReadOnly && ok && name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// commandExtraMounts is a command run's extra mounts, its template's
// caches: each read-only at /cache/<name>, and checked as an agent's extra
// mounts are. A run has no start directory.
func commandExtraMounts(c Config, rec Record) ([]Mount, error) {
	for _, m := range rec.Mounts {
		if !isCommandCache(m) {
			return nil, fmt.Errorf("mount at %q: a command run's only extra mounts are its template's caches, each read-only at %s/<name>", m.Target, cacheMountRoot)
		}
	}
	return extraMounts(rec.Mounts, "", c.Tree, []string{homesRoot(c), "/run/user/" + c.UID})
}

// newCommandRecord maps o to a new record, checked as its start checks it.
func (r *Runtime) newCommandRecord(o CommandOpts) (Record, error) {
	fail := func(format string, a ...any) (Record, error) {
		return Record{}, fmt.Errorf("podmanrt: command run %q: "+format, append([]any{o.Name}, a...)...)
	}
	if err := CheckName(o.Name); err != nil {
		return Record{}, err
	}
	if o.Image == "" {
		return fail("no image")
	}
	if o.Workspace == "" || o.Workspace == "." || !isLocalClean(o.Workspace) {
		return fail("the workspace must be a directory of its own below the tree")
	}
	if o.Timeout < time.Second {
		return fail("no timeout")
	}
	mem, err := memoryBytes(o.Memory)
	if err != nil {
		return Record{}, err
	}
	id, err := newHexID()
	if err != nil {
		return Record{}, err
	}
	sid, err := newHexID()
	if err != nil {
		return Record{}, err
	}
	now := r.c.Now()
	rec := Record{
		Name: o.Name, ID: id, Kind: KindCommand, Image: o.Image, Workspace: o.Workspace,
		MemoryBytes: mem, CPUs: o.CPU,
		Desired: DesiredRunning, NextStart: NextFresh, StartID: sid, StartedAt: now, CreatedAt: now,
		Command: slices.Clone(o.Command), Input: o.Input, Mounts: slices.Clone(o.Mounts),
		Run: &Run{TimeoutSeconds: int64((o.Timeout + time.Second - 1) / time.Second)},
	}
	if o.EgressClosed {
		rec.Egress = EgressClosed
	}
	if err := r.checkStartable(rec); err != nil {
		return Record{}, err
	}
	return rec, nil
}

// StartCommand creates command run o.Name and starts it. It returns once
// podman shows the container started (or already ended). On any failure
// nothing of it is left running, and its record is gone unless a container
// of it could not be removed.
func (r *Runtime) StartCommand(ctx context.Context, o CommandOpts) error {
	rec, err := r.newCommandRecord(o)
	if err != nil {
		return err
	}
	return r.create(ctx, rec, func() error {
		err := r.launchCommand(ctx, rec)
		if err != nil {
			err = errors.Join(err, jail.RemoveAgentHome(cleanupCtx(ctx), r.c.Runner, homesRoot(r.c), rec.Name))
		}
		return err
	})
}

// launchCommand is the one start of rec: the check of the jail's own network
// rules, create, init, the mount check (and for a closed run the check that it
// has no network), the container id and boot key saved, then the start with
// its output attached.
func (r *Runtime) launchCommand(ctx context.Context, rec Record) error {
	if err := guest.CheckEgressStamp(ctx, r.c.Runner); err != nil {
		return fmt.Errorf("podmanrt: run %q was not started: %w", rec.Name, err)
	}
	if err := r.clearLeftover(ctx, rec); err != nil {
		return err
	}
	ws, err := jail.ResolveInTree(ctx, r.c.Runner, r.c.Tree, rec.Workspace)
	if err != nil {
		return fmt.Errorf("podmanrt: workspace of %q: %w", rec.Name, err)
	}
	// The home is not mounted: its directory holds the output.
	if _, err := jail.EnsureAgentHome(ctx, r.c.Runner, homesRoot(r.c), rec.Name); err != nil {
		return fmt.Errorf("podmanrt: %w", err)
	}
	argv, err := commandArgv(r.c, rec, ws)
	if err != nil {
		return err
	}
	want, err := commandMounts(r.c, rec, ws)
	if err != nil {
		return err
	}
	res, err := r.podman(ctx, runTimeout, rec.Name, argv...)
	if err != nil {
		return errors.Join(initMissing(err), r.removeThisStart(cleanupCtx(ctx), rec))
	}
	id, err := r.createdID(ctx, rec, res.Stdout)
	if err != nil {
		return errors.Join(err, r.removeThisStart(cleanupCtx(ctx), rec))
	}
	removeID := func(cause error) error {
		_, rmErr := r.podman(cleanupCtx(ctx), forceRmTimeout, rec.Name, "rm", "--force", "--time", "10", id)
		return errors.Join(cause, rmErr)
	}
	if _, err := r.podman(ctx, runTimeout, rec.Name, "init", id); err != nil {
		return removeID(err)
	}
	if err := r.checkLiveMounts(ctx, id, want); err != nil {
		return removeID(err)
	}
	closed := rec.Egress == EgressClosed
	if closed {
		if err := r.checkNoNetwork(ctx, rec.Name, id); err != nil {
			return removeID(err)
		}
	}
	boot, err := r.bootID(ctx)
	if err != nil {
		return removeID(err)
	}
	if _, err := r.c.Store.Change(rec.Name, func(rec *Record) error {
		rec.Run.ContainerID, rec.Run.BootID = id, boot
		if closed {
			rec.SealedID = id
		}
		return nil
	}); err != nil {
		return removeID(err)
	}
	if err := r.startAttached(ctx, rec.Name, id); err != nil {
		return removeID(err)
	}
	if err := r.waitStarted(ctx, rec.Name, id); err != nil {
		return removeID(err)
	}
	return nil
}

// createdID is the id podman create printed, or the one of this start's
// container when it printed none.
func (r *Runtime) createdID(ctx context.Context, rec Record, stdout string) (string, error) {
	id := lastLine(stdout)
	if containerIDRE.MatchString(id) {
		return id, nil
	}
	row, err := r.containerByName(ctx, rec.Name)
	if err != nil || !r.ours(row) || row.Labels[LabelStart] != rec.StartID {
		return "", fmt.Errorf("podmanrt: podman create for %q printed no container id", rec.Name)
	}
	return row.ID, nil
}

// initMissing names the likely cause of a create that failed for want of
// podman's init.
func initMissing(err error) error {
	var pe *PodmanError
	if errors.As(err, &pe) && strings.Contains(strings.ToLower(pe.Tail), "catatonit") {
		return fmt.Errorf("%w: podman's init (catatonit) is not installed in the guest: install the catatonit package there as root", err)
	}
	return err
}

// netDevOutputLimit bounds a read of /proc/<pid>/net/dev.
const netDevOutputLimit = 64 << 10

// checkNoNetwork requires the network namespace of the initialized
// container id to hold the loopback interface and nothing else, read from
// the guest by its first process's pid.
func (r *Runtime) checkNoNetwork(ctx context.Context, agent, id string) error {
	fail := func(err error) error {
		return fmt.Errorf("%w: %q: %w", ErrEgressNotSealed, agent, err)
	}
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, netDevOutputLimit), psTimeout)
	defer cancel()
	pid, err := jail.ContainerPID(ctx, r.c.Runner, id)
	if err != nil {
		return fail(err)
	}
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "podman", "unshare", "cat", "/proc/"+strconv.Itoa(pid)+"/net/dev")
	if err != nil {
		return fail(errors.New("its interfaces could not be read"))
	}
	if ifs := netDevInterfaces(res.Stdout); !slices.Equal(ifs, []string{"lo"}) {
		return fail(fmt.Errorf("it has the network interfaces %q, not the loopback alone", ifs))
	}
	return r.checkSealed(ctx, id, pid)
}

// netDevInterfaces is the interface names of a /proc/<pid>/net/dev, after
// its two header lines.
func netDevInterfaces(s string) []string {
	var out []string
	for i, l := range strings.Split(s, "\n") {
		name, _, ok := strings.Cut(l, ":")
		if i < 2 || !ok {
			continue
		}
		out = append(out, strings.TrimSpace(name))
	}
	return out
}

// bootID is the guest's boot key (guest.BootKeyScript): its boot id alone
// survives the restart of an OrbStack machine, whose kernel is the VM's.
func (r *Runtime) bootID(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 4<<10), psTimeout)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "sh", "-c", guest.BootKeyScript+"bootkey")
	if b, ok := guest.ParseBootKey(res.Stdout); err == nil && ok && bootKeyRE.MatchString(b) {
		return b, nil
	}
	return "", errors.New("podmanrt: the guest's boot key could not be read")
}

// startAttachedScript makes the run's output directory, which must not
// exist (a second start of the run is refused here), and starts container
// $3 from a process of its own session that outlives this call: podman's
// attach stream, stdout and stderr together, goes to head (the first $4
// bytes) and tail (the last $5 of the rest). Once the stream has ended,
// the tail is renamed into place and then podman start's own exit status is
// written to status, through a temporary file: status is the mark that the
// run was watched to its end and that its output is whole. $1 is the homes
// root, $2 the run. Only the status echo holds fd 3, so the capture ends
// when the pipeline does.
const startAttachedScript = `umask 077; d=$1/$2/` + commandOutputDir + `; [ ! -e "$d" ] && [ ! -L "$d" ] || exit 27; ` +
	`mkdir -- "$d" || exit 1; cd -P -- "$d" || exit 1; [ "$(pwd -P)" = "$d" ] || exit 23; : >head || exit 1; ` +
	`setsid sh -c 's=$( { { podman start --attach --sig-proxy=false -- "$1" 2>&1 </dev/null 3>&-; echo $? >&3; } | ` +
	`{ head -c "$2" >head; tail -c "$3" >tail.tmp; } 3>&-; } 3>&1 ) && mv -f tail.tmp tail && printf "%s\n" "$s" >status.tmp && mv -f status.tmp status' ` +
	`_ "$3" "$4" "$5" </dev/null >/dev/null 2>&1 &`

func (r *Runtime) startAttached(ctx context.Context, agent, id string) error {
	ctx, cancel := homeScriptCtx(ctx)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "sh", "-c", startAttachedScript, "_", homesRoot(r.c), agent, id,
		strconv.Itoa(cmdrun.OutputKeep), strconv.Itoa(cmdrun.OutputKeep+1))
	if err != nil {
		if res.Code == 27 {
			return fmt.Errorf("podmanrt: command run %q has an output directory already, so it may have been started before; it is not started again", agent)
		}
		return fmt.Errorf("podmanrt: starting command run %q: %w", agent, err)
	}
	return nil
}

func homeScriptCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(proc.WithOutputLimit(ctx, 4<<10), psTimeout)
}

// waitStarted waits until podman shows container id started, or ended.
func (r *Runtime) waitStarted(ctx context.Context, agent, id string) error {
	deadline := time.Now().Add(startedWait)
	for {
		res, err := r.podman(ctx, psTimeout, agent, "inspect", "--type", "container", "--format", "{{.State.Status}}", id)
		if err != nil {
			return err
		}
		switch strings.TrimSpace(res.Stdout) {
		case "running", "exited", "stopped", "stopping", "paused":
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("podmanrt: command run %q did not start within %s", agent, startedWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(startedPoll):
		}
	}
}

// containerState is the part of podman's {{json .State}} a settle reads.
// StoppedByUser is absent from older podmans' output.
type containerState struct {
	Status        string    `json:"Status"`
	ExitCode      int       `json:"ExitCode"`
	OOMKilled     bool      `json:"OOMKilled"`
	StartedAt     time.Time `json:"StartedAt"`
	FinishedAt    time.Time `json:"FinishedAt"`
	StoppedByUser bool      `json:"StoppedByUser"`
}

// parseObserved splits observeScript's output.
func parseObserved(out string) (boot string, attached *int, state string, ok bool) {
	lines := strings.SplitN(out, "\n", 4)
	if len(lines) < 3 {
		return "", nil, "", false
	}
	boot, ok = guest.ParseBootKey(lines[0] + " " + lines[1])
	if !ok || !bootKeyRE.MatchString(boot) {
		return "", nil, "", false
	}
	s, found := strings.CutPrefix(lines[2], "status ")
	if !found {
		return "", nil, "", false
	}
	if s != "-" {
		n, err := strconv.Atoi(s)
		if err != nil || len(s) > 3 {
			n = -1
		}
		attached = &n
	}
	if len(lines) == 4 {
		state = lines[3]
	}
	return boot, attached, state, true
}

// observeScript prints the guest's boot key (two lines), then "status N"
// with the status the attach of run $2 under homes root $1 recorded, or
// "status -" for none, then container $3's state.
const observeScript = guest.BootKeyScript + `bootkey || exit 1; f=$1/$2/` + commandOutputDir + `/status; s=; ` +
	`if [ -f "$f" ] && [ ! -L "$f" ]; then s=$(head -c 8 -- "$f" | tr -cd 0-9); fi; printf 'status %s\n' "${s:--}"; ` +
	`exec podman inspect --type container --format '{{json .State}}' -- "$3"`

// observe reads how rec's run stands: ended (with its result) or not. A
// run whose container is gone or from another boot ended unseen; a
// container never started past the starting window is removed and ended
// unseen too, so nothing starts it later.
func (r *Runtime) observe(ctx context.Context, rec Record) (cmdrun.Result, bool, error) {
	now := r.c.Now()
	run := rec.Run
	if run.ContainerID == "" {
		if recentStart(rec, now) {
			return cmdrun.Result{}, false, nil
		}
		if err := r.removeThisStart(ctx, rec); err != nil {
			return cmdrun.Result{}, false, err
		}
		return r.judged(rec, cmdrun.Lost(now)), true, nil
	}
	pctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, podmanOutputLimit), psTimeout)
	defer cancel()
	res, err := jail.RunGuestBounded(pctx, r.c.Runner, "sh", "-c", observeScript, "_", homesRoot(r.c), rec.Name, run.ContainerID)
	boot, attached, state, ok := parseObserved(res.Stdout)
	if !ok {
		return cmdrun.Result{}, false, fmt.Errorf("podmanrt: command run %q: the guest's boot key could not be read", rec.Name)
	}
	if boot != run.BootID {
		// The guest restarted: podman may show the container exited 0, which
		// is not the command's status.
		return r.judged(rec, cmdrun.Lost(now)), true, nil
	}
	if err != nil {
		perr := &PodmanError{Verb: "inspect", Agent: rec.Name, Code: res.Code, Tail: jail.PodmanErrTail(res.Stderr, ""), Err: err}
		if noSuchContainer(perr) || strings.Contains(strings.ToLower(perr.Tail), "no such object") {
			return r.judged(rec, cmdrun.Lost(now)), true, nil
		}
		return cmdrun.Result{}, false, perr
	}
	var st containerState
	if err := json.Unmarshal([]byte(strings.TrimSpace(state)), &st); err != nil {
		return cmdrun.Result{}, false, fmt.Errorf("podmanrt: command run %q: podman's state does not parse: %w", rec.Name, err)
	}
	switch strings.ToLower(st.Status) {
	case "exited", "stopped":
		if attached == nil && run.Ending == "" && !st.FinishedAt.IsZero() && now.Sub(st.FinishedAt) < attachGrace {
			// The attach records its status once the stream has drained.
			return cmdrun.Result{}, false, nil
		}
		return r.judged(rec, cmdrun.Judge(cmdrun.Seen{ExitCode: st.ExitCode, OOMKilled: st.OOMKilled, StartedAt: st.StartedAt, FinishedAt: st.FinishedAt,
			Timeout: time.Duration(run.TimeoutSeconds) * time.Second, Ending: run.Ending, Attached: attached, StoppedByUser: st.StoppedByUser}, now)), true, nil
	case "created", "initialized", "configured":
		if recentStart(rec, now) {
			return cmdrun.Result{}, false, nil
		}
		if _, err := r.podman(ctx, forceRmTimeout, rec.Name, "rm", "--force", "--time", "10", run.ContainerID); err != nil && !noSuchContainer(err) {
			return cmdrun.Result{}, false, err
		}
		return r.judged(rec, cmdrun.Lost(now)), true, nil
	}
	return cmdrun.Result{}, false, nil
}

// judged is res, or Lever's own ending when it was ending a run that ended
// unseen.
func (r *Runtime) judged(rec Record, res cmdrun.Result) cmdrun.Result {
	if res.EndedBy == cmdrun.EndedLost && rec.Run.Ending != "" {
		return cmdrun.Result{Result: cmdrun.Failed, EndedBy: rec.Run.Ending, FinishedAt: res.FinishedAt}
	}
	if res.EndedBy == cmdrun.EndedOOM {
		res.LimitBytes = rec.MemoryBytes
	}
	return res
}

// finish saves res as rec's result (the first one saved stays) and removes
// its ended container. The result is saved first: a failed removal leaves
// the container for Delete.
func (r *Runtime) finish(ctx context.Context, agent string, res cmdrun.Result) (cmdrun.Result, error) {
	rec, err := r.c.Store.Change(agent, func(rec *Record) error {
		if rec.Run.Result == nil {
			rec.Run.Result = &res
		}
		rec.Desired = DesiredStopped
		return nil
	})
	if err != nil {
		return cmdrun.Result{}, err
	}
	if id := rec.Run.ContainerID; id != "" {
		_, _ = r.podman(cleanupCtx(ctx), forceRmTimeout, agent, "rm", "--force", "--time", "10", id)
	}
	return *rec.Run.Result, nil
}

// commandRecord is agent's record, which must be a command run's.
func (r *Runtime) commandRecord(agent string) (Record, error) {
	rec, ok, err := r.Record(agent)
	if err != nil {
		return Record{}, err
	}
	if !ok {
		return Record{}, fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	if rec.Kind != KindCommand {
		return Record{}, fmt.Errorf("podmanrt: %q is not a command run", agent)
	}
	return rec, nil
}

// SettleCommand reads how command run agent stands and, once it has ended,
// saves its result. done is false while it runs.
func (r *Runtime) SettleCommand(ctx context.Context, agent string) (res cmdrun.Result, done bool, err error) {
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return cmdrun.Result{}, false, err
	}
	defer unlock()
	rec, err := r.commandRecord(agent)
	if err != nil {
		return cmdrun.Result{}, false, err
	}
	if rec.Run.Result != nil {
		return *rec.Run.Result, true, nil
	}
	res, done, err = r.observe(ctx, rec)
	if err != nil || !done {
		return cmdrun.Result{}, false, err
	}
	res, err = r.finish(ctx, agent, res)
	return res, err == nil, err
}

// StopCommand ends command run agent, as ending (cmdrun.EndedDeadline or
// EndedStopped), and returns its result. A run that had ended already keeps
// its own result. The ending is saved before the kill, so a status the kill
// causes is never read as the command's.
func (r *Runtime) StopCommand(ctx context.Context, agent, ending string) (cmdrun.Result, error) {
	if ending != cmdrun.EndedDeadline && ending != cmdrun.EndedStopped {
		return cmdrun.Result{}, fmt.Errorf("podmanrt: invalid ending %q", ending)
	}
	unlock, err := r.lockAgent(ctx, agent)
	if err != nil {
		return cmdrun.Result{}, err
	}
	defer unlock()
	rec, err := r.commandRecord(agent)
	if err != nil {
		return cmdrun.Result{}, err
	}
	if rec.Run.Result != nil {
		return *rec.Run.Result, nil
	}
	res, done, err := r.observe(ctx, rec)
	if err != nil {
		return cmdrun.Result{}, err
	}
	if done {
		return r.finish(ctx, agent, res)
	}
	if rec, err = r.c.Store.Change(agent, func(rec *Record) error {
		if rec.Run.Ending == "" {
			rec.Run.Ending = ending
		}
		return nil
	}); err != nil {
		return cmdrun.Result{}, err
	}
	if rec.Run.ContainerID == "" {
		if err := r.removeThisStart(ctx, rec); err != nil {
			return cmdrun.Result{}, err
		}
		return r.finish(ctx, agent, r.judged(rec, cmdrun.Lost(r.c.Now())))
	}
	if _, err := r.podman(ctx, stopCmdTimeout, agent, "stop", "--time", commandStopTimeout, rec.Run.ContainerID); err != nil && !noSuchContainer(err) {
		return cmdrun.Result{}, err
	}
	res, done, err = r.observe(ctx, rec)
	if err != nil {
		return cmdrun.Result{}, err
	}
	if !done {
		return cmdrun.Result{}, fmt.Errorf("podmanrt: command run %q is still running after its stop", agent)
	}
	return r.finish(ctx, agent, res)
}

// readOutputScript prints the size of head in the output directory of run
// $2 under homes root $1 and, once the attach has written status (the mark
// that the output is whole), the size of tail, else -1; then both, each
// read no further than that size: head may still grow while the run goes
// on.
const readOutputScript = `d=$1/$2/` + commandOutputDir + `; [ -e "$d" ] || [ -L "$d" ] || exit 28; cd -P -- "$d" || exit 1; [ "$(pwd -P)" = "$d" ] || exit 23; ` +
	`[ -f head ] && [ ! -L head ] || exit 24; t=-1; if [ -e status ] || [ -L status ]; then ` +
	`[ -f status ] && [ ! -L status ] && [ -f tail ] && [ ! -L tail ] || exit 24; t=$(wc -c <tail) || exit 1; fi; ` +
	`h=$(wc -c <head) || exit 1; printf '%d %d\n' "$h" "$t"; head -c "$h" head; [ "$t" -lt 0 ] || head -c "$t" tail`

// CommandOutput is command run agent's output: its first cmdrun.OutputKeep
// bytes and its last, with cmdrun.OutputCut between them when the middle
// was dropped. Until the attach marks the output whole, it is the head with
// cmdrun.OutputNotEnded after it, or, for a run that has a result, with
// cmdrun.OutputNotCaptured, after a wait of up to outputWait when the run
// ended within attachGrace. A run with no output directory (it never
// started) has none.
func (r *Runtime) CommandOutput(ctx context.Context, agent string) ([]byte, error) {
	rec, err := r.commandRecord(agent)
	if err != nil {
		return nil, err
	}
	ended := rec.Run.Result != nil
	wait := time.Time{}
	if ended && r.c.Now().Sub(rec.Run.Result.FinishedAt) < attachGrace {
		wait = time.Now().Add(outputWait)
	}
	for {
		head, tail, whole, err := r.readOutput(ctx, agent)
		switch {
		case err != nil || head == nil:
			return nil, err
		case whole:
			return cmdrun.JoinOutput(head, tail), nil
		case !ended:
			return append(head, cmdrun.OutputNotEnded...), nil
		case !time.Now().Before(wait):
			return append(head, cmdrun.OutputNotCaptured...), nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(outputPoll):
		}
	}
}

// readOutput reads agent's output files once: head is nil when there is no
// output directory, and whole is false until the attach marked them so.
func (r *Runtime) readOutput(ctx context.Context, agent string) (head, tail []byte, whole bool, err error) {
	limit := 2*cmdrun.OutputKeep + 64
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, limit), runTimeout)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r.c.Runner, "sh", "-c", readOutputScript, "_", homesRoot(r.c), agent)
	if err != nil {
		if res.Code == 28 {
			return nil, nil, false, nil
		}
		return nil, nil, false, fmt.Errorf("podmanrt: reading the output of %q: %w", agent, err)
	}
	sizes, rest, ok := strings.Cut(res.Stdout, "\n")
	var h, t int
	if _, serr := fmt.Sscanf(sizes, "%d %d", &h, &t); !ok || serr != nil || h < 0 || t < -1 || h > cmdrun.OutputKeep || t > cmdrun.OutputKeep+1 || len(rest) != h+max(t, 0) {
		return nil, nil, false, fmt.Errorf("podmanrt: the output of %q does not read back whole", agent)
	}
	return []byte(rest[:h]), []byte(rest[h:]), t >= 0, nil
}

// commandPhase is a command run's phase: stopped once it has a result or
// its container is down, starting and running as for an agent.
func commandPhase(rec Record, row *psRow, now time.Time) string {
	if rec.Run != nil && rec.Run.Result != nil {
		return agentrt.PhaseStopped
	}
	switch {
	case row != nil && row.State == "running":
		return agentrt.PhaseRunning
	case (row == nil || row.State == "created" || row.State == "initialized") && recentStart(rec, now):
		return phaseStarting
	}
	return agentrt.PhaseStopped
}
