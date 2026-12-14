package upgrade1x

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/proc"
)

// What a 1.x install keeps in the guest, and the scripts that read it, move
// it and remove it. Every script runs as `sh -c SCRIPT OP ARGS...`: OP ($0)
// names the operation, and every argument is a lever constant or a name
// checked here, never spliced into the script text.

// Where scion keeps things in the guest (Lever 1.x's layout).
const (
	// scionDir is scion's state directory in the run user's home: its
	// project registrations, the agents' homes and the hub database.
	scionDir = ".scion"
	// scionBin and scionShare are where Lever 1.x installed scion's binary
	// and its web assets, root-owned.
	scionBin   = "/usr/local/bin/scion"
	scionShare = "/usr/local/share/scion"
	// scionNameLabel is the label scion puts on its agents' containers.
	scionNameLabel = "scion.name"
)

// hubDBFiles are the hub database (scion's pkg/config/hub_config.go:
// <scion dir>/hub.db) and the files SQLite may keep beside it.
var hubDBFiles = []string{"hub.db", "hub.db-wal", "hub.db-shm"}

// Operation names ($0 of each script).
const (
	opFindHome      = "lever-upgrade-1x-find-home"
	opMoveHome      = "lever-upgrade-1x-move-home"
	opHubDBHashes   = "lever-upgrade-1x-hub-db-hashes"
	opHubDBRead     = "lever-upgrade-1x-hub-db-read"
	opStopHub       = "lever-upgrade-1x-stop-hub"
	opRemoveScion   = "lever-upgrade-1x-remove-scion-dir"
	opRemoveBinRoot = "lever-upgrade-1x-remove-scion-bin"
)

// Exit statuses of the scripts. Each maps to fixed text.
const (
	exitNoHome      = 10
	exitAmbiguous   = 31
	exitNoRegistry  = 32
	exitNotPlainDir = 33
	exitBothExist   = 34
	exitCrossDevice = 35
	exitNotOwned    = 24
	exitMoved       = 23
	exitLeft        = 25
	exitHubRuns     = 40
)

var (
	errNoHome          = errors.New("scion keeps no home of the agent")
	errHomeAmbiguous   = errors.New("more than one scion registration claims the tree")
	errNoRegistration  = errors.New("no scion registration claims the tree")
	errHomeNotPlainDir = errors.New("scion's home of the agent is a symbolic link or not a directory")
	errHomeBothExist   = errors.New("both scion's home of the agent and its new home exist")
	errHomeCrossDevice = errors.New("scion's home of the agent and its new home are on different filesystems (the move must be a rename)")
	errHubRuns         = errors.New("a scion server still runs in the VM after `scion server stop`")
)

