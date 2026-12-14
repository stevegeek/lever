// Package upgrade1x carries a Lever 1.x install over to 2.0, for the
// separate lever-upgrade-1x tool; lever itself holds no upgrade code. It is
// the only code that still reads scion's hub and scion's files in the VM,
// and only cmd/lever-upgrade-1x imports it.
//
// The flow is manual (docs-site/_guides/upgrade-from-1x.md):
//
//  1. With 1.x still running, Export reads the hub once (the agent records,
//     each login's DMs with the agents) into the bundle, stops the 1.x
//     instance (`lever stop --keep-vm`, so the VM stays up), then saves each
//     agent's conversation and a copy of the hub database into the bundle.
//  2. The operator installs Lever 2.0.
//  3. Import verifies the bundle, moves the agents' homes from scion's
//     paths to 2.0's and writes their records (held), writes the chat
//     history into the local chat store as signed imported rows, removes
//     scion from the VM once the hub database copy on the host is verified,
//     releases the holds and marks the bundle imported. Then `lever up`.
//
// Each step tests its own result first, so a run that stopped anywhere is
// finished by the next, and a step that needs an earlier one refuses.
package upgrade1x

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
	"github.com/stevegeek/lever/internal/upgrade1x/hubauth"
	"github.com/stevegeek/lever/internal/upgrade1x/hubread"
)

// Env is what export and import reach outside the process.
type Env struct {
	App   *config.App
	State state.State
	// Out takes the progress lines.
	Out io.Writer
	// Jail runs commands in the VM as the jail's run user; Root as root.
	Jail, Root proc.Runner
	// JailMount is the tree's mount point in the VM; JailUID the run
	// user's uid.
	JailMount, JailUID string
	// Version is this tool's version, recorded in the backups it saves.
	Version string

	// Export only.
	// Hub is the 1.x hub, as dialled through the jail.
	Hub hubread.Hub
	// GuestClock reads the VM's clock: the hub checks an assertion's times
	// against it.
	GuestClock func(ctx context.Context) (hubauth.Clock, error)
	// StopLever1x stops the 1.x instance and leaves the VM running
	// (`lever stop --keep-vm` with the 1.x binary).
	StopLever1x func(ctx context.Context) error

	// Import only.
	// Runtime is 2.0's agent runtime on this state directory.
	Runtime func() (*podmanrt.Runtime, error)

	Now func() time.Time
}

func (e *Env) logf(format string, args ...any) {
	if e.Out != nil {
		fmt.Fprintf(e.Out, "lever-upgrade-1x: "+format+"\n", args...)
	}
}

func (e *Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Env) check(export bool) error {
	switch {
	case e.App == nil || e.State.Dir == "":
		return errors.New("internal error: no instance")
	case e.Jail == nil || e.JailMount == "":
		return errors.New("internal error: no jail")
	case export && (e.StopLever1x == nil || e.Hub.Target == nil || e.GuestClock == nil):
		return errors.New("internal error: export is not wired")
	case !export && (e.Root == nil || e.Runtime == nil):
		return errors.New("internal error: import is not wired")
	}
	return nil
}

// The 1.x state files that describe the hub. A 1.x install has the first
// two; import removes all of them once scion is gone from the VM, since the
// hub database they describe is gone too.
const (
	hubIdentityFile = "hub-identity.json"
	controllerPAT   = "controller.pat"
	hubAuthKey      = "hub-auth.key"
)

var hubStateFiles = []string{controllerPAT, "controller.pat.json", "remote.pat", "remote.pat.json",
	"remote-role.json", hubIdentityFile, "hub-experiments.json", hubAuthKey}

// hubIdentity is the part of 1.x's hub-identity.json export reads: lever's
// hub project and each remote login's hub user, by lowercased email.
type hubIdentity struct {
	ProjectID string            `json:"project_id"`
	Users     map[string]string `json:"users"`
}

func readHubIdentity(st state.State) (hubIdentity, error) {
	var h hubIdentity
	b, err := fsutil.ReadRegularFile(filepath.Join(st.Dir, hubIdentityFile), 1<<20)
	if err != nil {
		return h, fmt.Errorf("reading %s: %w", hubIdentityFile, err)
	}
	if err := json.Unmarshal(b, &h); err != nil {
		return h, fmt.Errorf("reading %s: %w", hubIdentityFile, err)
	}
	if h.ProjectID == "" {
		return h, fmt.Errorf("%s records no hub project", hubIdentityFile)
	}
	return h, nil
}

func readControllerPAT(st state.State) (string, error) {
	b, err := fsutil.ReadRegularFile(filepath.Join(st.Dir, controllerPAT), 64<<10)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", controllerPAT, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// checkLever1x refuses a state directory that does not hold a 1.x
// install's hub files.
func checkLever1x(st state.State) error {
	id, err := exists(filepath.Join(st.Dir, hubIdentityFile))
	if err != nil {
		return err
	}
	tok, err := exists(filepath.Join(st.Dir, controllerPAT))
	if err != nil {
		return err
	}
	switch {
	case id && tok:
		return nil
	case tok:
		return fmt.Errorf("this 1.x install predates the hub identity record (%s): upgrade it to the latest Lever 1.x and run `lever up` once, then export", hubIdentityFile)
	}
	return fmt.Errorf("this is not a Lever 1.x install: %s holds no %s and %s; there is nothing to export", st.Dir, hubIdentityFile, controllerPAT)
}

// recordsGate is the gate of 2.x's agent records file; "" when there is
// no such file.
func recordsGate(st state.State) (string, error) {
	if ok, err := exists(st.RuntimeAgents()); err != nil || !ok {
		return "", err
	}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		return "", err
	}
	f, err := store.Load()
	if err != nil {
		return "", err
	}
	return f.Migration, nil
}

func safe(s string) string { return termsafe.Sanitize(s) }

func removeIfPresent(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
