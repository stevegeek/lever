package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/apply"
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// guardError is a ReadOnlyGuard refusal: fixed text lever composes (never
// container or guest output, which the agent can shape) and a reason class
// the supervisor logs once per change.
type guardError struct{ class, msg string }

func (e *guardError) Error() string { return e.msg }

func guardClass(err error) string {
	var g *guardError
	if errors.As(err, &g) {
		return g.class
	}
	return "other"
}

// readOnlyGuard is the production ReadOnlyGuard. It reads the manager
// container's configured mounts (podman inspect) and requires the whole
// manager.read_only plan (entries read-only, pins in place: a missing pin
// lets the agent move an entry away). Then it checks the running container
// from the guest side (mountinfo and device+inode, no program run inside
// the agent-controlled container): every planned directory a mount point,
// the entries read-only, each covering the directory the host has there
// now. Anything it cannot read, such as no or a stopped container, is a
// refusal, so the tool waits.
func readOnlyGuard(app *config.App, jr proc.Runner, jailMount string) ReadOnlyGuard {
	ref := jail.ContainerName(path.Base(jailMount), app.Name)
	// read_only's own plan: a shared folder does not change what protects a
	// tool under a read_only entry.
	want := app.ReadOnlyEntryMounts()
	return func(ctx context.Context, _ []string) error {
		return checkManagerReadOnly(ctx, app.Name, app.Tree, jailMount, want,
			func(ctx context.Context) ([]jail.Mount, error) { return jail.ContainerMounts(ctx, jr, ref) },
			func(ctx context.Context, live []jail.LiveMount) ([]jail.LiveMountProblem, error) {
				return jail.ContainerLiveMounts(ctx, jr, ref, live)
			})
	}
}

// checkManagerReadOnly has the two reads injected for tests. A planned
// directory missing from the host tree is named as such, not as an
// unreadable mount.
func checkManagerReadOnly(ctx context.Context, name, tree, jailMount string, want []config.TreeMount,
	mounts func(context.Context) ([]jail.Mount, error),
	live func(context.Context, []jail.LiveMount) ([]jail.LiveMountProblem, error)) error {
	got, err := mounts(ctx)
	if err != nil {
		if errors.Is(err, jail.ErrNoContainer) {
			return &guardError{"no-container", fmt.Sprintf("manager %q has no container yet", name)}
		}
		return &guardError{"mounts-unreadable", fmt.Sprintf("lever cannot read manager %q's mounts", name)}
	}
	if gaps := apply.ManagerTreeMountGaps(jailMount, want, got); !gaps.Empty() {
		return &guardError{"gaps:" + gaps.String(), fmt.Sprintf("manager %q does not hold that protection: %s", name, gaps)}
	}
	for _, w := range want {
		if fi, err := os.Stat(filepath.Join(tree, filepath.FromSlash(w.Rel))); err != nil || !fi.IsDir() {
			return &guardError{"missing:" + w.Rel, fmt.Sprintf("the protected directory %q is missing on the host (manager.read_only, shared_folders or a template cache needs it in place; recreate it, or back up and recreate the manager)", w.Rel)}
		}
	}
	problems, err := live(ctx, apply.ManagerLivePlan(jailMount, want))
	switch {
	case errors.Is(err, jail.ErrContainerNotRunning), errors.Is(err, jail.ErrNoContainer):
		return &guardError{"not-running", fmt.Sprintf("manager %q is not running, so lever cannot see its live mounts", name)}
	case errors.Is(err, jail.ErrForeignNamespace):
		return &guardError{"foreign-namespace", fmt.Sprintf("manager %q does not hold that protection: %v", name, jail.ErrForeignNamespace)}
	case err != nil:
		return &guardError{"live-unreadable", fmt.Sprintf("lever cannot read manager %q's live mounts from the guest", name)}
	case len(problems) > 0:
		parts := make([]string, 0, len(problems))
		for _, p := range problems {
			parts = append(parts, strings.TrimPrefix(p.Target, agentrt.ContainerWorkspace+"/")+" "+p.Reason)
		}
		msg := strings.Join(parts, "; ")
		return &guardError{"live:" + msg, fmt.Sprintf("manager %q does not hold that protection: %s", name, msg)}
	}
	return nil
}

// sharedGuard is the check before any worker or spawned agent starts or
// resumes while shared folders or templates are configured: the manager
// container must hold its whole tree plan (the pins over every shared folder
// and its ancestors, the worker dirs, and each template's dir_root
// read-only), read as the tool guard reads it. With no manager container, or a
// stopped one whose configured mounts hold the plan, it passes: a manager
// that is down cannot swap anything. An unreadable mount table is
// ErrSharedCheckUnavailable. nil when neither is configured.
func sharedGuard(app *config.App, jr proc.Runner, jailMount string) func(context.Context) error {
	// Templates too: a manager created before them lacks the read-only
	// dir_root mounts, and could swap a spawned workspace for a link
	// between lever's check and the guest's mount.
	if len(app.SharedFolders) == 0 && len(app.Templates) == 0 {
		return nil
	}
	ref := jail.ContainerName(path.Base(jailMount), app.Name)
	want := app.ManagerTreeMounts()
	return func(ctx context.Context) error {
		err := checkManagerReadOnly(ctx, app.Name, app.Tree, jailMount, want,
			func(ctx context.Context) ([]jail.Mount, error) { return jail.ContainerMounts(ctx, jr, ref) },
			func(ctx context.Context, live []jail.LiveMount) ([]jail.LiveMountProblem, error) {
				return jail.ContainerLiveMounts(ctx, jr, ref, live)
			})
		return sharedGuardDecision(err)
	}
}

// sharedGuardDecision: a manager that is down passes; an unreadable mount
// table is ErrSharedCheckUnavailable (retry); every other refusal stands.
func sharedGuardDecision(err error) error {
	var g *guardError
	if !errors.As(err, &g) {
		return err
	}
	switch g.class {
	case "no-container", "not-running":
		return nil
	case "mounts-unreadable", "live-unreadable":
		return fmt.Errorf("%s: %w", g.msg, broker.ErrSharedCheckUnavailable)
	}
	return err
}
