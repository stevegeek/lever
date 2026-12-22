package podmanrt

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/wire"
)

// Labels on every agent container. lever.instance is what List filters on
// and what makes a container Lever's to remove; lever.record ties the
// container to one record, so a recycled agent's old container is never
// read as the new one's.
const (
	LabelInstance = "lever.instance"
	LabelAgent    = "lever.agent"
	LabelRecord   = "lever.record"
	LabelStart    = "lever.start"
)

// Fixed paths inside the container.
const (
	containerHome     = "/home/lever"
	containerStartDir = "/run/lever"
	bootstrapEnv      = "LEVER_BOOTSTRAP"
	bootstrapPath     = containerStartDir + "/bootstrap.json"
	startEnv          = "LEVER_START"
	startPath         = containerStartDir + "/start.json"
	llmAuthEnv        = "LEVER_LLM_AUTH"
)

// KVMDevice is the device nested virtualization gives the manager: a bind
// of the guest's /dev/kvm to itself, as rootless podman turns --device into
// the same bind. It is a constant, switched by Record.NestedVirt, never a
// path from a record or the config.
const KVMDevice = "/dev/kvm"

// defaultCPUs is the CPU limit of an agent whose record sets none (decision
// 5 of the stage 2 plan): one agent cannot take the whole VM. "0" removes it.
const defaultCPUs = "2"

// stopTimeout leaves init room for its own shutdown: 15 s for the tmux
// server, then a kill of everything.
const stopTimeout = "20"

