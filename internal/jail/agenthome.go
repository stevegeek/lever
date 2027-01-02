package jail

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/proc"
)

// A podman agent's home lives in the guest at <homes root>/<agent>/home,
// where the homes root is <run user home>/.lever/agents/<project>: a real
// 0700 directory of the run user, outside the tree. The caller computes
// both from the agent's name and its own config, never from a record. These
// fixed scripts create, resolve and remove a home; each checks with cd -P
// and pwd -P that it acts on exactly the path it was given, with no
// symbolic link anywhere on the way.
//
// ResolveInTree is the guest-side half of the workspace containment check:
// the workspace must resolve inside the tree in the guest, where podman
// binds it, not only on the host.

// ErrEscapesTree is a workspace that resolves outside the tree in the guest.
var ErrEscapesTree = errors.New("resolves outside the tree in the guest")

// Exit statuses of the scripts below. Each maps to fixed text.
const (
	homeExitEscapes  = 20 // the workspace resolves outside the tree
	homeExitNoTree   = 21 // the tree cannot be entered
	homeExitNoDir    = 22 // the workspace cannot be entered
	homeExitMoved    = 23 // a path resolves elsewhere (a symbolic link)
	homeExitNotOwned = 24 // not a real directory of the run user
	homeExitLeft     = 25 // still there after the removal
	homeExitNotChar  = 26 // not a character device
	homeExitNoAccess = 27 // the run user may not read and write the device
)

const (
	homeTimeout       = 30 * time.Second
	homeRemoveTimeout = 3 * time.Minute
	homeOutputLimit   = 4 << 10
)

// resolveInTreeScript prints the workspace's real path, or exits 20 when it
// is not the tree or below it. $1 is the tree, $2 the tree-relative
// workspace; "./" keeps a name that starts with "-" from reading as an
// option of cd.
const resolveInTreeScript = `cd -P -- "$1" 2>/dev/null || exit 21; t=$(pwd -P) || exit 21; ` +
	`cd -P -- "./$2" 2>/dev/null || exit 22; w=$(pwd -P) || exit 22; ` +
	`case "$w" in "$t"|"$t"/*) printf '%s' "$w" ;; *) exit 20 ;; esac`

// ensureAgentHomeScript creates <root>/<agent>/home (new directories 0700),
// requires the root and the agent directory to be real directories of the
// run user, makes them and the root's two parents (~/.lever and
// ~/.lever/agents) 0700, and prints the home's real path, which must be
// the path it was given. $1 is the homes root, $2 the agent.
const ensureAgentHomeScript = `umask 077; r=$1; a=$2; mkdir -p -- "$r/$a/home" || exit 1; ` +
	`for d in "$r" "$r/$a" "$r/$a/home"; do [ -d "$d" ] && [ ! -L "$d" ] && [ -O "$d" ] || exit 24; done; ` +
	`chmod 700 -- "$r/../.." "$r/.." "$r" "$r/$a" || exit 1; ` +
	`cd -P -- "$r/$a/home" || exit 1; h=$(pwd -P) || exit 1; [ "$h" = "$r/$a/home" ] || exit 23; printf '%s' "$h"`

// removeAgentHomeScript removes <root>/<agent> with podman unshare, so files
// a process that was root in the container left behind (owned by a sub-uid
// the run user cannot remove) go too, then confirms they are gone. No root,
// or no agent directory, is nothing to remove. $1 is the homes root, $2 the
// agent.
const removeAgentHomeScript = `r=$1; a=$2; [ -e "$r" ] || [ -L "$r" ] || exit 0; ` +
	`cd -P -- "$r" || exit 1; [ "$(pwd -P)" = "$r" ] || exit 23; ` +
	`[ -e "$a" ] || [ -L "$a" ] || exit 0; ` +
	`podman unshare rm -rf -- "$r/$a" || exit 1; ` +
	`[ ! -e "$r/$a" ] && [ ! -L "$r/$a" ] || exit 25`

// checkGuestDir refuses a guest directory these scripts could misread: it
// must be absolute and clean, not "/", and hold no control character.
func checkGuestDir(what, p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || strings.ContainsFunc(p, isControl) {
		return fmt.Errorf("%s %q is not an absolute clean path", what, p)
	}
	return nil
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f }

func homeCtx(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(proc.WithOutputLimit(ctx, homeOutputLimit), d)
}

