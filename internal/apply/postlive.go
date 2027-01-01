package apply

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
)

// The warnings about a manager apply kept running. A start applies the
// config: podman's start checks the tree mounts it was given, and the record
// follows the config (Reshape). A manager kept running keeps what it started
// with, so a config changed since shows only here, and takes effect at its
// next start (`lever stop && lever start`). None of it changes the manager.

// warnKeptManager runs the warnings once the gate passed over a manager
// that was kept running.
func (r *run) warnKeptManager(ctx context.Context, jp string) {
	r.warnManagerTreeMounts(ctx, jp)
	r.warnManagerNestedVirt(ctx, jp)
	r.warnManagerClaude(ctx, jp)
}

// warnManagerClaude: boot applies the manager's claude block only at start, so
// a kept manager holds the values of its last start, removed ones included.
// Silent when they match, when nothing is configured or delivered, and when the
// read fails (the doctor row "claude settings" reports that).
func (r *run) warnManagerClaude(ctx context.Context, jp string) {
	if r.d.ReadClaudeSettings == nil {
		return
	}
	want := r.app.ManagerClaude()
	got, err := r.d.ReadClaudeSettings(ctx, jail.ContainerName(path.Base(jp), r.app.Name))
	if err != nil {
		return
	}
	r.warnManagerStatusLine(got)
	if got.Matches(want) {
		return
	}
	r.d.Log("start-manager: warning: manager %q runs with claude settings %s, but the config sets %s; the config's values take effect at its next start (`lever stop && lever start`). If a start does not change them, the image's lever-agent predates them: rebuild it (`make lever-image`), then run `lever stop && lever start` (a start runs the configured image)",
		r.app.Name, got.Describe(), jail.DescribeClaude(want))
}

// warnManagerStatusLine: status_line, like the claude block, takes effect at
// the manager's next start. Silent for a file boot did not write (no agent
// view switch, which boot writes for every agent) that holds no status line.
func (r *run) warnManagerStatusLine(got jail.ClaudeDelivered) {
	on := r.app.StatusLineOn()
	if got.StatusLine == on || (!got.StatusLine && !got.AgentViewOff) {
		return
	}
	word := map[bool]string{true: "on", false: "off"}
	r.d.Log("start-manager: warning: manager %q runs with lever's status line %s, but the config turns it %s (status_line); the config takes effect at its next start (`lever stop && lever start`). If a start does not change it, the image's lever-agent predates it: rebuild it (`make lever-image`), then run `lever stop && lever start`",
		r.app.Name, word[got.StatusLine], word[on])
}

// TreeMountGaps is how a manager container falls short of its
// manager.read_only plan, each list by tree-relative path:
//
//   - Missing: an entry with no mount; the agent writes it.
//   - Writable: an entry mounted read-write; the agent writes it.
//   - WrongSource: a mount whose source is not that directory of the in-jail
//     tree; it covers something else.
//   - Replaced: the host replaced the directory after the manager was
//     created; the mount covers the old one while a write may land in the
//     new one (live check).
//   - Elsewhere: the kernel records the mount as coming from another place
//     than the tree directory at its path: a symlink stood in the path at
//     start, or the directory was renamed since (live check).
//   - MissingPins: an entry's ancestor with no mount; the agent can rename it
//     away and recreate the protected path writable.
//   - MissingWorkerPins: a worker dir or its ancestor with no mount; the
//     manager can replace it with a link and have that worker mount a
//     protected directory read-write.
type TreeMountGaps struct {
	Missing, Writable, WrongSource, Replaced, Elsewhere, MissingPins, MissingWorkerPins []string
}

// Empty reports whether the container matches the plan.
func (g TreeMountGaps) Empty() bool {
	return len(g.Missing)+len(g.Writable)+len(g.WrongSource)+len(g.Replaced)+len(g.Elsewhere)+len(g.MissingPins)+len(g.MissingWorkerPins) == 0
}

// String words the gaps for a doctor row or an apply warning.
func (g TreeMountGaps) String() string {
	var parts []string
	add := func(paths []string, what string) {
		if len(paths) > 0 {
			parts = append(parts, strings.Join(paths, ", ")+" "+what)
		}
	}
	add(g.Missing, "not mounted read-only: the agent can write it")
	add(g.Writable, "mounted read-write: the agent can write it")
	add(g.WrongSource, "mounted from another source: the mount covers something else")
	add(g.Replaced, "covers another directory than the host has there now: it was replaced on the host after the manager was created, and the mount still covers the old one")
	add(g.Elsewhere, "mounted from another place than the tree's directory there: a symbolic link stood in its path when the container started (the runtime followed it), or it was moved since")
	add(g.MissingPins, "not pinned: the agent can rename it away and recreate a protected path writable")
	add(g.MissingWorkerPins, "(a worker dir) not pinned: the manager can replace it with a symbolic link and have that worker mount a protected directory read-write")
	return strings.Join(parts, "; ")
}

// Stale reports whether any gap is a replaced directory. The operator caused it
// by replacing a protected directory instead of editing it in place, so the fix
// text adds that rule.
func (g TreeMountGaps) Stale() bool { return len(g.Replaced)+len(g.Elsewhere) > 0 }

