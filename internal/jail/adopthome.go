package jail

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/stevegeek/lever/internal/convbackup"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion/projectmarker"
)

// AdoptResult says what AdoptScionHome found and did.
type AdoptResult int

const (
	// HomeMoved: scion's home of the agent was renamed to the destination.
	HomeMoved AdoptResult = iota
	// HomeAlreadyMoved: no scion home, and the destination exists (an
	// earlier run moved it).
	HomeAlreadyMoved
	// HomeCreatedEmpty: neither existed; the destination was created empty,
	// so the agent's next start must be fresh.
	HomeCreatedEmpty
)

func (r AdoptResult) String() string {
	switch r {
	case HomeMoved:
		return "moved"
	case HomeAlreadyMoved:
		return "already moved"
	case HomeCreatedEmpty:
		return "created empty"
	}
	return "unknown"
}

// Refusals of AdoptScionHome. Each leaves scion's home where it was.
var (
	ErrScionHomeAmbiguous   = errors.New("more than one scion registration claims the tree")
	ErrScionNoRegistration  = errors.New("no scion registration claims the tree")
	ErrScionHomeNotPlainDir = errors.New("scion's home of the agent is a symbolic link or not a directory")
	ErrHomeBothExist        = errors.New("both scion's home of the agent and its new home exist")
	ErrHomeCrossDevice      = errors.New("scion's home of the agent and its new home are on different filesystems (the move must be a rename)")
)

// Exit statuses of adoptScionHomeScript, beside the shared homeExit ones.
const (
	adoptExitAmbiguous   = 31
	adoptExitNoRegistry  = 32
	adoptExitNotPlainDir = 33
	adoptExitBothExist   = 34
	adoptExitCrossDevice = 35
)

// adoptScionHomeScript moves an agent's home from scion's path to Lever's,
// once. $1 is the tree (the workspace scion registered), $2 the agent, $3
// the destination, <homes root>/<agent>/home. scion's home is found as
// convbackup finds it (by the registration's name and settings, never the
// tree's project-id), and a tree that two registrations claim, or none, is
// refused: with a hub record on file, "no registration" is a lookup that
// failed, not a home that is gone, and reading it as gone would let the hub
// delete that follows remove the real home.
//
// The destination's parents are made 0700 real directories of the run user
// (as ensureAgentHomeScript does). Then:
//   - scion's home is a link or not a directory: refused;
//   - it exists and so does the destination: refused;
//   - it exists: renamed with mv -T, after checking both sides are on one
//     filesystem, so the move is a rename and never a copy that could stop
//     halfway; prints 0;
//   - it does not and the destination does: already moved; prints 1;
//   - neither: the destination is created empty, 0700; prints 2.
//
// Last, in every case, the home's .scion (the agent's hub token and scion's
// staged secret files) is removed through podman unshare, since a process
// that was root in the container may own files there, and its absence is
// confirmed. Each step tests its own result first, so a run that stopped
// anywhere is finished by the next.
var adoptScionHomeScript = `set -u
` + projectmarker.ProjectShell + convbackup.ScionEntryShell + `ws=$1; agent=$2; dest=$3
lever_scion_entry "$ws"
[ "$n" -le 1 ] || exit ` + fmt.Sprint(adoptExitAmbiguous) + `
[ "$n" -eq 1 ] || exit ` + fmt.Sprint(adoptExitNoRegistry) + `
src=$entry/agents/$agent/home
parent=${dest%/*}; root=${parent%/*}
umask 077
mkdir -p -- "$parent" || exit 1
for d in "$root" "$parent"; do [ -d "$d" ] && [ ! -L "$d" ] && [ -O "$d" ] || exit ` + fmt.Sprint(homeExitNotOwned) + `; done
chmod 700 -- "$root/../.." "$root/.." "$root" "$parent" || exit 1
cd -P -- "$parent" || exit 1; [ "$(pwd -P)" = "$parent" ] || exit ` + fmt.Sprint(homeExitMoved) + `
if [ -L "$src" ]; then exit ` + fmt.Sprint(adoptExitNotPlainDir) + `; fi
if [ -e "$src" ]; then
  [ -d "$src" ] || exit ` + fmt.Sprint(adoptExitNotPlainDir) + `
  if [ -e "$dest" ] || [ -L "$dest" ]; then exit ` + fmt.Sprint(adoptExitBothExist) + `; fi
  sd=$(stat -c %d -- "$src") || exit 1; pd=$(stat -c %d -- "$parent") || exit 1
  [ "$sd" = "$pd" ] || exit ` + fmt.Sprint(adoptExitCrossDevice) + `
  mv -T -- "$src" "$dest" || exit 1
  r=0
elif [ -L "$dest" ]; then
  exit ` + fmt.Sprint(homeExitMoved) + `
elif [ -e "$dest" ]; then
  r=1
else
  mkdir -m 700 -- "$dest" || exit 1
  r=2
fi
[ -d "$dest" ] && [ ! -L "$dest" ] && [ -O "$dest" ] || exit ` + fmt.Sprint(homeExitNotOwned) + `
cd -P -- "$dest" || exit 1; [ "$(pwd -P)" = "$dest" ] || exit ` + fmt.Sprint(homeExitMoved) + `
if [ -e .scion ] || [ -L .scion ]; then podman unshare rm -rf -- "$dest/.scion" || exit 1; fi
[ ! -e "$dest/.scion" ] && [ ! -L "$dest/.scion" ] || exit ` + fmt.Sprint(homeExitLeft) + `
printf '%s' "$r"
`

