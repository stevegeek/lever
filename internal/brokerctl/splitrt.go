package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend/common"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/state"
)

// scionSide is what the split runtime asks scion: the manager's lifecycle
// and messages, and the hub's event inbox (*scion.Client).
type scionSide interface {
	agentrt.Runtime
	agentrt.Messenger
}

// podmanSide is what the split runtime asks Lever's own runtime
// (*podmanrt.Runtime).
type podmanSide interface {
	agentrt.Runtime
	StartKind(ctx context.Context, o agentrt.StartOpts, kind string) error
	Message(ctx context.Context, o agentrt.MsgOpts) error
}

// ErrWorkersOff is the answer to every worker or spawned agent verb when
// the podman runtime is off (the state directory is inside the tree, so the
// runtime file would be manager-writable).
var ErrWorkersOff = errors.New("workers and spawned agents are off: the state directory is inside the tree, where the manager could rewrite the agent records; move broker.state_dir outside the tree")

// splitRuntime routes by name: the manager stays on scion until stage 3,
// every worker and spawned agent runs on podman. There is no per-agent
// runtime field and no config key: the manager is on scion, nothing else
// is. Stage 3 deletes the type.
type splitRuntime struct {
	manager     scionSide
	managerSlug string
	agents      podmanSide // nil: no podman side; every worker verb is off
	// off is the answer to a worker verb when agents is nil: ErrWorkersOff,
	// or errNoInstance before this state directory had an instance id.
	off error
}

// errNoInstance is the podman side of a state directory with no instance
// id yet: no agent has ever run on podman, so none is listed, and a verb
// waits for `lever up`.
var errNoInstance = errors.New("this instance has not been brought up yet; run `lever up`")

func (s *splitRuntime) offErr() error {
	if s.off != nil {
		return s.off
	}
	return ErrWorkersOff
}

var (
	_ broker.WorkerRuntime  = (*splitRuntime)(nil)
	_ broker.SpawnedStarter = (*splitRuntime)(nil)
)

