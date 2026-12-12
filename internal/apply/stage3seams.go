package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/scion/layout"
)

// Stage 3 seams. The manager moved onto podman in this package (stage 3,
// package 2); its callers in internal/brokerctl (package 3) and
// internal/cli/host (package 4) still name what the scion lifecycle needed.
// What they name is kept here, read by nothing in this package, so the
// build holds until those packages drop it. The four packages ship in one
// release; this file goes with the last of them. The other seams are
// ManagerTokenReset, ManagerRequest.HealBudget, ManagerResult.MountsUnverified,
// PlanOpts.FreshWithoutConversation and the last block of Deps.

// UnattendedSession is a seam (brokerctl.BeginUnattendedSession, package
// 4): lever starts no manager fresh on its own any more.
type UnattendedSession struct {
	Refused error
	Begin   func() (commit func() error, err error)
}

// GuestBoot is a seam (brokerctl.GuestBootFor, package 3): the record and
// podman tell a dead container apart from a live one, with no boot id.
type GuestBoot interface {
	Current(ctx context.Context) (string, error)
	Recorded() (string, error)
	Record(id string) error
}

// StaleContainerOps is a seam (jail.ContainerJanitor in the deps, packages
// 3 and 4): podmanrt removes the manager's containers itself.
type StaleContainerOps interface {
	State(ctx context.Context, ref string) (jail.ContainerState, error)
	Remove(ctx context.Context, id string) error
}

// ErrStopUnconfirmed is a seam (lever conversation new, package 4): a stop
// of a record with no container is one file write, so it is never returned.
var ErrStopUnconfirmed = errors.New("the manager's stop is unconfirmed")

// KindCredential and KindAgentTemplate are seams (the progress lines,
// package 4): Plan emits neither step any more.
const (
	KindCredential    StepKind = "credential"
	KindAgentTemplate StepKind = "agent-template"
)

// StopClaimManualFix is a seam (lever doctor, package 4): no hub claim holds
// the manager any more.
func StopClaimManualFix(ref string) string {
	return "the manager no longer starts through the hub; run `lever up` (" + ref + ")"
}

// NoConversationInLog is a seam (lever doctor, package 4): lever-agent
// passes --continue only when a transcript exists, so claude never refuses
// for want of one.
func NoConversationInLog(string) bool { return false }

// ScionConfigPlan, ManagerStaleTreeMounts and StaleTreeMounts are seams
// (lever doctor, package 4): the manager on podman has no scion mount, and
// its record follows the config, so no mount outlives it.

// ScionConfigPlan is the mount scion itself makes in the manager (whose
// workspace is the whole tree): the project configuration directory
// read-only over its own place (pkg/runtime/common.go,
// workspaceProjectConfigMount). It is what keeps the manager from writing
// the templates and settings scion's broker reads at every agent start.
// Checked with ManagerTreeMountGaps and LiveTreeMountGaps like lever's own
// plan; never added to the manager's volumes, since scion makes it.
func ScionConfigPlan() []config.TreeMount {
	return []config.TreeMount{{Rel: layout.ProjectMarker, ReadOnly: true}}
}

// StaleTreeMounts is how a manager container's tree mounts outlive the config:
// scion keeps a record's volumes for life and a resume recreates the container
// from them. Each list is by tree-relative path:
//
//   - Gone: the host directory behind the mount no longer exists, or a symlink
//     now stands in its path (lever does not follow it; see treePathLinked).
//     podman cannot recreate the container, or would mount whatever the link
//     points at, so the resume is refused.
//   - DroppedReadOnly: an entry no longer in manager.read_only, still mounted
//     read-only until a fresh create.
//   - DroppedPins: a pin the plan no longer has, still mounted over itself, so
//     the directory cannot be renamed or removed from inside the container.
//
// An entry added to the config is a TreeMountGaps Missing gap instead.
type StaleTreeMounts struct {
	Gone, DroppedReadOnly, DroppedPins []string
}

// Empty reports whether the container mounts nothing the config dropped.
func (s StaleTreeMounts) Empty() bool {
	return len(s.Gone)+len(s.DroppedReadOnly)+len(s.DroppedPins) == 0
}

// The paths come from the container's inspect or the hub record, text lever
// does not control, so String bounds them.
const (
	maxStalePaths     = 10
	maxStalePathBytes = 120
)

