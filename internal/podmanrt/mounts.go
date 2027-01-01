package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/jail"
)

// ErrMountMismatch is a started container whose mounts are not the planned
// ones, or whose mounts could not be read. The container was removed.
var ErrMountMismatch = errors.New("podmanrt: the started container's mounts are not the planned ones; it was removed")

// liveMounts and treeMounts are jail.ContainerLiveMounts and
// jail.ContainerMountsFromTree; tests replace them.
var (
	liveMounts = jail.ContainerLiveMounts
	treeMounts = jail.ContainerMountsFromTree
)

// treePlan is the part of the plan whose sources lie in the tree (the
// workspace, and shared folders there), as tree-relative paths. The manager
// writes the tree, so for these the check also requires, by the kernel's
// mount table, that each mount comes from exactly that path on the tree's
// own mount: a parent swapped for a link before podman bound it would pass
// an inode comparison made through the same link.
func treePlan(tree string, want []jail.LiveMount) map[string]string {
	out := map[string]string{}
	for _, w := range want {
		switch {
		case w.Source == tree:
			out[w.Target] = "."
		case within(w.Source, tree):
			out[w.Target] = strings.TrimPrefix(w.Source, tree+"/")
		}
	}
	return out
}

// plannedMounts is what the post-start check expects of one start: the
// workspace, the home, the start directory (read-only), the manager's tree
// mounts, each extra mount of the record and the manager's /dev/kvm, each
// from the source runArgv gave podman. It follows
// runArgv's own reading of the record's mounts.
func plannedMounts(c Config, rec Record, workspace string) ([]jail.LiveMount, error) {
	start := startDir(c, rec.Name)
	extra, err := extraMounts(rec.Mounts, start, c.Tree, []string{homesRoot(c), "/run/user/" + c.UID})
	if err != nil {
		return nil, err
	}
	want := []jail.LiveMount{
		{Target: agentrt.ContainerWorkspace, Source: workspace},
		{Target: containerHome, Source: homeDir(c, rec.Name)},
		{Target: containerStartDir, Source: start, ReadOnly: true},
	}
	trees, err := treeMountPlan(c, rec)
	if err != nil {
		return nil, err
	}
	// The manager's tree mounts: their sources lie in the tree, so treePlan
	// also holds each to its exact path on the tree's own mount.
	for _, m := range trees {
		want = append(want, jail.LiveMount{Target: m.Target, Source: m.Source, ReadOnly: m.ReadOnly})
	}
	for _, m := range extra {
		want = append(want, jail.LiveMount{Target: m.Target, Source: m.Source, ReadOnly: m.ReadOnly})
	}
	if rec.NestedVirt {
		want = append(want, jail.LiveMount{Target: KVMDevice, Source: KVMDevice})
	}
	return want, nil
}

// checkLiveMounts reads the running container id's mounts from the guest's
// kernel, never from inside the container, and compares them with the plan.
// Any problem, and a check that cannot run, is ErrMountMismatch; the caller
// removes the container. Problems carry only jail's fixed reason texts.
func (r *Runtime) checkLiveMounts(ctx context.Context, id string, want []jail.LiveMount) error {
	problems, err := liveMounts(ctx, r.c.Runner, id, want)
	if err != nil {
		return fmt.Errorf("%w: the check could not run: %w", ErrMountMismatch, err)
	}
	if plan := treePlan(r.c.Tree, want); len(plan) > 0 {
		more, err := treeMounts(ctx, r.c.Runner, id, r.c.Tree, plan)
		if err != nil {
			return fmt.Errorf("%w: the check could not run: %w", ErrMountMismatch, err)
		}
		problems = append(problems, more...)
	}
	if len(problems) > 0 {
		parts := make([]string, 0, len(problems))
		for _, p := range problems {
			parts = append(parts, p.Target+" "+p.Reason)
		}
		return fmt.Errorf("%w: %s", ErrMountMismatch, strings.Join(parts, "; "))
	}
	return nil
}