// List is the manager's scion record, then every podman record. A scion
// record of anything but the manager is dropped: after the migration there
// is none, and before it the broker refuses every worker verb. An error
// from either side is an error, as a hub failure is today.
func (s *splitRuntime) List(ctx context.Context, project string) ([]agentrt.Agent, error) {
	hub, err := s.manager.List(ctx, project)
	if err != nil {
		return nil, err
	}
	var out []agentrt.Agent
	for _, a := range hub {
		if a.Slug == s.managerSlug {
			out = append(out, a)
		}
	}
	if s.agents == nil {
		return out, nil
	}
	pods, err := s.agents.List(ctx, project)
	if err != nil {
		return nil, err
	}
	for _, a := range pods {
		if a.Slug == s.managerSlug {
			// A podman record can never stand for the manager.
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *splitRuntime) podman(agent string) (podmanSide, error) {
	if agent == s.managerSlug {
		return nil, fmt.Errorf("split runtime: %q is the manager, which is not created through the worker runtime", agent)
	}
	if s.agents == nil {
		return nil, s.offErr()
	}
	return s.agents, nil
}

// Start creates a worker on podman. The manager is never created here:
// apply creates it.
func (s *splitRuntime) Start(ctx context.Context, o agentrt.StartOpts) error {
	p, err := s.podman(o.Worker)
	if err != nil {
		return err
	}
	return p.StartKind(ctx, o, podmanrt.KindWorker)
}

// StartSpawned creates a spawned agent on podman.
func (s *splitRuntime) StartSpawned(ctx context.Context, o agentrt.StartOpts) error {
	p, err := s.podman(o.Worker)
	if err != nil {
		return err
	}
	return p.StartKind(ctx, o, podmanrt.KindSpawned)
}

// side is the runtime that holds agent's record.
func (s *splitRuntime) side(agent string) (agentrt.Runtime, error) {
	if agent == s.managerSlug {
		return s.manager, nil
	}
	if s.agents == nil {
		return nil, s.offErr()
	}
	return s.agents, nil
}

func (s *splitRuntime) Resume(ctx context.Context, agent, project string) error {
	rt, err := s.side(agent)
	if err != nil {
		return err
	}
	return rt.Resume(ctx, agent, project)
}

func (s *splitRuntime) ResumeTask(ctx context.Context, agent, project, task string) error {
	rt, err := s.side(agent)
	if err != nil {
		return err
	}
	return rt.ResumeTask(ctx, agent, project, task)
}

func (s *splitRuntime) ResumeForce(ctx context.Context, agent, project string) error {
	rt, err := s.side(agent)
	if err != nil {
		return err
	}
	return rt.ResumeForce(ctx, agent, project)
}

func (s *splitRuntime) Stop(ctx context.Context, agent, project string) error {
	rt, err := s.side(agent)
	if err != nil {
		return err
	}
	return rt.Stop(ctx, agent, project)
}

func (s *splitRuntime) Suspend(ctx context.Context, agent, project string) error {
	rt, err := s.side(agent)
	if err != nil {
		return err
	}
	return rt.Suspend(ctx, agent, project)
}

// Message goes to scion for the manager and for any user: address; every
// other agent's pane is reached through podman.
func (s *splitRuntime) Message(ctx context.Context, o agentrt.MsgOpts) error {
	if strings.HasPrefix(o.To, "user:") {
		return s.manager.Message(ctx, o)
	}
	name := strings.TrimPrefix(o.To, "agent:")
	if name == s.managerSlug {
		return s.manager.Message(ctx, o)
	}
	if s.agents == nil {
		return fmt.Errorf("%w: %w", agentrt.ErrNotDelivered, s.offErr())
	}
	return s.agents.Message(ctx, o)
}

// Inbox is the hub's: the manager's events.
func (s *splitRuntime) Inbox(ctx context.Context, unread bool, project string) ([]agentrt.Event, error) {
	return s.manager.Inbox(ctx, unread, project)
}

// resolveGuestHome is podmanrt.ResolveGuestHome; a test seam.
var resolveGuestHome = podmanrt.ResolveGuestHome

// guestHomeResolveTimeout bounds HostRuntime's one read of the run user's
// home in the guest.
const guestHomeResolveTimeout = 20 * time.Second

// PodmanRuntime builds Lever's own agent runtime for this instance: the
// records file and locks in the state directory, the project from the tree's
// mount point, the guest home read once from the guest, the subscription
// credential from manager.credential_file. uid is the jail's run user. It
// refuses a state directory
// inside the tree (ErrWorkersOff): the records file would be
// manager-writable.
func PodmanRuntime(app *config.App, st state.State, jr proc.Runner, uid, instanceID string) (*podmanrt.Runtime, error) {
	// A state directory lever cannot place counts as inside (fail closed).
	if inside, err := StateInsideTreeErr(app, st); err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrWorkersOff, err)
	} else if inside {
		return nil, ErrWorkersOff
	}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), guestHomeResolveTimeout)
	defer cancel()
	home, err := resolveGuestHome(ctx, jr)
	if err != nil {
		return nil, err
	}
	return podmanrt.New(podmanrt.Config{
		Runner:          jr,
		Store:           store,
		InstanceID:      instanceID,
		Project:         filepath.Base(common.MountDest),
		Tree:            common.MountDest,
		UID:             uid,
		GuestHome:       home,
		LockDir:         st.RuntimeLocks(),
		InstructionsDir: filepath.Dir(st.RuntimeInstructions("x")),
		Credential:      credentialReader(app),
	})
}

// credentialReader reads manager.credential_file at every start of a
// subscription-mode agent; nil when none is configured (such a start is
// then refused by podmanrt).
func credentialReader(app *config.App) func() (string, error) {
	if app.Manager.CredentialFile == "" {
		return nil
	}
	path := app.Manager.CredentialFile
	return func() (string, error) { return apply.ReadCredential(path) }
}

// HostRuntime is the split runtime every host process uses for agents: the
// broker, `lever stop`, `lever doctor` and `lever attach`. The podman side
// is nil, with a nil error, when workers are off (ErrWorkersOff) or when
// instanceID is "" (a host command before the first `lever up`: no agent
// has run on podman); any other failure to build it is an error.
func HostRuntime(app *config.App, st state.State, jr proc.Runner, uid string, sc *scion.Client, instanceID string) (broker.WorkerRuntime, *podmanrt.Runtime, error) {
	if instanceID == "" {
		return &splitRuntime{manager: sc, managerSlug: app.Name, off: errNoInstance}, nil, nil
	}
	pr, err := PodmanRuntime(app, st, jr, uid, instanceID)
	if errors.Is(err, ErrWorkersOff) {
		return &splitRuntime{manager: sc, managerSlug: app.Name, off: err}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return &splitRuntime{manager: sc, managerSlug: app.Name, agents: pr}, pr, nil
}
