// Package apply turns an application config into an ordered bring-up plan and
// executes it. The plan is pure so the bring-up contract is testable without a
// live stack.
package apply

import "github.com/stevegeek/lever/v2/internal/config"

// StepKind names a bring-up operation. The constants below are the complete
// set; run.step has a case for each and errors on any other value. Values are
// the step names printed by `lever apply --dry-run`.
type StepKind string

const (
	KindBrokerUp  StepKind = "broker-up"
	KindLoadImage StepKind = "load-image"
	// KindBuildImage builds a template's image from its image_build recipe in
	// the jail, on top of the manager's image (buildimage.go). Plan emits one per
	// such template, after the load-image steps.
	KindBuildImage StepKind = "build-image"
	// KindMintManagerBootstrap mints the manager's enrolment ticket and
	// stages it in the manager's start directory in the guest (see
	// Deps.StageManagerTicket).
	KindMintManagerBootstrap StepKind = "mint-manager-bootstrap"
	KindStartManager         StepKind = "start-manager"
	// KindRemoteProxy daemonizes `lever remote serve` (see Deps.StartRemoteProxy).
	// Plan emits it only when remote is enabled, after the manager. Stopping
	// a stale proxy when remote is disabled is Run's job, not this step's.
	KindRemoteProxy StepKind = "remote-proxy"
	// KindWorkerAutostart resumes or starts one worker that sets autostart,
	// through the broker's operator socket (see Deps.AutostartWorker). Plan
	// emits one per such worker, last. A failure warns and never fails the
	// run.
	KindWorkerAutostart StepKind = "worker-autostart"
)

// Step is one named bring-up operation. TarPath is set on load-image steps
// only: the host archive the image ships in, or "" when the image comes from
// the host docker store.
type Step struct {
	Kind    StepKind
	Target  string
	TarPath string
	// Template is the template a build-image step builds for.
	Template string
}

type PlanOpts struct {
	// BrokerOnly reduces the plan to broker-up and mint-manager-bootstrap, for
	// the VM-level acceptance gate that drives lever-agent directly in the VM.
	// It starts no manager.
	BrokerOnly bool
	// Fresh carries `lever start --fresh` into the start-manager step: a present
	// manager record, whatever its phase, is deleted with its home (after the
	// conversation backup) and the manager created anew.
	Fresh bool
	// Attach says the caller attaches the operator to the manager once Run
	// returns: start-manager's gate for a manager it created then ends as soon
	// as claude's tmux pane is alive, and the caller checks the manager after
	// the detach (CheckManagerAfterDetach). A resume's gate still waits for
	// claude's session start.
	Attach bool
}

var brokerOnlyKinds = map[StepKind]bool{
	KindBrokerUp:             true,
	KindMintManagerBootstrap: true,
}

// Plan returns the ordered bring-up for an app. Order is load-bearing: images
// must be loaded before the manager starts. Run
// overlaps broker-up and load-image with later steps (see waitsFor). The jail
// itself is not a step: it is up before Run can be called.
func Plan(a *config.App, opts PlanOpts) []Step {
	steps := []Step{{Kind: KindBrokerUp}}
	// Worker images must be loaded now: they cannot be pulled under the egress
	// allowlist. Validate has already refused one ref from two different
	// archives. A ref named both with and without an archive loads from the
	// archive whatever the declaration order.
	seen := map[string]int{}
	addLoad := func(img, tar string) {
		if img == "" {
			return
		}
		if i, ok := seen[img]; ok {
			if steps[i].TarPath == "" {
				steps[i].TarPath = tar
			}
			return
		}
		seen[img] = len(steps)
		steps = append(steps, Step{Kind: KindLoadImage, Target: img, TarPath: tar})
	}
	addLoad(a.ManagerImage(), a.ManagerImageTarPath())
	for _, g := range a.Workers {
		addLoad(a.WorkerImage(g), a.WorkerImageTarPath(g))
	}
	var builds []Step
	for _, t := range a.Templates {
		if t.ImageBuild != nil {
			// Built in the jail, not loaded: there is no host image or archive.
			builds = append(builds, Step{Kind: KindBuildImage, Target: t.ImageBuild.Ref, Template: t.Name})
			continue
		}
		g := t.Worker(t.Name)
		addLoad(a.WorkerImage(g), a.WorkerImageTarPath(g))
	}
	// After every load: a build starts from the manager's image.
	steps = append(steps, builds...)
	// The enrol ticket is minted just before spawn so its TTL cannot run out.
	steps = append(steps, Step{Kind: KindMintManagerBootstrap, Target: a.Tree})
	steps = append(steps, Step{Kind: KindStartManager, Target: a.Name})
	if a.RemoteEnabled() {
		steps = append(steps, Step{Kind: KindRemoteProxy})
	}
	// Last: each can wait minutes for a worker, and nothing waits on them.
	for _, g := range a.Workers {
		if g.Autostart {
			steps = append(steps, Step{Kind: KindWorkerAutostart, Target: g.Name})
		}
	}
	if opts.BrokerOnly {
		filtered := steps[:0:0]
		for _, s := range steps {
			if brokerOnlyKinds[s.Kind] {
				filtered = append(filtered, s)
			}
		}
		return filtered
	}
	return steps
}
