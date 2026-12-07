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
// lever's own at every agent start. Its tier must be empty, since lever
// writes nothing there, and the manager, whose workspace is the whole tree,
// must hold scion's read-only mount of it (apply.ScionConfigPlan): that
// mount is the only thing between the manager and the tier. A check that
// cannot run warns or says "not checked", never passes as held. latched
// (brokerctl.ScionConfigLatched) fails the row while the broker holds every
// worker start after one mounted the directory; nil skips it.
func checkScionConfig(ctx context.Context, project, name string, latched func() error, tier func() (bool, error), list agentLister, inspect mountInspector, live liveMountChecker) checkResult {
	const check = "scion project config"
	if latched != nil {
		if err := latched(); err != nil {
			return checkResult{check, false, firstLine(err.Error()), "check the tree's .scion for templates, harness-configs, settings or a project-id lever did not write, and the worker's directory; then run `lever apply`, which clears this once the tree checks out"}
		}
	}
	present, err := tier()
	if err != nil {
		return checkResult{check, false, firstLine(err.Error()), "move what it names out of the tree (lever writes no templates, harness-configs or settings there), then run `lever apply`"}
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
