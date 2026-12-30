// Package podmanrt is Lever's own agent runtime: workers and spawned agents
// run as plain podman containers in the jail, with their desired state kept
// on the host in one records file. It implements agentrt.Runtime. The
// manager is one record of kind manager, made and reshaped only by apply
// (manager.go).
package podmanrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/cmdrun"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/hostledger"
)

// FileVersion is the only records file version this code reads or writes.
const FileVersion = 1

// Migration gate values (File.Migration). The gate is per agent:
//
//   - pending: no migration has read the hub yet. Every agent waits.
//   - partial: a migration read the hub. Only the agents in File.Unmoved
//     wait; every other agent works.
//   - done: no agent waits.
const (
	MigrationPending = "pending"
	MigrationPartial = "partial"
	MigrationDone    = "done"
)

// Record kinds.
const (
	KindWorker  = "worker"
	KindSpawned = "spawned"
	KindManager = "manager"
	// KindCommand is a command run (command.go): one fixed command in a
	// container started once, with no agent, no home and no credential.
	KindCommand = "command"
)

// managerWorkspace is the manager's Record.Workspace: the tree itself. No
// other kind may hold it.
const managerWorkspace = "."

// Desired states (Record.Desired).
const (
	DesiredRunning   = "running"
	DesiredSuspended = "suspended"
	DesiredStopped   = "stopped"
)

// Next start modes (Record.NextStart).
const (
	NextContinue = "continue"
	NextFresh    = "fresh"
)

// File is the whole records file, <state>/runtime/agents.json.
type File struct {
	Version   int    `json:"version"`
	Migration string `json:"migration"`
	// Unmoved are the agents the hub still holds that the migration has not
	// adopted. Only a partial gate has any.
	Unmoved []string `json:"unmoved,omitempty"`
	Agents  []Record `json:"agents"`
}

// Record is one agent's desired state. Everything that shapes a worker's or
// a spawned agent's container (image, workspace, mounts, env, limits, model)
// is fixed at create; only a recycle (delete, then create)
// changes it. The manager's shape follows the config instead: Reshape
// rewrites it before apply resumes the manager. The home and the
// workspace's guest path are never stored: they are computed from the name
// and the config at every use, so a damaged record cannot aim a mount or a
// removal. No secret is ever stored here.
type Record struct {
	Name        string            `json:"name"`
	ID          string            `json:"id"`   // 16 random bytes, hex; new at every create
	Kind        string            `json:"kind"` // KindWorker | KindSpawned | KindManager | KindCommand
	Image       string            `json:"image"`
	ImageID     string            `json:"image_id,omitempty"` // podman's id of Image when Reimage last set it
	Workspace   string            `json:"workspace"`          // tree-relative directory; "." for the manager only
	Mounts      []Mount           `json:"mounts"`             // extra binds: the start directory, shared folders and template caches
	Env         map[string]string `json:"env"`                // non-secret container env
	Model       string            `json:"model,omitempty"`
	MemoryBytes int64             `json:"memory_bytes,omitempty"`
	CPUs        string            `json:"cpus,omitempty"` // "1.5", "500m"; empty: the default; "0": no limit
	Desired     string            `json:"desired"`
	NextStart   string            `json:"next_start"`
	StartID     string            `json:"start_id,omitempty"` // nonce of the last podman run
	StartedAt   time.Time         `json:"started_at,omitzero"`
	Activity    string            `json:"activity,omitempty"`
	ActivityAt  time.Time         `json:"activity_at,omitzero"`
	CreatedAt   time.Time         `json:"created_at"`
	TreeMounts  []TreeMount       `json:"tree_mounts,omitempty"` // manager only
	NestedVirt  bool              `json:"nested_virt,omitempty"` // manager only: /dev/kvm
	// Egress is "" (as the jail is) or EgressClosed: the container's own
	// network rules, installed at every start (egress.go). Never the
	// manager's. Fixed at create but for CloseEgress, which only closes.
	Egress string `json:"egress,omitempty"`
	// SealedID is the container whose closed rules were last proven in
	// place. A running container with another id is not known to be closed.
	SealedID string `json:"sealed_id,omitempty"`
	// Input (a spawned agent's only): its workspace's InputDir is the input
	// its spawner named, bound over itself read-only at every start.
	Input bool `json:"input,omitempty"`
	// HubDeletePending (manager only): lever-upgrade-1x import adopted this
	// record while the 1.x install still holds the manager's, and with it a
	// credential that works. No start is made until the import confirms
	// that record gone and clears it (ReleaseManagerHold).
	HubDeletePending bool `json:"hub_delete_pending,omitempty"`
	// Command and Run are a command run's (KindCommand) only.
	Command []string `json:"command,omitempty"`
	Run     *Run     `json:"run,omitempty"`
	// OldLLMAuth is the auth mode in a record from an older lever. It has no
	// effect on a start. Load keeps only oldTokenMode, which put the
	// subscription token in the container: it stays until that container is
	// gone (oldtoken.go).
	OldLLMAuth string `json:"llm_auth,omitempty"`
	// SameAccount: the agent was in oldTokenMode, and the broker now pays
	// with that subscription's token (Config.OAuthToken). Its conversation
	// then carries on without Claude Code's question about the account
	// (accountQuestionOff). Set once, by the upgrade alone (oldtoken.go).
	SameAccount bool `json:"same_account,omitempty"`
}