func exitError(res proc.Result, err error) error {
	switch res.Code {
	case exitNoHome:
		return errNoHome
	case exitAmbiguous:
		return errHomeAmbiguous
	case exitNoRegistry:
		return errNoRegistration
	case exitNotPlainDir:
		return errHomeNotPlainDir
	case exitBothExist:
		return errHomeBothExist
	case exitCrossDevice:
		return errHomeCrossDevice
	case exitNotOwned:
		return errors.New("not a real directory of the run user in the guest")
	case exitMoved:
		return errors.New("a path resolves elsewhere in the guest (a symbolic link on the way)")
	case exitLeft:
		return errors.New("still there after the removal")
	case exitHubRuns:
		return errHubRuns
	}
	if err == nil {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	return err
}

// projectSlugShell defines lever_project_slug WS, which prints the slug
// scion gives the workspace WS (its last path element, when that is a
// canonical slug), or fails. Character classes are spelled out, since a
// range can match other letters in some locales.
const projectSlugShell = `lever_project_slug() {
  _lp_s=${1%/}
  _lp_s=${_lp_s##*/}
  case $_lp_s in
    ''|-*|*-|*--*|*[!abcdefghijklmnopqrstuvwxyz0123456789-]*) return 1 ;;
  esac
  [ "${#_lp_s}" -le 63 ] || return 1
  printf '%s\n' "$_lp_s"
}
`

// scionEntryShell defines lever_scion_entry WS, which sets $entry to
// scion's registration of the workspace WS under the run user's home and
// $n to the number of registrations that claim it. The entry is chosen by
// its name (<slug>__<short id>) and its settings' workspace_path, never by
// the tree's project-id, which an agent can rewrite.
const scionEntryShell = `lever_scion_entry() {
home=${HOME:-}
[ -n "$home" ] || { echo "HOME is not set in the jail" >&2; exit 2; }
slug=$(lever_project_slug "$1") || slug=
entry=; n=0
for s in "$home"/.scion/project-configs/*/.scion/settings.yaml; do
  [ -f "$s" ] || continue
  d=${s%/.scion/settings.yaml}; d=${d##*/}
  mine=0
  if [ -n "$slug" ]; then case $d in "$slug"__*) mine=1 ;; esac; fi
  if [ "$mine" = 0 ]; then
    wp=$(grep -E '^workspace_path:' "$s" 2>/dev/null | head -1 | sed 's/^workspace_path:[[:space:]]*//')
    [ "$wp" = "$1" ] && mine=1
  fi
  if [ "$mine" = 1 ]; then entry=${s%/settings.yaml}; n=$((n+1)); fi
done
}
`

// findHomeScript prints scion's home of agent $2 for the workspace $1, or
// exits exitNoHome (no home, or one that is a link or not a directory),
// exitAmbiguous or exitNoRegistry.
var findHomeScript = `set -u
` + projectSlugShell + scionEntryShell + `lever_scion_entry "$1"
[ "$n" -le 1 ] || exit ` + fmt.Sprint(exitAmbiguous) + `
[ "$n" -eq 1 ] || exit ` + fmt.Sprint(exitNoRegistry) + `
h=$entry/agents/$2/home
[ -d "$h" ] && [ ! -L "$h" ] || exit ` + fmt.Sprint(exitNoHome) + `
printf '%s' "$h"
`

// moveHomeScript moves agent $2's home from scion's path (for the workspace
// $1) to $3, <homes root>/<agent>/home, once:
//   - scion's home is a link or not a directory: refused;
//   - it exists and so does the destination: refused;
//   - it exists: renamed with mv -T, after checking both sides are on one
//     filesystem, so the move is a rename and never a copy that could stop
//     halfway; prints 0;
//   - it does not and the destination does: already moved; prints 1;
//   - neither: the destination is created empty, 0700; prints 2.
//
// No registration, or two, is refused: "no registration" is a lookup that
// failed, not a home that is gone. Last, in every case, the home's .scion
// (the agent's hub token) is removed through podman unshare, since a
// process that was root in the container may own files there, and its
// absence is confirmed. A run that stopped anywhere is finished by the
// next.
var moveHomeScript = `set -u
` + projectSlugShell + scionEntryShell + `ws=$1; agent=$2; dest=$3
lever_scion_entry "$ws"
[ "$n" -le 1 ] || exit ` + fmt.Sprint(exitAmbiguous) + `
[ "$n" -eq 1 ] || exit ` + fmt.Sprint(exitNoRegistry) + `
src=$entry/agents/$agent/home
parent=${dest%/*}; root=${parent%/*}
umask 077
mkdir -p -- "$parent" || exit 1
for d in "$root" "$parent"; do [ -d "$d" ] && [ ! -L "$d" ] && [ -O "$d" ] || exit ` + fmt.Sprint(exitNotOwned) + `; done
chmod 700 -- "$root/../.." "$root/.." "$root" "$parent" || exit 1
cd -P -- "$parent" || exit 1; [ "$(pwd -P)" = "$parent" ] || exit ` + fmt.Sprint(exitMoved) + `
if [ -L "$src" ]; then exit ` + fmt.Sprint(exitNotPlainDir) + `; fi
if [ -e "$src" ]; then
  [ -d "$src" ] || exit ` + fmt.Sprint(exitNotPlainDir) + `
  if [ -e "$dest" ] || [ -L "$dest" ]; then exit ` + fmt.Sprint(exitBothExist) + `; fi
  sd=$(stat -c %d -- "$src") || exit 1; pd=$(stat -c %d -- "$parent") || exit 1
  [ "$sd" = "$pd" ] || exit ` + fmt.Sprint(exitCrossDevice) + `
  mv -T -- "$src" "$dest" || exit 1
  r=0
elif [ -L "$dest" ]; then
  exit ` + fmt.Sprint(exitMoved) + `
elif [ -e "$dest" ]; then
  r=1
else
  mkdir -m 700 -- "$dest" || exit 1
  r=2
fi
[ -d "$dest" ] && [ ! -L "$dest" ] && [ -O "$dest" ] || exit ` + fmt.Sprint(exitNotOwned) + `
cd -P -- "$dest" || exit 1; [ "$(pwd -P)" = "$dest" ] || exit ` + fmt.Sprint(exitMoved) + `
if [ -e .scion ] || [ -L .scion ]; then podman unshare rm -rf -- "$dest/.scion" || exit 1; fi
[ ! -e "$dest/.scion" ] && [ ! -L "$dest/.scion" ] || exit ` + fmt.Sprint(exitLeft) + `
printf '%s' "$r"
`

// hubDBHashesScript prints "NAME SHA256" for each hub database file that
// exists as a regular file; any other kind of file there fails.
var hubDBHashesScript = `set -u
cd -P -- "$HOME/` + scionDir + `" 2>/dev/null || exit 0
for f in ` + strings.Join(hubDBFiles, " ") + `; do
  if [ -L "$f" ] || { [ -e "$f" ] && [ ! -f "$f" ]; }; then echo "$f is not a regular file" >&2; exit 1; fi
  [ -f "$f" ] || continue
  h=$(sha256sum < "$f") || exit 1
  printf '%s %s\n' "$f" "${h%% *}"
done
`

// hubDBReadScript prints hub database file $1 as base64 on one line.
var hubDBReadScript = `set -u
f="$HOME/` + scionDir + `/$1"
[ -f "$f" ] && [ ! -L "$f" ] || exit ` + fmt.Sprint(exitNoHome) + `
base64 < "$f" | tr -d '\n'
`

// stopHubScript stops scion's server, when its binary is still there, and
// waits until no process runs the binary.
var stopHubScript = `set -u
b=` + scionBin + `
running() {
  for d in /proc/[0-9]*; do
    e=$(readlink "$d/exe" 2>/dev/null) || continue
    case $e in "$b"|"$b (deleted)") return 0 ;; esac
  done
  return 1
}
[ -x "$b" ] && "$b" server stop >/dev/null 2>&1
i=0
while running; do
  i=$((i+1)); [ "$i" -le 20 ] || exit ` + fmt.Sprint(exitHubRuns) + `
  sleep 1
done
exit 0
`

// removeScionScript removes scion's state directory from the run user's
// home (refusing one that is a symbolic link) through podman unshare (an agent's files there may belong to a
// sub-uid), and confirms it is gone.
var removeScionScript = `set -u
d="$HOME/` + scionDir + `"
[ ! -L "$d" ] || exit ` + fmt.Sprint(exitMoved) + `
if [ -e "$d" ]; then podman unshare rm -rf -- "$d" || exit 1; fi
[ ! -e "$d" ] && [ ! -L "$d" ] || exit ` + fmt.Sprint(exitLeft) + `
`

// removeBinScript removes scion's binary and shared files, as root.
var removeBinScript = `set -u
rm -f -- ` + scionBin + ` || exit 1
rm -rf -- ` + scionShare + ` || exit 1
[ ! -e ` + scionBin + ` ] && [ ! -L ` + scionBin + ` ] && [ ! -e ` + scionShare + ` ] || exit ` + fmt.Sprint(exitLeft) + `
`

const (
	guestTimeout     = 2 * time.Minute
	hubDBReadTimeout = 20 * time.Minute
	// maxHubDB bounds one hub database file copied to the host.
	maxHubDB = 2 << 30
)

// guestOutputLimit bounds what a guest command may print, unless its
// caller set a limit of its own (proc.WithOutputLimit).
const guestOutputLimit = 64 << 10

// boundOutput is ctx with guestOutputLimit when it carries no limit.
func boundOutput(ctx context.Context) context.Context {
	if _, ok := proc.OutputLimit(ctx); ok {
		return ctx
	}
	return proc.WithOutputLimit(ctx, guestOutputLimit)
}

// runScript runs script in the guest; its output is bounded (boundOutput).
func runScript(ctx context.Context, r proc.Runner, d time.Duration, script, op string, args ...string) (proc.Result, error) {
	ctx, cancel := context.WithTimeout(boundOutput(ctx), d)
	defer cancel()
	res, err := r.Run(ctx, nil, "sh", append([]string{"-c", script, op}, args...)...)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	return res, err
}

var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func checkGuestDir(what, p string) error {
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || strings.ContainsFunc(p, func(c rune) bool { return c < 0x20 || c == 0x7f }) {
		return fmt.Errorf("%s %q is not an absolute clean path", what, p)
	}
	return nil
}

// findScionHome is scion's home of agent for the workspace ws; errNoHome
// when there is none.
func findScionHome(ctx context.Context, r proc.Runner, ws, agent string) (string, error) {
	if !agentNameRE.MatchString(agent) {
		return "", fmt.Errorf("%q is not an agent name", agent)
	}
	res, err := runScript(ctx, r, guestTimeout, findHomeScript, opFindHome, ws, agent)
	if err != nil {
		return "", exitError(res, err)
	}
	h := strings.TrimSpace(res.Stdout)
	if err := checkGuestDir("scion's home", h); err != nil {
		return "", err
	}
	return h, nil
}

// homeMove says what moveHome found and did.
type homeMove int

const (
	homeMoved homeMove = iota
	homeAlreadyMoved
	homeCreatedEmpty
)

// moveHome moves agent's home from scion's path to dest (moveHomeScript).
func moveHome(ctx context.Context, r proc.Runner, ws, agent, dest string) (homeMove, error) {
	if !agentNameRE.MatchString(agent) {
		return 0, fmt.Errorf("%q is not an agent name", agent)
	}
	if err := checkGuestDir("tree", ws); err != nil {
		return 0, err
	}
	if err := checkGuestDir("destination", dest); err != nil {
		return 0, err
	}
	if path.Base(dest) != "home" || path.Base(path.Dir(dest)) != agent || strings.Count(dest, "/") < 5 {
		return 0, fmt.Errorf("destination %q is not <homes root>/%s/home", dest, agent)
	}
	res, err := runScript(ctx, r, 5*time.Minute, moveHomeScript, opMoveHome, ws, agent, dest)
	if err != nil {
		return 0, fmt.Errorf("moving the home of %s: %w", agent, exitError(res, err))
	}
	switch strings.TrimSpace(res.Stdout) {
	case "0":
		return homeMoved, nil
	case "1":
		return homeAlreadyMoved, nil
	case "2":
		return homeCreatedEmpty, nil
	}
	return 0, fmt.Errorf("moving the home of %s: the jail printed no result", agent)
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// hubDBHashes are the hub database files in the guest, name to sha256.
func hubDBHashes(ctx context.Context, r proc.Runner) (map[string]string, error) {
	res, err := runScript(ctx, r, 10*time.Minute, hubDBHashesScript, opHubDBHashes)
	if err != nil {
		return nil, fmt.Errorf("reading the hub database in the VM: %w", exitError(res, err))
	}
	out := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if l == "" {
			continue
		}
		name, sum, ok := strings.Cut(l, " ")
		if !ok || !isHubDBFile(name) || !sha256RE.MatchString(sum) {
			return nil, errors.New("reading the hub database in the VM: an unexpected answer")
		}
		out[name] = sum
	}
	return out, nil
}

func isHubDBFile(name string) bool {
	for _, f := range hubDBFiles {
		if f == name {
			return true
		}
	}
	return false
}

// readHubDBFile copies one hub database file from the guest.
func readHubDBFile(ctx context.Context, r proc.Runner, name string) ([]byte, error) {
	if !isHubDBFile(name) {
		return nil, fmt.Errorf("%q is not a hub database file", name)
	}
	ctx = proc.WithOutputLimit(ctx, maxHubDB/3*4+16)
	res, err := runScript(ctx, r, hubDBReadTimeout, hubDBReadScript, opHubDBRead, name)
	if err != nil {
		return nil, fmt.Errorf("copying %s from the VM: %w", name, exitError(res, err))
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(res.Stdout))
	if err != nil {
		return nil, fmt.Errorf("copying %s from the VM: %w", name, err)
	}
	return b, nil
}

// scionContainer is one of scion's containers in the VM (it carries the
// scion.name label): its id, its state and the agent it ran.
type scionContainer struct{ id, state, name string }

// live reports a state with a process in it.
func (c scionContainer) live() bool {
	switch c.state {
	case "created", "configured", "exited", "stopped":
		return false
	}
	return true
}

var containerIDRE = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

// scionContainers lists scion's containers, running or not.
func scionContainers(ctx context.Context, r proc.Runner) ([]scionContainer, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 1<<20), guestTimeout)
	defer cancel()
	res, err := r.Run(ctx, nil, "podman", "ps", "--all", "--no-trunc", "--filter", "label="+scionNameLabel,
		"--format", `{{.ID}} {{.State}} {{index .Labels "`+scionNameLabel+`"}}`)
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	if err != nil {
		return nil, fmt.Errorf("listing scion's containers in the VM: %w", err)
	}
	var out []scionContainer
	for _, l := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		if l == "" {
			continue
		}
		f := strings.Fields(l)
		if len(f) < 2 || !containerIDRE.MatchString(f[0]) {
			return nil, errors.New("listing scion's containers in the VM: an unexpected answer")
		}
		c := scionContainer{id: f[0], state: strings.ToLower(f[1])}
		if len(f) > 2 {
			c.name = f[2]
		}
		out = append(out, c)
	}
	return out, nil
}

// removeScionContainers removes every one of scion's containers (they
// carry the agents' old names, which 2.0's containers take) and confirms
// none is left.
func removeScionContainers(ctx context.Context, r proc.Runner) error {
	rows, err := scionContainers(ctx, r)
	if err != nil || len(rows) == 0 {
		return err
	}
	ids := make([]string, 0, len(rows))
	for _, c := range rows {
		ids = append(ids, c.id)
	}
	rctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 64<<10), 5*time.Minute)
	res, err := r.Run(rctx, nil, "podman", append([]string{"rm", "--force", "--time", "10", "--"}, ids...)...)
	cancel()
	if err == nil && res.Code != 0 {
		err = fmt.Errorf("exit status %d", res.Code)
	}
	if err != nil {
		return fmt.Errorf("removing scion's containers in the VM: %w", err)
	}
	if rows, err = scionContainers(ctx, r); err != nil {
		return err
	}
	if len(rows) > 0 {
		return fmt.Errorf("%d of scion's containers are still in the VM after their removal", len(rows))
	}
	return nil
}
