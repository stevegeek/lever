package upgrade1x

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/state"
)

// The bundle: what export read from the 1.x instance, in
// <state>/upgrade/1x-bundle/ (0700, files 0600). manifest.json names every
// data file with its sha256 and is written last; export builds the bundle
// in 1x-bundle.partial/ and renames it whole. The marks import writes (one
// per finished step, then "imported") are not data and not in the manifest.

// BundleFormat is the only bundle format this tool writes and reads.
const BundleFormat = 1

// Bundle file names.
const (
	manifestFile = "manifest.json"
	hubFile      = "hub.json"
	chatFile     = "chat.json"
	convPrefix   = "conv-"
	convSuffix   = ".tgz"
)

// Marks, in the bundle directory.
const (
	markStopped = "stopped"     // export: the 1.x instance was stopped (in the partial bundle)
	markAgents  = "agents.done" // import: every agent is moved
	markChat    = "chat.done"   // import: the chat history is written
	markVM      = "vm.done"     // import: scion is gone from the VM
	// markVMRemoving: import has checked the hub database copy and started
	// removing scion from the VM.
	markVMRemoving = "vm.removing"
	markImported   = "imported"      // import: finished
	markHolds      = "released.done" // import: the holds are released
)

var marks = []string{markStopped, markAgents, markChat, markVMRemoving, markVM, markHolds, markImported}

// Manifest is manifest.json.
type Manifest struct {
	Format     int               `json:"format"`
	InstanceID string            `json:"instance_id"`
	Created    time.Time         `json:"created"`
	Files      map[string]string `json:"files"` // name to sha256, hex
}

// HubData is hub.json: the agent records of lever's hub project.
type HubData struct {
	ProjectID string     `json:"project_id"`
	Manager   string     `json:"manager"`
	Agents    []HubAgent `json:"agents"`
}

// HubAgent is one hub agent record: its name, its hub id and its phase
// (agent-reported text: labelled before use, never echoed).
type HubAgent struct {
	Name  string `json:"name"`
	ID    string `json:"id"`
	Phase string `json:"phase"`
}

// ChatData is chat.json: each login's DM with each agent.
type ChatData struct {
	Rooms []ChatRoom `json:"rooms"`
	// Notes are rooms or logins export did not read, and why.
	Notes []string `json:"notes,omitempty"`
}

// ChatRoom is one DM's rows.
type ChatRoom struct {
	Login string    `json:"login"`
	Agent string    `json:"agent"`
	Rows  []ChatRow `json:"rows"`
}

// ChatRow is one row: its id at the hub, its side ("user" or "agent"), its
// text and its time.
type ChatRow struct {
	Source string    `json:"source"`
	From   string    `json:"from"`
	Text   string    `json:"text"`
	Time   time.Time `json:"time"`
}

// BundleDir is the bundle's directory in the state directory.
func BundleDir(st state.State) string { return filepath.Join(st.Dir, "upgrade", "1x-bundle") }

func partialDir(st state.State) string { return BundleDir(st) + ".partial" }

func convFile(agent string) string { return convPrefix + agent + convSuffix }

// bundleNameRE is every data file name a bundle may hold.
var bundleNameRE = regexp.MustCompile(`^(manifest\.json|hub\.json|chat\.json|hub\.db(-wal|-shm)?|conv-[a-z0-9][a-z0-9-]{0,62}\.tgz|state\.[a-z.-]{1,40})$`)

// stateCopy is the bundle's copy of a 1.x state file, for a rollback.
func stateCopy(name string) string { return "state." + name }

// maxBundleJSON bounds a JSON file of the bundle.
const maxBundleJSON = 256 << 20

// ensurePrivateDir makes dir (and its parent) 0700, and refuses one that is
// a link, not a directory, or open to others.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return checkPrivateDir(dir)
}

func checkPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is open to other users (mode %o); it must be 0700", dir, fi.Mode().Perm())
	}
	return nil
}

// writeFile writes name in dir, 0600, by rename.
func writeFile(dir, name string, b []byte) error {
	if !bundleNameRE.MatchString(name) && !slices.Contains(marks, name) {
		return fmt.Errorf("internal error: %q is not a bundle file", name)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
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
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func writeJSON(dir, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(dir, name, append(b, '\n'))
}

func readJSON(dir, name string, v any) error {
	b, err := fsutil.ReadRegularFile(filepath.Join(dir, name), maxBundleJSON)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func exists(p string) (bool, error) {
	_, err := os.Lstat(p)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

func mark(dir, name string) error {
	return writeFile(dir, name, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
}

func marked(dir, name string) (bool, error) { return exists(filepath.Join(dir, name)) }

// sha256File hashes a regular file that is not a link.
func sha256File(p string) (string, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeManifest hashes every data file in dir and writes the manifest.
func writeManifest(dir, instanceID string, now time.Time) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	m := Manifest{Format: BundleFormat, InstanceID: instanceID, Created: now.UTC(), Files: map[string]string{}}
	for _, e := range ents {
		name := e.Name()
		if name == manifestFile || slices.Contains(marks, name) || strings.HasPrefix(name, ".tmp-") {
			continue
		}
		if !bundleNameRE.MatchString(name) {
			return fmt.Errorf("the bundle holds a file it should not: %q", name)
		}
		sum, err := sha256File(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		m.Files[name] = sum
	}
	return writeJSON(dir, manifestFile, m)
}

// errNoBundle: there is no bundle to import.
var errNoBundle = errors.New("there is no export bundle")

// verifyBundle checks the bundle in dir against its manifest and the
// instance: the format, the instance id, every listed file's sha256, and
// no file it does not know. It returns the manifest.
func verifyBundle(dir, instanceID string) (Manifest, error) {
	var m Manifest
	if ok, err := exists(dir); err != nil {
		return m, err
	} else if !ok {
		return m, errNoBundle
	}
	if err := checkPrivateDir(dir); err != nil {
		return m, fmt.Errorf("the bundle: %w", err)
	}
	if err := readJSON(dir, manifestFile, &m); err != nil {
		return m, fmt.Errorf("the bundle's manifest: %w", err)
	}
	if m.Format != BundleFormat {
		return m, fmt.Errorf("the bundle's format is %d; this tool reads %d", m.Format, BundleFormat)
	}
	if m.InstanceID == "" || m.InstanceID != instanceID {
		return m, fmt.Errorf("the bundle was exported from another instance (%q, this one is %q)", m.InstanceID, instanceID)
	}
	for _, need := range []string{hubFile, chatFile, "hub.db"} {
		if _, ok := m.Files[need]; !ok {
			return m, fmt.Errorf("the bundle's manifest does not list %s", need)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return m, err
	}
	for _, e := range ents {
		name := e.Name()
		if name == manifestFile || slices.Contains(marks, name) || strings.HasPrefix(name, ".tmp-") {
			continue
		}
		if _, ok := m.Files[name]; !ok {
			return m, fmt.Errorf("the bundle holds %q, which its manifest does not list", name)
		}
	}
	for name, want := range m.Files {
		if !bundleNameRE.MatchString(name) || name == manifestFile {
			return m, fmt.Errorf("the bundle's manifest lists %q", name)
		}
		got, err := sha256File(filepath.Join(dir, name))
		if err != nil {
			return m, fmt.Errorf("the bundle's %s: %w", name, err)
		}
		if got != want {
			return m, fmt.Errorf("the bundle's %s does not match its manifest (it changed or is damaged)", name)
		}
	}
	return m, nil
}
