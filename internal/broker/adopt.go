package broker

import (
	"errors"

	"github.com/stevegeek/lever/internal/agentrt"
)

// AgentAdoption is the runtime record an agent made elsewhere is adopted
// with: the options its create would take, never running.
type AgentAdoption struct {
	Opts    agentrt.StartOpts
	Spawned bool // a spawned agent's record (kind spawned), else a worker's
	Stopped bool // desired stopped, else suspended
	Fresh   bool // the next start is fresh, else it continues the conversation
}

// ErrUnknownAgent is a name Adoptions does not adopt: neither a configured
// worker nor a registered spawned agent that is not destroyed.
var ErrUnknownAgent = errors.New("not a configured worker or a registered spawned agent")

// Adoptions builds adoption records from the broker's own sources: the
// config's workers, the templates and the spawned-agent registry, loaded
// as the broker loads them. The upgrade from 1.x uses it to give each
// agent it moves the record its create would build.
type Adoptions struct {
	workers      *agentRegistry
	project      string
	defaultImage string
}

// NewAdoptions loads the registry from its sources. project is the
// instance project (DispatchConfig.InstanceProject); defaultImage is the
// image a spawned agent whose template is gone gets: the configured one a
// worker with no image of its own runs. "": such an agent is not adopted.
func NewAdoptions(workers []WorkerSpec, templates []TemplateSpec, agents AgentsState, tree, project, defaultImage string) *Adoptions {
	r := newAgentRegistry(workers)
	r.load(templates, agents, tree)
	return &Adoptions{workers: r, project: project, defaultImage: defaultImage}
}

// Known reports whether name is adopted: a configured worker or a
// registered spawned agent that is not destroyed.
func (a *Adoptions) Known(name string) bool {
	if rec, spawned := a.workers.record(name); spawned && rec.State == AgentDestroyed {
		return false
	}
	return a.workers.has(name)
}

// For is the record name gets: from its spec, as its create would build it.
// A spawned agent whose template is gone (or whose workspace is no longer
// where the template puts it) gets a bare record, stopped, that only
// destroy uses; its image is the default, and a stopped record is never
// started by Lever on its own. ErrUnknownAgent: not Known.
func (a *Adoptions) For(name string) (AgentAdoption, error) {
	if !a.Known(name) {
		return AgentAdoption{}, ErrUnknownAgent
	}
	_, spawned := a.workers.record(name)
	spec, _ := a.workers.get(name)
	usable := a.workers.usable(name)
	out := AgentAdoption{Spawned: spawned, Stopped: !usable}
	image := spec.Image
	if image == "" {
		image = a.defaultImage
	}
	if image == "" {
		return AgentAdoption{}, errors.New("it has no image to be adopted with")
	}
	var instructions string
	vols := []agentrt.VolumeMount{}
	env := agentrt.SkipPermissions(spec.SkipRmConfirm)
	env[workerTicketEnv] = workerTicketPath
	if usable {
		var err error
		if instructions, err = readWorkerInstructions(spec); err != nil {
			return AgentAdoption{}, err
		}
		if spec.TicketDir != "" {
			vols, env = workerTicketVolumes(spec)
		}
	}
	out.Opts = agentrt.StartOpts{
		Worker: name, Harness: "claude", Project: a.project,
		WorkspaceSubdir: spec.WorkspaceSubdir, Image: image, Model: spec.Model, APIKey: spec.APIKey,
		Instructions: instructions, Volumes: vols, Env: env,
		Resources: spec.Resources, MessageMode: spec.MessageMode,
	}
	return out, nil
}