// gapCaches is the cache dirs among g's read-only gaps: each one the manager
// can write until it restarts.
func gapCaches(g TreeMountGaps, caches []string) []string {
	var out []string
	for _, l := range [][]string{g.Missing, g.Writable, g.WrongSource, g.Replaced, g.Elsewhere} {
		for _, rel := range l {
			if slices.Contains(caches, rel) && !slices.Contains(out, rel) {
				out = append(out, rel)
			}
		}
	}
	return out
}

// ManagerTreeMountGaps compares a manager container's mounts with the read_only
// plan: every planned directory must be mounted at its place in the workspace
// from the same place in the in-jail tree jp, and an entry must be read-only. A
// pin's writability is not checked: being a mount point is what stops it being
// renamed or removed. The live check is LiveTreeMountGaps.
func ManagerTreeMountGaps(jp string, want []config.TreeMount, got []jail.Mount) TreeMountGaps {
	byTarget := make(map[string]jail.Mount, len(got))
	for _, m := range got {
		byTarget[m.Destination] = m
	}
	var g TreeMountGaps
	for _, w := range want {
		m, ok := byTarget[path.Join(agentrt.ContainerWorkspace, w.Rel)]
		switch {
		case !ok && w.ReadOnly:
			g.Missing = append(g.Missing, w.Rel)
		case !ok && w.WorkerPin:
			g.MissingWorkerPins = append(g.MissingWorkerPins, w.Rel)
		case !ok:
			g.MissingPins = append(g.MissingPins, w.Rel)
		case m.Source != path.Join(jp, w.Rel):
			g.WrongSource = append(g.WrongSource, w.Rel)
		case w.ReadOnly && m.RW:
			g.Writable = append(g.Writable, w.Rel)
		}
	}
	return g
}

// LiveMountChecker checks a running container's mounts from the guest.
type LiveMountChecker func(ctx context.Context, ref string, want []jail.LiveMount) ([]jail.LiveMountProblem, error)

// ManagerLivePlan is the tree plan want as the live check reads it: each a tree
// directory over its own place (jail.LiveMount.SelfMount), read-only for an
// entry.
func ManagerLivePlan(jp string, want []config.TreeMount) []jail.LiveMount {
	plan := make([]jail.LiveMount, 0, len(want))
	for _, w := range want {
		plan = append(plan, jail.LiveMount{Target: path.Join(agentrt.ContainerWorkspace, w.Rel), Source: path.Join(jp, w.Rel), ReadOnly: w.ReadOnly, SelfMount: true})
	}
	return plan
}

// LiveTreeMountGaps runs the live half of the tree-plan check on a running
// container, from the guest side: every planned directory a mount point, an
// entry read-only, each covering the directory the host has there now. A mount
// podman lists does not prove that: after the host replaced the directory
// (rename-based deploy, rm -rf and recreate) the mount stays on the old one and
// a write lands in the new one, and an answer from inside the container would
// be the agent's word. Every failure to check is an error, so a check that did
// not run never reads as held.
func LiveTreeMountGaps(ctx context.Context, live LiveMountChecker, jp, ref string, want []config.TreeMount) (TreeMountGaps, error) {
	var g TreeMountGaps
	if len(want) == 0 {
		return g, nil
	}
	problems, err := live(ctx, ref, ManagerLivePlan(jp, want))
	if err != nil {
		return g, err
	}
	byTarget := make(map[string]config.TreeMount, len(want))
	for _, w := range want {
		byTarget[path.Join(agentrt.ContainerWorkspace, w.Rel)] = w
	}
	for _, p := range problems {
		w, ok := byTarget[p.Target]
		if !ok {
			return TreeMountGaps{}, fmt.Errorf("live mount check named %q, which is not in the plan", p.Target)
		}
		switch {
		case p.Reason == jail.LiveMountMissing && w.ReadOnly:
			g.Missing = append(g.Missing, w.Rel)
		case p.Reason == jail.LiveMountMissing && w.WorkerPin:
			g.MissingWorkerPins = append(g.MissingWorkerPins, w.Rel)
		case p.Reason == jail.LiveMountMissing:
			g.MissingPins = append(g.MissingPins, w.Rel)
		case p.Reason == jail.LiveMountWritable:
			g.Writable = append(g.Writable, w.Rel)
		case p.Reason == jail.LiveMountReplaced:
			g.Replaced = append(g.Replaced, w.Rel)
		case p.Reason == jail.LiveMountElsewhere:
			g.Elsewhere = append(g.Elsewhere, w.Rel)
		default:
			return TreeMountGaps{}, fmt.Errorf("live mount check gave an unknown reason for %q", w.Rel)
		}
	}
	return g, nil
}

// ManagerTreeMountsFix is the operator's way out of every gap: a new start
// of the manager, which mounts the plan the config names, and for a replaced
// directory, editing protected directories in place from now on.
func ManagerTreeMountsFix(g TreeMountGaps) string {
	fix := "run `lever stop && lever start`: the next start mounts the plan the config names, and keeps the conversation"
	if g.Stale() {
		fix += "; from then on edit protected directories in place — replacing one on the host (rm -rf and recreate, a rename-based deploy, a git checkout that removes and re-adds it) drops the protection until the next start"
	}
	return fix
}

