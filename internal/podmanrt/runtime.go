package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

// Config is everything the runtime needs. Every value is Lever's own (the
// config, the state directory, the guest), never an agent's.
type Config struct {
	Runner          proc.Runner // the jail runner, as the run user
	Store           *Store
	InstanceID      string // state.EnsureInstanceID
	Project         string // filepath.Base(jailMount)
	Tree            string // the tree's mount point in the guest
	UID             string // run user uid
	GuestHome       string // run user home in the guest; ResolveGuestHome
	LockDir         string // host: per-agent lifecycle locks
	InstructionsDir string // host: per-agent instructions files
	// Credential returns the subscription token; nil when no agent uses one.
	Credential func() (string, error)
	Now        func() time.Time
	// StallAfter is how long a working agent may go unheard before it reads
	// stalled; 0 is 15 minutes.
	StallAfter time.Duration
}

const defaultStallAfter = 15 * time.Minute

// Runtime runs agents as podman containers in the jail.
type Runtime struct {
	c Config

	// heard is the last time each agent was heard from (any status post,
	// heartbeats included). It is kept in memory only: a heartbeat must not
	// write the records file.
	mu    sync.Mutex
	heard map[string]time.Time
}

var _ agentrt.Runtime = (*Runtime)(nil)

var (
	instanceIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	// projectRE is podman's own container name rule, bounded; the project
	// is half of every container name and a path component of every home.
	projectRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	uidRE     = regexp.MustCompile(`^[0-9]{1,10}$`)
)

// New checks c and returns the runtime. Each value is checked here once,
// because each later becomes part of a podman flag or a guest path.
func New(c Config) (*Runtime, error) {
	switch {
	case c.Runner == nil:
		return nil, errors.New("podmanrt: no runner")
	case c.Store == nil:
		return nil, errors.New("podmanrt: no store")
	case !instanceIDRE.MatchString(c.InstanceID):
		return nil, fmt.Errorf("podmanrt: invalid instance id %q", c.InstanceID)
	case !projectRE.MatchString(c.Project):
		return nil, fmt.Errorf("podmanrt: invalid project name %q", c.Project)
	case !uidRE.MatchString(c.UID):
		return nil, fmt.Errorf("podmanrt: invalid uid %q", c.UID)
	case !filepath.IsAbs(c.LockDir) || !filepath.IsAbs(c.InstructionsDir):
		return nil, fmt.Errorf("podmanrt: lock and instructions directories must be absolute (%q, %q)", c.LockDir, c.InstructionsDir)
	}
	if err := checkMountPath(c.Tree); err != nil {
		return nil, fmt.Errorf("podmanrt: tree: %w", err)
	}
	if err := checkGuestHome(c.GuestHome); err != nil {
		return nil, err
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.StallAfter <= 0 {
		c.StallAfter = defaultStallAfter
	}
	return &Runtime{c: c, heard: map[string]time.Time{}}, nil
}

// guestHomeScript prints the run user's home and nothing else.
const guestHomeScript = `printf %s "$HOME"`

const (
	guestHomeTimeout     = 15 * time.Second
	guestHomeOutputLimit = 4 << 10
)

// ResolveGuestHome reads the run user's home in the guest once, for
// Config.GuestHome. It must be an absolute, clean path with none of
// , : $ ~ or a line break, since it becomes part of mount flags and of the
// fixed scripts that create and remove homes.
func ResolveGuestHome(ctx context.Context, r proc.Runner) (string, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, guestHomeOutputLimit), guestHomeTimeout)
	defer cancel()
	res, err := jail.RunGuestBounded(ctx, r, "sh", "-c", guestHomeScript)
	if err != nil {
		return "", fmt.Errorf("podmanrt: reading the run user's home in the guest: %w", err)
	}
	if len(res.Stdout) > guestHomeOutputLimit {
		return "", errors.New("podmanrt: reading the run user's home in the guest: output too large")
	}
	if err := checkGuestHome(res.Stdout); err != nil {
		return "", err
	}
	return res.Stdout, nil
}

func checkGuestHome(h string) error {
	if err := checkMountPath(h); err != nil || h == "/" || strings.ContainsAny(h, "$~") {
		return fmt.Errorf("podmanrt: unusable guest home %q", h)
	}
	return nil
}

// ContainerName is the agent's container name, <project>--<agent>.
func ContainerName(project, agent string) string { return jail.ContainerName(project, agent) }

// HomesRoot is the directory of this project's agent homes in the guest.
func (r *Runtime) HomesRoot() string { return homesRoot(r.c) }

// HomeDir is agent's home in the guest, mounted at /home/scion. It is
// computed from the name at every use and never stored.
func (r *Runtime) HomeDir(agent string) string { return homeDir(r.c, agent) }

// StartDir is agent's start directory in the guest (the 0700 tmpfs ticket
// directory), mounted read-only at /run/lever.
func (r *Runtime) StartDir(agent string) string { return startDir(r.c, agent) }

// EnvFile is agent's env file in the guest, for subscription mode.
func (r *Runtime) EnvFile(agent string) string { return envFile(r.c, agent) }

func homesRoot(c Config) string {
	return path.Join(c.GuestHome, ".lever", "agents", c.Project)
}

func homeDir(c Config, agent string) string {
	return path.Join(homesRoot(c), agent, "home")
}

func startDir(c Config, agent string) string { return jail.WorkerTicketDir(c.UID, agent) }

func envFile(c Config, agent string) string {
	return "/run/user/" + c.UID + "/lever/env/" + agent + ".env"
}

// Touch records that agent was heard from at at, for the stalled reading. It
// never writes the records file.
func (r *Runtime) Touch(agent string, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if at.After(r.heard[agent]) {
		r.heard[agent] = at
	}
}

func (r *Runtime) lastHeard(agent string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heard[agent]
}

// errNotImplemented marks the lifecycle verbs package 2 of stage 2 fills in.
var errNotImplemented = errors.New("podmanrt: not implemented")

func (r *Runtime) Start(context.Context, agentrt.StartOpts) error { return errNotImplemented }
func (r *Runtime) Resume(context.Context, string, string) error   { return errNotImplemented }
func (r *Runtime) ResumeTask(context.Context, string, string, string) error {
	return errNotImplemented
}
func (r *Runtime) ResumeForce(context.Context, string, string) error { return errNotImplemented }
func (r *Runtime) Stop(context.Context, string, string) error        { return errNotImplemented }
func (r *Runtime) Suspend(context.Context, string, string) error     { return errNotImplemented }