// homeExitError maps a script's exit status to fixed text; no guest output
// reaches an error.
func homeExitError(res proc.Result, err error) error {
	switch res.Code {
	case homeExitEscapes:
		return ErrEscapesTree
	case homeExitNoTree:
		return errors.New("the tree cannot be entered in the guest")
	case homeExitNoDir:
		return errors.New("the directory cannot be entered in the guest (missing, or not a directory)")
	case homeExitMoved:
		return errors.New("the path resolves elsewhere in the guest (a symbolic link on the way)")
	case homeExitNotOwned:
		return errors.New("not a real directory of the run user in the guest")
	case homeExitLeft:
		return errors.New("still there after the removal")
	case homeExitNotChar:
		return errors.New("not a character device in the guest")
	case homeExitNoAccess:
		return errors.New("the run user may not read and write it in the guest")
	}
	return err
}

// EnsureAgentHome creates agent's home under homesRoot if needed and
// returns its real path, homesRoot/agent/home. homesRoot must be computed by
// the caller from the run user's home and the project, never read from a
// record.
func EnsureAgentHome(ctx context.Context, r proc.Runner, homesRoot, agent string) (string, error) {
	if err := checkWorkerName(agent); err != nil {
		return "", fmt.Errorf("agent home: %w", err)
	}
	if err := checkGuestDir("homes root", homesRoot); err != nil {
		return "", fmt.Errorf("agent home for %q: %w", agent, err)
	}
	ctx, cancel := homeCtx(ctx, homeTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, r, "sh", "-c", ensureAgentHomeScript, "_", homesRoot, agent)
	if err != nil {
		return "", fmt.Errorf("agent home for %q in the jail: %w", agent, homeExitError(res, err))
	}
	want := path.Join(homesRoot, agent, "home")
	if res.Stdout != want {
		return "", fmt.Errorf("agent home for %q: the jail resolved another path", agent)
	}
	return want, nil
}

// ResolveInTree resolves the tree-relative directory rel in the guest and
// returns its real path, which is the tree or below it. A directory that
// resolves outside the tree (a symbolic link out of it) is ErrEscapesTree.
func ResolveInTree(ctx context.Context, r proc.Runner, tree, rel string) (string, error) {
	if err := checkGuestDir("tree", tree); err != nil {
		return "", fmt.Errorf("resolving %q in the tree: %w", rel, err)
	}
	if !filepath.IsLocal(rel) || path.Clean(rel) != rel || strings.ContainsFunc(rel, isControl) {
		return "", fmt.Errorf("resolving %q in the tree: not a clean tree-relative path", rel)
	}
	ctx, cancel := homeCtx(ctx, homeTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, r, "sh", "-c", resolveInTreeScript, "_", tree, rel)
	if err != nil {
		return "", fmt.Errorf("resolving %q in the tree in the jail: %w", rel, homeExitError(res, err))
	}
	real := res.Stdout
	if !path.IsAbs(real) || path.Clean(real) != real || strings.ContainsFunc(real, isControl) {
		return "", fmt.Errorf("resolving %q in the tree: the jail printed an unusable path", rel)
	}
	return real, nil
}

// checkCharDeviceScript exits 0 when $1 is a character device reached
// through no symbolic link: its directory resolves to itself with cd -P,
// and the last component is not a link. $1 is an absolute clean path that
// is not "/"; "./" keeps a name that starts with "-" from reading as an
// option of test.
const checkCharDeviceScript = `p=$1; d=${p%/*}; [ -n "$d" ] || d=/; b=${p##*/}; ` +
	`cd -P -- "$d" 2>/dev/null || exit 22; [ "$(pwd -P)" = "$d" ] || exit 23; ` +
	`[ ! -L "./$b" ] || exit 23; [ -c "./$b" ] || exit 26`

// checkUsableDeviceScript is checkCharDeviceScript, and the run user may
// read and write the device.
const checkUsableDeviceScript = checkCharDeviceScript + `; [ -r "./$b" ] && [ -w "./$b" ] || exit 27`

// CheckUsableCharDevice is CheckCharDevice, and fails also when the guest's
// run user may not open device for reading and writing.
func CheckUsableCharDevice(ctx context.Context, r proc.Runner, device string) error {
	return checkDevice(ctx, r, checkUsableDeviceScript, device)
}

// CheckCharDevice fails unless device in the guest is a character device
// reached through no symbolic link. The error is fixed text: no guest output
// reaches it.
func CheckCharDevice(ctx context.Context, r proc.Runner, device string) error {
	return checkDevice(ctx, r, checkCharDeviceScript, device)
}