// warnManagerTreeMounts runs after apply kept a manager running: it holds
// the manager.read_only plan of its last start, which may predate the
// config's, and a protected directory replaced on the host since that start
// is no longer covered. Never fatal (the manager works, only unprotected)
// but loud. The container is live here, so the live check
// (LiveTreeMountGaps) runs too.
func (r *run) warnManagerTreeMounts(ctx context.Context, jp string) {
	want := r.app.ManagerTreeMounts()
	if len(want) == 0 {
		return
	}
	if r.d.InspectContainerMounts == nil || r.d.CheckLiveMounts == nil {
		r.d.Log("start-manager: warning: lever could not inspect manager %q's mounts; run `lever doctor` (row \"manager read-only paths\") to see whether it holds them", r.app.Name)
		return
	}
	ref := jail.ContainerName(path.Base(jp), r.app.Name)
	got, err := r.d.InspectContainerMounts(ctx, ref)
	if err != nil {
		r.d.Log("start-manager: warning: lever could not inspect manager %q's mounts (%v); run `lever doctor` to check", r.app.Name, err)
		return
	}
	gaps := ManagerTreeMountGaps(jp, want, got)
	if gaps.Empty() {
		live, err := LiveTreeMountGaps(ctx, r.d.CheckLiveMounts, jp, ref, want)
		switch {
		case errors.Is(err, jail.ErrForeignNamespace):
			r.d.Log("start-manager: warning: manager %q: %v. Something in the container moved it there to show lever a staged view of its mounts: treat the manager as compromised and recreate it with `lever start --fresh`, without --keep-conversation", r.app.Name, err)
			return
		case err != nil:
			r.d.Log("start-manager: warning: lever could not check manager %q's live mounts from the guest (%v); run `lever doctor` to check", r.app.Name, err)
			return
		}
		gaps = live
	}
	if !gaps.Empty() {
		r.d.Log("start-manager: warning: manager %q does not hold its manager.read_only, shared_folders, template dir_root or template cache protection: %s. To protect them, %s", r.app.Name, gaps, ManagerTreeMountsFix(gaps))
		if caches := gapCaches(gaps, r.app.TemplateCacheDirs()); len(caches) > 0 {
			r.d.Log("start-manager: until then manager %q can write template cache(s) %s, so what they hold is not trusted: once `lever doctor` shows the manager read-only paths green, empty each and fill it again from the host", r.app.Name, strings.Join(caches, ", "))
		}
		if tools := r.toolsOnReadOnly(); len(tools) > 0 {
			r.d.Log("start-manager: the broker does not start tool(s) %s until then: each runs a program from a protected directory, which this manager could have rewritten", strings.Join(tools, ", "))
		}
	}
}

// toolsOnReadOnly names the broker tools whose program relies on
// manager.read_only, sorted; the broker holds them back while the manager lacks
// the mounts (brokerctl.ReadOnlyGuard).
func (r *run) toolsOnReadOnly() []string {
	m, err := r.app.ToolsOnReadOnly()
	if err != nil {
		return nil
	}
	tools := make([]string, 0, len(m))
	for name := range m {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	return tools
}

// warnManagerNestedVirt: a manager kept running holds the /dev/kvm of its
// last start, so one started before nested_virt was on lacks the device, and
// one started while it was on keeps it after it is off. With nested_virt off
// it probes Lima instances only: no other backend can hold the device. Never
// fatal.
func (r *run) warnManagerNestedVirt(ctx context.Context, jp string) {
	on := r.app.NestedVirt
	if !on && r.app.Backend != config.BackendLima {
		return
	}
	if r.d.ProbeContainerDevice == nil {
		if on {
			r.d.Log("start-manager: warning: nested_virt is on and lever could not probe manager %q for /dev/kvm; run `lever doctor` (row \"nested virt\")", r.app.Name)
		}
		return
	}
	has, err := r.d.ProbeContainerDevice(ctx, jail.ContainerName(path.Base(jp), r.app.Name), podmanrt.KVMDevice)
	if err != nil {
		if on {
			r.d.Log("start-manager: warning: nested_virt is on and lever could not probe manager %q for /dev/kvm (%v); run `lever doctor`", r.app.Name, err)
		}
		return
	}
	switch {
	case on && !has:
		r.d.Log("start-manager: warning: nested_virt is on but manager %q has no /dev/kvm; %s", r.app.Name, NestedVirtRecreateFix)
	case !on && has:
		r.d.Log("start-manager: warning: nested_virt is off but the manager %q still has /dev/kvm; %s", r.app.Name, NestedVirtRecreateFix)
	}
}

// NestedVirtRecreateFix is how a manager gains or drops /dev/kvm: its next
// start, which takes the device from the config.
const NestedVirtRecreateFix = "the change applies at its next start: `lever stop && lever start` (the conversation is kept)"