// String quotes each path (%q escapes every control character) after a cut to
// maxStalePathBytes, and stops each list at maxStalePaths.
func (s StaleTreeMounts) String() string {
	var parts []string
	add := func(paths []string, what string) {
		if len(paths) == 0 {
			return
		}
		var safe []string
		for i, p := range paths {
			if i == maxStalePaths {
				safe = append(safe, fmt.Sprintf("and %d more", len(paths)-maxStalePaths))
				break
			}
			if len(p) > maxStalePathBytes {
				p = strings.ToValidUTF8(p[:maxStalePathBytes], "") + "…"
			}
			safe = append(safe, strconv.Quote(p))
		}
		parts = append(parts, strings.Join(safe, ", ")+" "+what)
	}
	add(s.Gone, "mounted by the manager record but no longer on the host (missing, or replaced by a symbolic link lever does not follow): podman cannot recreate the container from it, so the next resume fails or would mount what the link points at")
	add(s.DroppedReadOnly, "still mounted read-only although no longer in manager.read_only (the record keeps its mounts until a fresh create)")
	add(s.DroppedPins, "still pinned (mounted over itself) although the config no longer asks for it (the record keeps its mounts until a fresh create)")
	return strings.Join(parts, "; ")
}

// Fix is the operator's way out: recreate a gone directory or start fresh; a
// dropped mount goes only with a fresh create.
func (s StaleTreeMounts) Fix() string {
	const fresh = "run `lever up --fresh --keep-conversation` (it recreates the manager with the mounts the config names now and keeps its conversation; plain `--fresh` starts a new one; both back the old one up first)"
	if len(s.Gone) > 0 {
		return "recreate each missing directory on the host as a real directory (an empty one is enough; replace a symbolic link with one) and run the command again; or, to drop the mounts, " + fresh
	}
	return "keep these directories until the next fresh create (a missing one blocks the resume); to drop the mounts now, " + fresh
}

// ManagerStaleTreeMounts finds the tree directories lever mounted over
// themselves (treeSelfMount) that the current read_only plan no longer has, or
// whose host directory under tree is gone. Any other mount is not lever's and
// is skipped. scion's own read-only mount of its project configuration
// (ScionConfigPlan) has the same shape and counts as planned.
func ManagerStaleTreeMounts(jp, tree string, want []config.TreeMount, got []jail.Mount) StaleTreeMounts {
	planned := make(map[string]bool, len(want)+1)
	for _, w := range append(ScionConfigPlan(), want...) {
		planned[w.Rel] = true
	}
	var s StaleTreeMounts
	for _, m := range got {
		rel, ok := treeSelfMount(jp, m)
		if !ok {
			continue
		}
		linked, err := treePathLinked(tree, rel)
		switch {
		case linked, errors.Is(err, os.ErrNotExist):
			s.Gone = append(s.Gone, rel)
		case planned[rel]:
		case m.RW:
			s.DroppedPins = append(s.DroppedPins, rel)
		default:
			s.DroppedReadOnly = append(s.DroppedReadOnly, rel)
		}
	}
	slices.Sort(s.Gone)
	slices.Sort(s.DroppedReadOnly)
	slices.Sort(s.DroppedPins)
	return s
}

// treePathLinked reports whether any component of rel under tree is a
// symlink, using Lstat one component at a time. It never follows a link on the
// host: the tree is agent-writable, and a link could point at a path whose stat
// blocks (a macOS autofs path such as /net/<host>/x) or anywhere outside the
// tree, which a resume would then mount into the manager. The error is the
// first Lstat's (os.ErrNotExist for a missing component).
func treePathLinked(tree, rel string) (bool, error) {
	p := tree
	for _, part := range strings.Split(rel, "/") {
		p = filepath.Join(p, part)
		fi, err := os.Lstat(p)
		if err != nil {
			return false, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}

// treeSelfMount reports whether m is a tree directory mounted over its own
// place in the workspace (the shape managerTreeVolumes creates), and its
// tree-relative path.
func treeSelfMount(jp string, m jail.Mount) (string, bool) {
	rel, ok := strings.CutPrefix(m.Destination, agentrt.ContainerWorkspace+"/")
	if !ok || rel == "" || path.Clean(rel) != rel || rel == ".." || strings.HasPrefix(rel, "../") || strings.HasPrefix(rel, "/") {
		return "", false
	}
	return rel, m.Source == path.Join(jp, rel)
}
