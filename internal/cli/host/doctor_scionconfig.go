package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/jail"
	scionpkg "github.com/stevegeek/lever/internal/scion"
)

// checkScionConfig covers scion's in-tree project configuration directory,
// whose templates, harness-configs and settings scion's broker reads ahead of
// lever's own at every agent start:
//
//   - the project tier in it must be empty (tier: config.App.CheckScionProjectTier),
//     since lever writes nothing there;
//   - the running manager, whose workspace is the whole tree, must hold
//     scion's read-only mount of it (apply.ScionConfigPlan), checked like the
//     manager read-only paths row: the inspect, then live from the guest,
//     never by a program inside the container.
//
// A check that cannot run warns or says "not checked", never passes as held.
func checkScionConfig(ctx context.Context, project, name string, tier func() (bool, error), list agentLister, inspect mountInspector, live liveMountChecker) checkResult {
	const check = "scion project config"
	present, err := tier()
	if err != nil {
		return checkResult{check, false, firstLine(err.Error()), "move what it names out of the tree (lever puts nothing in .scion but its project id), then run `lever apply`"}
	}
	if !present {
		return checkResult{check, true, "no .scion in the tree yet (scion makes it at the first bring-up)", ""}
	}
	const empty = "project tier empty"
	if list == nil || inspect == nil {
		return checkResult{check, true, empty + "; the manager's read-only mount not checked", ""}
	}
	agents, err := list(ctx, project)
	if err != nil {
		return checkResult{check, true, empty + "; the manager's read-only mount not checked (could not list agents): " + firstLine(err.Error()), ""}
	}
	a := scionpkg.FindAgent(agents, name)
	if a == nil {
		return checkResult{check, true, empty + "; the manager's read-only mount not checked (no manager record)", ""}
	}
	ref := a.ContainerID
	if ref == "" {
		ref = jail.ContainerName(hubProjectKey(project), name)
	}
	mounts, err := inspect(ctx, ref)
	switch {
	case errors.Is(err, jail.ErrNoContainer):
		return checkResult{check, true, empty + "; the manager's read-only mount not checked (no manager container)", ""}
	case err != nil:
		return checkResult{check, true, empty + "; the manager's read-only mount not checked (could not inspect the manager container): " + firstLine(err.Error()), ""}
	}
	want := apply.ScionConfigPlan()
	r := managerReadOnlyGaps(ctx, check, project, name, ref, a.ContainerStatus, want, mounts, live)
	switch {
	case !r.ok:
		r.detail += " (scion's mount of its project configuration: without it the manager can write the templates and settings every agent start reads)"
	case r.fix == "":
		r.detail = fmt.Sprintf("%s; %s mounted read-only in %q (checked live from the guest)", empty, want[0].Rel, name)
	}
	return r
}
