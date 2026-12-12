package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/apply"
	"github.com/stevegeek/lever/internal/backend/common"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
)

// ErrStateInTree refuses Lever's agent runtime when the state directory is
// inside the tree: the manager mounts the tree read-write, so it could
// rewrite the agent records there.
var ErrStateInTree = errors.New("the state directory is inside the tree, where the manager could rewrite the agent records; move broker.state_dir outside the tree")

// resolveGuestHome is podmanrt.ResolveGuestHome; a test seam.
var resolveGuestHome = podmanrt.ResolveGuestHome

// guestHomeResolveTimeout bounds HostRuntime's one read of the run user's
// home in the guest.
const guestHomeResolveTimeout = 20 * time.Second

// HostRuntime is the agent runtime every host process uses: the broker,
// lever up, stop, doctor, attach and the conversation commands. It holds
// every agent's record, the manager's included: the records file and locks
// in the state directory, the project from the tree's mount point, the
// guest home read once from the guest, the subscription credential from
// manager.credential_file. uid is the jail's run user.
//
// nil with ErrStateInTree when the state directory is inside the tree (or
// cannot be placed: fail closed); nil with a nil error before the first
// lever up (instanceID "": no agent has run yet).
func HostRuntime(app *config.App, st state.State, jr proc.Runner, uid, instanceID string) (*podmanrt.Runtime, error) {
	if inside, err := StateInsideTreeErr(app, st); err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrStateInTree, err)
	} else if inside {
		return nil, ErrStateInTree
	}
	if instanceID == "" {
		return nil, nil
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

// brokerRuntime is the podman runtime as the broker drives it: Start makes
// a worker's record, StartSpawned a spawned agent's. Neither can make the
// manager's: podmanrt refuses kind manager outside StartManager, and the
// broker refuses the manager's name before it starts anything.
type brokerRuntime struct{ *podmanrt.Runtime }

var (
	_ broker.WorkerRuntime  = brokerRuntime{}
	_ broker.SpawnedStarter = brokerRuntime{}
)

// BrokerRuntime wraps pr for the broker's worker and spawned-agent verbs.
func BrokerRuntime(pr *podmanrt.Runtime) broker.WorkerRuntime { return brokerRuntime{pr} }

// StartSpawned creates a spawned agent.
func (r brokerRuntime) StartSpawned(ctx context.Context, o agentrt.StartOpts) error {
	return r.StartKind(ctx, o, podmanrt.KindSpawned)
}

// errNoHubToken answers managerVerbs.ResetAuth: no agent holds a hub token.
var errNoHubToken = errors.New("no agent holds a hub token; there is nothing to reset")

// managerVerbs is a TEMPORARY SEAM (stage 3, package 3): apply's
// ManagerRuntime still names scion's ResumeForce and ResetAuth until
// package 2 replaces it with the podman verbs (StartManager, Reshape,
// LastExit). Then this type goes and managerDeps wires the runtime itself.
type managerVerbs struct{ *podmanrt.Runtime }

// ResumeForce is Resume: podman starts a record in phase error again on a
// plain resume.
func (m managerVerbs) ResumeForce(ctx context.Context, agent, project string) error {
	return m.Resume(ctx, agent, project)
}

// ResetAuth refuses: there is no hub token to reset.
func (managerVerbs) ResetAuth(context.Context, string, string) error { return errNoHubToken }

var _ apply.ManagerRuntime = managerVerbs{}

// managerRecord reports the manager's record for apply.Deps.ManagerRecord:
// whether one exists and whether its next start is a fresh session. A
// record of any other kind under the manager's name is an error (fail
// closed), never a manager.
func managerRecord(pr *podmanrt.Runtime, name string) func() (exists, nextFresh bool, err error) {
	return func() (bool, bool, error) {
		rec, ok, err := pr.Record(name)
		if err != nil || !ok {
			return false, false, err
		}
		if rec.Kind != podmanrt.KindManager {
			return false, false, fmt.Errorf("the record named %q is of kind %q, not the manager's; lever does not run it as the manager", name, rec.Kind)
		}
		return true, rec.NextStart == podmanrt.NextFresh, nil
	}
}