// Run is a command run's own state.
type Run struct {
	// TimeoutSeconds is podman's --timeout for it.
	TimeoutSeconds int64 `json:"timeout_seconds"`
	// ContainerID and BootID are its container and the guest's boot, saved
	// before the start: a container seen in another boot did not run to its
	// end under Lever's eyes.
	ContainerID string `json:"container_id,omitempty"`
	BootID      string `json:"boot_key,omitempty"`
	// Ending is cmdrun.EndedDeadline or EndedStopped once Lever began to end
	// it.
	Ending string `json:"ending,omitempty"`
	// Result is set once, when the run has ended; it is never started again.
	Result *cmdrun.Result `json:"result,omitempty"`
}

// TreeMount is one directory of the manager.read_only plan, mounted over its
// own place in the workspace: read-only for an entry, read-write for a pin.
// Its source is computed as <tree>/<Rel> at every start and never stored.
type TreeMount struct {
	Rel      string `json:"rel"` // tree-relative, clean, never "."
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Mount is one extra bind mount: Source is a guest path, Target the path in
// the container.
type Mount struct {
	Source   string `json:"source"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

var (
	ErrNoRecord         = errors.New("podmanrt: no record")
	ErrExists           = errors.New("podmanrt: the agent already has a record")
	ErrBusy             = fmt.Errorf("podmanrt: %w", agentrt.ErrAgentBusy)
	ErrNameTaken        = errors.New("podmanrt: a container lever did not make has the agent's name")
	ErrMigrationPending = fmt.Errorf("podmanrt: %w", agentrt.ErrMigrationPending)
)

// maxFileBytes caps a read of the records file. A few hundred agents fit in
// a small fraction of it; a larger file is damage, not data.
const maxFileBytes = 8 << 20

// nameRE mirrors config.nameRE (and jail's worker ticket name): the name
// becomes a path component in the guest and the host, and part of the
// container name.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// CheckName refuses anything that is not a valid agent name.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("podmanrt: invalid agent name %q", name)
	}
	return nil
}

// hexIDRE is a record id or a start id: 16 random bytes, hex.
var hexIDRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Store is the records file and its lock. Every change is load, modify, save
// under an exclusive flock, written to a temp file and renamed: the broker is
// not the only writer (lever stop, lever doctor and apply run in other
// processes). Reads take no lock; the rename keeps them whole.
type Store struct {
	path, lockPath string
}

// OpenStore names the records file and its lock, creating their directory
// 0700. It reads nothing: an absent file is valid until a change writes it.
func OpenStore(path, lockPath string) (*Store, error) {
	if !filepath.IsAbs(path) || !filepath.IsAbs(lockPath) {
		return nil, fmt.Errorf("podmanrt: store paths must be absolute (%q, %q)", path, lockPath)
	}
	for _, d := range []string{filepath.Dir(path), filepath.Dir(lockPath)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("podmanrt: store directory: %w", err)
		}
	}
	return &Store{path: path, lockPath: lockPath}, nil
}

// Load reads the file. An absent file is Version 1 with the migration
// pending. A file that does not parse or check is an error, and nothing ever
// replaces it with an empty one: losing the records would lose track of
// running agents.
func (s *Store) Load() (File, error) {
	b, err := fsutil.ReadRegularFile(s.path, maxFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return File{Version: FileVersion, Migration: MigrationPending, Agents: []Record{}}, nil
	}
	if err != nil {
		return File{}, fmt.Errorf("podmanrt: read agent records: %w", err)
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return File{}, fmt.Errorf("podmanrt: parse agent records %s: %w", s.path, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return File{}, fmt.Errorf("podmanrt: parse agent records %s: data after the object", s.path)
	}
	for i := range f.Agents {
		if f.Agents[i].OldLLMAuth != oldTokenMode {
			f.Agents[i].OldLLMAuth = ""
		}
		delete(f.Agents[i].Env, llmAuthEnv)
	}
	if err := f.check(); err != nil {
		return File{}, fmt.Errorf("podmanrt: agent records %s: %w", s.path, err)
	}
	if f.Agents == nil {
		f.Agents = []Record{}
	}
	return f, nil
}

// check refuses a file whose fixed fields hold anything but their known
// values, so no later code acts on a name or a state it does not know.
// Paths, env and limits are checked again where they become podman flags.
func (f File) check() error {
	if f.Version != FileVersion {
		return fmt.Errorf("version %d, want %d", f.Version, FileVersion)
	}
	if !slices.Contains([]string{MigrationPending, MigrationPartial, MigrationDone}, f.Migration) {
		return fmt.Errorf("migration %q is not %q, %q or %q", f.Migration, MigrationPending, MigrationPartial, MigrationDone)
	}
	if f.Migration != MigrationPartial && len(f.Unmoved) > 0 {
		return fmt.Errorf("unmoved agents with the migration %q", f.Migration)
	}
	for i, n := range f.Unmoved {
		if err := CheckName(n); err != nil {
			return fmt.Errorf("unmoved: %w", err)
		}
		if slices.Contains(f.Unmoved[:i], n) {
			return fmt.Errorf("unmoved agent %q listed twice", n)
		}
	}
	seen := map[string]bool{}
	manager := ""
	for _, r := range f.Agents {
		if err := r.check(); err != nil {
			return err
		}
		if seen[r.Name] {
			return fmt.Errorf("agent %q has two records", r.Name)
		}
		seen[r.Name] = true
		if r.Kind == KindManager {
			if manager != "" {
				return fmt.Errorf("two manager records (%q and %q); the instance's name was likely changed while a manager record of the old name was kept: put the old name back in the config, or `lever destroy` and `lever up` to start over", manager, r.Name)
			}
			manager = r.Name
		}
	}
	return nil
}

// recordActivities are the activities a record may hold: the values an
// agent can report (stage 2 plan, section 1.6), and none. stalled is derived
// at read time and never stored, and no agent text can reach List.
var recordActivities = []string{"", agentrt.ActivityIdle, agentrt.ActivityWorking,
	agentrt.ActivityWaitingForInput, agentrt.ActivityBlocked, agentrt.ActivityCompleted}

func (r Record) check() error {
	if err := CheckName(r.Name); err != nil {
		return err
	}
	if !hexIDRE.MatchString(r.ID) {
		return fmt.Errorf("agent %q: invalid record id", r.Name)
	}
	if r.StartID != "" && !hexIDRE.MatchString(r.StartID) {
		return fmt.Errorf("agent %q: invalid start id", r.Name)
	}
	if !filepath.IsLocal(r.Workspace) || filepath.Clean(r.Workspace) != r.Workspace {
		return fmt.Errorf("agent %q: workspace is not a clean tree-relative path", r.Name)
	}
	for _, c := range []struct {
		field, v string
		ok       []string
	}{
		{"kind", r.Kind, []string{KindWorker, KindSpawned, KindManager, KindCommand}},
		{"desired", r.Desired, []string{DesiredRunning, DesiredSuspended, DesiredStopped}},
		{"next_start", r.NextStart, []string{NextContinue, NextFresh}},
		{"activity", r.Activity, recordActivities},
		{"egress", r.Egress, []string{"", EgressClosed}},
	} {
		if !slices.Contains(c.ok, c.v) {
			return fmt.Errorf("agent %q: invalid %s %q", r.Name, c.field, c.v)
		}
	}
	if r.Kind == KindCommand {
		if err := r.checkCommand(); err != nil {
			return fmt.Errorf("agent %q: %w", r.Name, err)
		}
	} else if len(r.Command) > 0 || r.Run != nil {
		return fmt.Errorf("agent %q: only a command run has a command", r.Name)
	}
	if r.Input && r.Kind != KindSpawned && r.Kind != KindCommand {
		return fmt.Errorf("agent %q: only a spawned agent has an input", r.Name)
	}
	if r.SealedID != "" && (r.Egress != EgressClosed || !containerIDRE.MatchString(r.SealedID)) {
		return fmt.Errorf("agent %q: invalid sealed_id", r.Name)
	}
	if r.Egress == EgressClosed && r.Kind == KindManager {
		return fmt.Errorf("agent %q: the manager has no egress of its own", r.Name)
	}
	return r.checkManagerFields()
}

// checkManagerFields keeps the manager's broad shape to the manager: the
// whole tree as workspace, tree mounts and /dev/kvm are refused for every
// other kind, so a damaged or forged record cannot hand them to a worker.
// The manager's workspace is always the tree itself.
func (r Record) checkManagerFields() error {
	if r.Kind != KindManager {
		switch {
		case r.Workspace == managerWorkspace:
			return fmt.Errorf("agent %q: only the manager's workspace is the whole tree", r.Name)
		case len(r.TreeMounts) > 0:
			return fmt.Errorf("agent %q: only the manager has tree mounts", r.Name)
		case r.NestedVirt:
			return fmt.Errorf("agent %q: only the manager has nested virtualization", r.Name)
		case r.HubDeletePending:
			return fmt.Errorf("agent %q: only the manager is held for its hub record's delete", r.Name)
		}
		return nil
	}
	if r.Workspace != managerWorkspace {
		return fmt.Errorf("agent %q: the manager's workspace must be the tree itself", r.Name)
	}
	seen := map[string]bool{}
	for _, m := range r.TreeMounts {
		if !isLocalClean(m.Rel) || m.Rel == "." {
			return fmt.Errorf("agent %q: tree mount %q is not a clean tree-relative directory below the tree", r.Name, m.Rel)
		}
		if seen[m.Rel] {
			return fmt.Errorf("agent %q: tree mount %q listed twice", r.Name, m.Rel)
		}
		seen[m.Rel] = true
	}
	return nil
}

// Get is the record for name, read without the lock.
func (s *Store) Get(name string) (Record, bool, error) {
	f, err := s.Load()
	if err != nil {
		return Record{}, false, err
	}
	if i := f.index(name); i >= 0 {
		return f.Agents[i], true, nil
	}
	return Record{}, false, nil
}

func (f File) index(name string) int {
	return slices.IndexFunc(f.Agents, func(r Record) bool { return r.Name == name })
}

// Update runs fn on the file under the lock and saves what it leaves. An
// error from fn, or a result that does not check, saves nothing. fn must not
// run podman or anything slow: every writer in every process waits on it.
func (s *Store) Update(fn func(*File) error) error {
	unlock, err := hostledger.LockFile(s.lockPath)
	if err != nil {
		return fmt.Errorf("podmanrt: lock agent records: %w", err)
	}
	defer unlock()
	f, err := s.Load()
	if err != nil {
		return err
	}
	if err := fn(&f); err != nil {
		return err
	}
	if err := f.check(); err != nil {
		return fmt.Errorf("podmanrt: refusing to save agent records: %w", err)
	}
	if f.Agents == nil {
		f.Agents = []Record{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("podmanrt: encode agent records: %w", err)
	}
	if err := writeAtomic(s.path, append(b, '\n')); err != nil {
		return fmt.Errorf("podmanrt: write agent records: %w", err)
	}
	return nil
}

// Put stores rec, replacing any record of the same name.
func (s *Store) Put(rec Record) error {
	return s.Update(func(f *File) error {
		if i := f.index(rec.Name); i >= 0 {
			f.Agents[i] = rec
		} else {
			f.Agents = append(f.Agents, rec)
		}
		return nil
	})
}

// Change runs fn on name's record under the lock and returns the record as
// saved. ErrNoRecord when there is none; fn may not rename the record.
func (s *Store) Change(name string, fn func(*Record) error) (Record, error) {
	var out Record
	err := s.Update(func(f *File) error {
		i := f.index(name)
		if i < 0 {
			return fmt.Errorf("%w for agent %q", ErrNoRecord, name)
		}
		rec := f.Agents[i]
		if err := fn(&rec); err != nil {
			return err
		}
		if rec.Name != name {
			return fmt.Errorf("podmanrt: a change may not rename agent %q", name)
		}
		f.Agents[i] = rec
		out = rec
		return nil
	})
	return out, err
}

// Remove deletes name's record. A record already gone is not an error.
func (s *Store) Remove(name string) error {
	return s.Update(func(f *File) error {
		if i := f.index(name); i >= 0 {
			f.Agents = slices.Delete(f.Agents, i, i+1)
		}
		return nil
	})
}

// renameFile is os.Rename; a test replaces it to stand for a crash between
// the temp file's write and the rename.
var renameFile = os.Rename

// writeAtomic is fsutil.WriteFileAtomic with the rename seam above: a synced
// 0600 temp file in the same directory, renamed over path.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".agents-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := renameFile(name, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