// AdoptScionHome moves agent's home from scion's path in the guest to dest,
// <homes root>/<agent>/home, which the caller computes from the name and its
// own config. tree is the tree's mount point in the guest, the workspace
// scion registered. See adoptScionHomeScript for what each case does; every
// refusal leaves scion's home where it was, and errors carry fixed text
// only.
func AdoptScionHome(ctx context.Context, r proc.Runner, tree, agent, dest string) (AdoptResult, error) {
	if err := checkWorkerName(agent); err != nil {
		return 0, fmt.Errorf("adopting scion's home: %w", err)
	}
	if err := checkGuestDir("tree", tree); err != nil {
		return 0, fmt.Errorf("adopting scion's home of %q: %w", agent, err)
	}
	if err := checkGuestDir("destination", dest); err != nil {
		return 0, fmt.Errorf("adopting scion's home of %q: %w", agent, err)
	}
	// dest is <root>/<agent>/home under a root at least two levels deep, so
	// the script's chmod of the root's two parents stays inside the run
	// user's home.
	if path.Base(dest) != "home" || path.Base(path.Dir(dest)) != agent || strings.Count(dest, "/") < 5 {
		return 0, fmt.Errorf("adopting scion's home of %q: destination %q is not <homes root>/%s/home", agent, dest, agent)
	}
	ctx, cancel := homeCtx(ctx, homeRemoveTimeout)
	defer cancel()
	res, err := runGuestBounded(ctx, r, "sh", "-c", adoptScionHomeScript, "_", tree, agent, dest)
	if err != nil {
		return 0, fmt.Errorf("adopting scion's home of %q in the jail: %w", agent, adoptExitError(res, err))
	}
	switch res.Stdout {
	case "0":
		return HomeMoved, nil
	case "1":
		return HomeAlreadyMoved, nil
	case "2":
		return HomeCreatedEmpty, nil
	}
	return 0, fmt.Errorf("adopting scion's home of %q: the jail printed no result", agent)
}

func adoptExitError(res proc.Result, err error) error {
	switch res.Code {
	case adoptExitAmbiguous:
		return ErrScionHomeAmbiguous
	case adoptExitNoRegistry:
		return ErrScionNoRegistration
	case adoptExitNotPlainDir:
		return ErrScionHomeNotPlainDir
	case adoptExitBothExist:
		return ErrHomeBothExist
	case adoptExitCrossDevice:
		return ErrHomeCrossDevice
	}
	return homeExitError(res, err)
}