// imageRE is a container image reference. It cannot start with "-", so it
// can never read as a flag, and holds no space or control character.
var imageRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,511}$`)

// cpuRE is config's resources.cpu notation: cores ("1.5") or millicores
// ("500m").
var cpuRE = regexp.MustCompile(`^([0-9]{1,4}(\.[0-9]{1,3})?|[0-9]{1,7}m)$`)

// checkMountPath refuses a path podman's --mount could misread, or that is
// not plainly one absolute location: it must be absolute and clean, with no
// "," (the option separator), ":" (the -v separator, refused as a second
// layer) and no control character (a line break included). Config validation
// refuses these first; this is the layer at the flag.
func checkMountPath(p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p {
		return fmt.Errorf("mount path %q is not an absolute clean path", p)
	}
	for _, c := range p {
		if c == ',' || c == ':' || c < 0x20 || c == 0x7f {
			return fmt.Errorf("mount path %q holds a character podman could misread", p)
		}
	}
	return nil
}

// within reports whether p is base or below it.
func within(p, base string) bool {
	return p == base || base == "/" || strings.HasPrefix(p, base+"/")
}

// cpusFlag is the --cpus value for a record's CPUs, in cores: the default
// for an empty value, "" (no flag, no limit) for a zero, and an error for
// anything that is not config's notation.
func cpusFlag(cpus string) (string, error) {
	if cpus == "" {
		return defaultCPUs, nil
	}
	if !cpuRE.MatchString(cpus) {
		return "", fmt.Errorf("invalid cpus %q", cpus)
	}
	if m, ok := strings.CutSuffix(cpus, "m"); ok {
		n, err := strconv.ParseInt(m, 10, 64)
		if err != nil {
			return "", fmt.Errorf("invalid cpus %q", cpus)
		}
		if n == 0 {
			return "", nil
		}
		s := strconv.FormatInt(n/1000, 10)
		if frac := n % 1000; frac != 0 {
			s += "." + strings.TrimRight(fmt.Sprintf("%03d", frac), "0")
		}
		return s, nil
	}
	if f, err := strconv.ParseFloat(cpus, 64); err != nil || f == 0 {
		return "", err
	}
	return cpus, nil
}

// recordEnv is the record's env, checked: it may hold only the four values
// a start needs, each with its one valid value. runArgv writes them from
// constants; the record only has to agree. Anything else is refused, so a
// damaged record cannot add a variable to a container.
func recordEnv(rec Record) (skip string, err error) {
	skip = "0"
	for k, v := range rec.Env {
		switch k {
		case bootstrapEnv:
			if v != bootstrapPath {
				return "", fmt.Errorf("env %s must be %s", k, bootstrapPath)
			}
		case startEnv:
			if v != startPath {
				return "", fmt.Errorf("env %s must be %s", k, startPath)
			}
		case llmAuthEnv:
			if v != rec.LLMAuth {
				return "", fmt.Errorf("env %s does not match the record's auth mode", k)
			}
		case agentrt.SkipPermissionsEnv:
			if v != "0" && v != "1" {
				return "", fmt.Errorf("env %s must be 0 or 1", k)
			}
			skip = v
		default:
			return "", fmt.Errorf("env %q is not one a podman agent may carry", k)
		}
	}
	return skip, nil
}

// InputDir is the directory of a spawned agent's workspace that holds its
// input (Record.Input).
const InputDir = "input"

// fixedTargets are the mounts runArgv makes itself. No other mount may land
// on, inside or above one of them.
var fixedTargets = []string{agentrt.ContainerWorkspace, containerHome, containerStartDir}

// cacheMountRoot mirrors config.CacheMountRoot: a mount at or below it is a
// template cache, which only trusted host code writes, so it is read-only.
const cacheMountRoot = "/cache"

// runArgv is podman's argv (without "podman") for one start of rec: a
// podman create, which launch follows with init, the mount check and start.
// workspace is the workspace's resolved guest path (it must lie in the
// tree), and envPath the staged env file: the agent's own path in
// subscription mode, "" in api-key mode. Every value is checked here, and
// each flag's value is one argv element, so nothing in a record can add a
// flag; the image follows "--".
func runArgv(c Config, rec Record, workspace, envPath string) ([]string, error) {
	fail := func(err error) ([]string, error) {
		return nil, fmt.Errorf("podmanrt: start argv for %q: %w", rec.Name, err)
	}
	if err := rec.check(); err != nil {
		return fail(err)
	}
	if rec.StartID == "" {
		return fail(fmt.Errorf("no start id"))
	}
	if !imageRE.MatchString(rec.Image) {
		return fail(fmt.Errorf("invalid image %q", rec.Image))
	}
	if !instanceIDRE.MatchString(c.InstanceID) || !projectRE.MatchString(c.Project) || !uidRE.MatchString(c.UID) {
		return fail(fmt.Errorf("invalid runtime config"))
	}
	if err := checkMountPath(workspace); err != nil {
		return fail(fmt.Errorf("workspace: %w", err))
	}
	if err := checkMountPath(c.Tree); err != nil {
		return fail(fmt.Errorf("tree: %w", err))
	}
	if !within(workspace, c.Tree) {
		return fail(fmt.Errorf("workspace %q is not in the tree", workspace))
	}
	// Only the manager's workspace is the tree itself, and the manager's is
	// never anything else.
	if (rec.Kind == KindManager) != (workspace == c.Tree) {
		return fail(fmt.Errorf("workspace %q: only the manager's workspace is the whole tree", workspace))
	}
	if err := checkGuestHome(c.GuestHome); err != nil {
		return fail(err)
	}
	trees, err := treeMountPlan(c, rec)
	if err != nil {
		return fail(err)
	}
	home, start := homeDir(c, rec.Name), startDir(c, rec.Name)
	for _, p := range []string{home, start} {
		if err := checkMountPath(p); err != nil {
			return fail(err)
		}
	}
	if within(home, c.Tree) || within(c.Tree, home) {
		return fail(fmt.Errorf("the agent's home and the tree overlap"))
	}
	switch rec.LLMAuth {
	case LLMAuthSubscription:
		if want := envFile(c, rec.Name); envPath != want {
			return fail(fmt.Errorf("subscription mode needs the env file %s", want))
		}
	default:
		if envPath != "" {
			return fail(fmt.Errorf("an env file is for subscription mode only"))
		}
	}
	skip, err := recordEnv(rec)
	if err != nil {
		return fail(err)
	}
	if rec.MemoryBytes < 0 {
		return fail(fmt.Errorf("negative memory limit"))
	}
	cpus, err := cpusFlag(rec.CPUs)
	if err != nil {
		return fail(err)
	}
	extra, err := extraMounts(rec.Mounts, start, c.Tree, []string{homesRoot(c), "/run/user/" + c.UID})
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
		// By absolute path: the image's PATH may name a directory of the
		// persisted home first.
		"--entrypoint", wire.AgentInitPath,
		"--stop-signal", "SIGTERM", "--stop-timeout", stopTimeout,
	}
	if rec.Egress == EgressClosed {
		// Also from the bounding set: CAP_NET_ADMIN could change the rules
		// where the container's user namespace owns its network namespace.
		argv = append(argv, "--cap-drop=all")
	}
	if rec.MemoryBytes > 0 {
		argv = append(argv, "--memory", strconv.FormatInt(rec.MemoryBytes, 10))
	}
	if cpus != "" {
		argv = append(argv, "--cpus", cpus)
	}
	argv = append(argv,
		"--env", "HOME="+containerHome, "--env", "USER="+jail.AgentUser, "--env", "LOGNAME="+jail.AgentUser,
		"--env", "PATH="+wire.AgentPATH,
		"--env", bootstrapEnv+"="+bootstrapPath,
		"--env", startEnv+"="+startPath,
		"--env", llmAuthEnv+"="+rec.LLMAuth,
		"--env", agentrt.SkipPermissionsEnv+"="+skip,
	)
	if envPath != "" {
		argv = append(argv, "--env-file", envPath)
	}
	argv = append(argv,
		"--mount", bindMount(workspace, agentrt.ContainerWorkspace, false),
		"--mount", bindMount(home, containerHome, false),
		"--mount", bindMount(start, containerStartDir, true),
	)
	for _, m := range trees {
		argv = append(argv, "--mount", bindMount(m.Source, m.Target, m.ReadOnly))
	}
	for _, m := range extra {
		argv = append(argv, "--mount", bindMount(m.Source, m.Target, m.ReadOnly))
	}
	if rec.NestedVirt {
		argv = append(argv, "--mount", bindMount(KVMDevice, KVMDevice, false))
	}
	return append(argv, "--", rec.Image, "init"), nil
}

// managerTreeMounts is the manager's tree mounts: the record's own.
func managerTreeMounts(rec Record) []TreeMount {
	return rec.TreeMounts
}

// treeMountPlan is the manager's tree mounts as binds: each <tree>/<rel>
// over /workspace/<rel>, sorted by path so a parent comes before its child
// (a string sort puts every path before its extensions). The source is
// computed from the tree here and never stored. A worker's record has none
// (Record.check); a spawned agent's input is bound over itself the same way. The tree, and so every source, must stay clear of the
// run user's home in the guest and its runtime directory.
func treeMountPlan(c Config, rec Record) ([]Mount, error) {
	if rec.Kind != KindManager {
		if len(rec.TreeMounts) > 0 {
			return nil, fmt.Errorf("only the manager has tree mounts")
		}
		if !rec.Input {
			return nil, nil
		}
		m := Mount{Source: path.Join(c.Tree, rec.Workspace, InputDir), Target: path.Join(agentrt.ContainerWorkspace, InputDir), ReadOnly: true}
		if err := checkMountPath(m.Source); err != nil {
			return nil, fmt.Errorf("input: %w", err)
		}
		return []Mount{m}, nil
	}
	// The manager mounts the whole tree read-write, with or without tree
	// mounts: it must not reach the run user's home (every agent's home
	// lies in it) or any start directory.
	for _, g := range []string{c.GuestHome, "/run/user/" + c.UID} {
		if within(c.Tree, g) || within(g, c.Tree) {
			return nil, fmt.Errorf("the tree overlaps %s", g)
		}
	}
	mounts := managerTreeMounts(rec)
	out := make([]Mount, 0, len(mounts))
	for _, t := range mounts {
		if !isLocalClean(t.Rel) || t.Rel == "." {
			return nil, fmt.Errorf("tree mount %q is not a clean tree-relative directory below the tree", t.Rel)
		}
		m := Mount{Source: path.Join(c.Tree, t.Rel), Target: path.Join(agentrt.ContainerWorkspace, t.Rel), ReadOnly: t.ReadOnly}
		if err := checkMountPath(m.Source); err != nil {
			return nil, fmt.Errorf("tree mount: %w", err)
		}
		if err := checkMountPath(m.Target); err != nil {
			return nil, fmt.Errorf("tree mount: %w", err)
		}
		if !strings.HasPrefix(m.Source, c.Tree+"/") || !strings.HasPrefix(m.Target, agentrt.ContainerWorkspace+"/") {
			return nil, fmt.Errorf("tree mount %q leaves the tree", t.Rel)
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b Mount) int { return strings.Compare(a.Target, b.Target) })
	for i := 1; i < len(out); i++ {
		if out[i].Target == out[i-1].Target {
			return nil, fmt.Errorf("two tree mounts at %q", out[i].Target)
		}
	}
	return out, nil
}

// bindMount is a --mount value. Its ro is not recursive: it holds the bind
// itself, and a mount below src on the guest would stay writable inside.
// Every source is a directory of the tree, which has no mount below it.
func bindMount(src, dst string, ro bool) string {
	s := "type=bind,src=" + src + ",dst=" + dst
	if ro {
		s += ",ro"
	}
	return s
}

// extraMounts checks the record's mounts. The start directory may be listed
// (the broker passes the ticket mount), but only exactly as runArgv makes
// it, and it is then dropped as already there. Every other mount must have
// clean paths, a target of its own, and stay clear of the fixed targets: a
// mount over or under /workspace, /home/lever or /run/lever would change
// what the post-start check and init rely on.
//
// Every other source must lie strictly below the tree: an allowlist, since
// the only extra mounts Lever makes are shared folders and template caches,
// which config keeps in the tree, and a denylist misses whatever it did not
// think of. A mount at, over or under /cache must be read-only. No source
// may overlap a guarded directory either (the homes root, the run user's
// runtime directory with every start directory and env file): a damaged
// record must not hand one agent another's home or a token.
func extraMounts(ms []Mount, start, tree string, guarded []string) ([]Mount, error) {
	var out []Mount
	seen := map[string]bool{}
	for _, m := range ms {
		if err := checkMountPath(m.Source); err != nil {
			return nil, err
		}
		if err := checkMountPath(m.Target); err != nil {
			return nil, err
		}
		if m.Target == containerStartDir {
			if m.Source != start || !m.ReadOnly {
				return nil, fmt.Errorf("the mount at %s must be the agent's own start directory, read-only", containerStartDir)
			}
			continue
		}
		if m.Source == tree || !within(m.Source, tree) {
			return nil, fmt.Errorf("mount source %q is not a directory below the tree", m.Source)
		}
		for _, g := range guarded {
			if within(m.Source, g) || within(g, m.Source) {
				return nil, fmt.Errorf("mount source %q overlaps %s", m.Source, g)
			}
		}
		for _, t := range fixedTargets {
			if within(m.Target, t) || within(t, m.Target) {
				return nil, fmt.Errorf("mount target %q overlaps %s", m.Target, t)
			}
		}
		if (within(m.Target, cacheMountRoot) || within(cacheMountRoot, m.Target)) && !m.ReadOnly {
			return nil, fmt.Errorf("mount target %q overlaps %s, where a mount is read-only", m.Target, cacheMountRoot)
		}
		if seen[m.Target] {
			return nil, fmt.Errorf("two mounts at %q", m.Target)
		}
		seen[m.Target] = true
		out = append(out, m)
	}
	return out, nil
}