func checkDevice(ctx context.Context, r proc.Runner, script, device string) error {
	if err := checkGuestDir("device", device); err != nil {
		return fmt.Errorf("checking a device: %w", err)
	}
	ctx, cancel := homeCtx(ctx, homeTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, r, "sh", "-c", script, "_", device)
	if err != nil {
		return fmt.Errorf("checking device %s in the jail: %w", device, homeExitError(res, err))
	}
	return nil
}

// RemoveAgentHome removes homesRoot/agent, the agent's home with it, through
// podman unshare, and confirms it is gone. Nothing there is not an error.
func RemoveAgentHome(ctx context.Context, r proc.Runner, homesRoot, agent string) error {
	if err := checkWorkerName(agent); err != nil {
		return fmt.Errorf("removing agent home: %w", err)
	}
	if err := checkGuestDir("homes root", homesRoot); err != nil {
		return fmt.Errorf("removing agent home for %q: %w", agent, err)
	}
	ctx, cancel := homeCtx(ctx, homeRemoveTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, r, "sh", "-c", removeAgentHomeScript, "_", homesRoot, agent)
	if err != nil {
		return fmt.Errorf("removing agent home for %q in the jail: %w", agent, homeExitError(res, err))
	}
	return nil
}

// ContainerMountsFromTree checks, by the kernel's mount tables read from the
// guest (never from inside the container), that each target of want in the
// running container ref is a mount of the guest mount point tree's own
// device whose root is exactly the tree's root joined with want[target], a
// tree-relative path. A mount's root there is the path after every symbolic
// link was resolved, so a parent directory swapped for a link between the
// guest-side resolve and podman's bind shows as another root, which an inode
// comparison through the same link would miss. tree must be a mount point
// in the guest. Problems carry only the fixed LiveMount* texts.
func ContainerMountsFromTree(ctx context.Context, r proc.Runner, ref, tree string, want map[string]string) ([]LiveMountProblem, error) {
	if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
		return nil, fmt.Errorf("checking container mounts: invalid container reference %q", ref)
	}
	if err := checkGuestDir("tree", tree); err != nil {
		return nil, fmt.Errorf("checking container mounts: %w", err)
	}
	if len(want) == 0 {
		return nil, errors.New("checking container mounts: nothing to check")
	}
	for target, rel := range want {
		if !path.IsAbs(target) || !filepath.IsLocal(rel) || path.Clean(rel) != rel || strings.ContainsFunc(target+rel, isControl) {
			return nil, fmt.Errorf("checking container mounts: invalid mount %q from %q", target, rel)
		}
	}
	ctx, cancel := BoundAgentExec(ctx)
	defer cancel()
	pid, err := containerPID(ctx, r, ref)
	if err != nil {
		return nil, err
	}
	if err := checkRuntimeNamespaces(ctx, r, pid); err != nil {
		return nil, err
	}
	res, err := runGuestBounded(ctx, r, "head", "-c", strconv.Itoa(liveMountsMaxOutput), "/proc/"+strconv.Itoa(pid)+"/mountinfo")
	if err != nil || len(res.Stdout) >= liveMountsMaxOutput {
		return nil, errLiveMounts
	}
	inner := parseMountinfo(res.Stdout)
	res, err = runGuestBounded(ctx, r, "head", "-c", strconv.Itoa(liveMountsMaxOutput), "/proc/self/mountinfo")
	if err != nil || len(res.Stdout) >= liveMountsMaxOutput {
		return nil, errLiveMounts
	}
	var dev, root string
	for _, m := range parseMountinfoAll(res.Stdout) {
		if m.point == tree {
			dev, root = m.dev, m.root
		}
	}
	if len(inner) == 0 || dev == "" || root == "" {
		return nil, errLiveMounts
	}
	if err := checkRuntimeNamespaces(ctx, r, pid); err != nil {
		return nil, err
	}
	if again, err := containerPID(ctx, r, ref); err != nil || again != pid {
		return nil, errLiveMounts
	}
	targets := make([]string, 0, len(want))
	for t := range want {
		targets = append(targets, t)
	}
	slices.Sort(targets)
	var problems []LiveMountProblem
	for _, t := range targets {
		o, ok := inner[t]
		switch {
		case !ok:
			problems = append(problems, LiveMountProblem{t, LiveMountMissing})
		case o.dev != dev || o.root == "" || o.root != path.Join(root, want[t]):
			problems = append(problems, LiveMountProblem{t, LiveMountElsewhere})
		}
	}
	return problems, nil
}
