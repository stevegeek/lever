package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ScionConfigBreach records a worker whose running container mounted the
// tree's scion project configuration (<tree>/.scion). Such a worker had it
// read-write from its start until the broker's check, and what it planted
// there (templates, settings, a rewritten project-id) stays for every later
// agent start. While the record exists the broker refuses every worker
// start, resume and re-enrol; `lever apply` removes it once the tree's
// project configuration checks out.
type ScionConfigBreach struct {
	Worker string    `json:"worker"`
	Mounts []string  `json:"mounts,omitempty"`
	At     time.Time `json:"at"`
}

// ScionConfigBreachFile is kept in the state directory, out of every
// agent's reach while that is outside the tree.
func (s State) ScionConfigBreachFile() string {
	return filepath.Join(s.Dir, "scion-config-breach.json")
}

// SaveScionConfigBreach writes the record, 0600, replacing an earlier one.
func (s State) SaveScionConfigBreach(r ScionConfigBreach) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("state: state dir: %w", err)
	}
	return SaveJSON(s.ScionConfigBreachFile(), "scion-config-breach.json", r)
}

// LoadScionConfigBreach reports whether the record is set. Anything at its
// path counts, readable or not: found is false only when nothing is there.
// err says why the record could not be read, with found true; a caller
// refuses on found alone.
func (s State) LoadScionConfigBreach() (r ScionConfigBreach, found bool, err error) {
	b, err := os.ReadFile(s.ScionConfigBreachFile())
	if errors.Is(err, fs.ErrNotExist) {
		return ScionConfigBreach{}, false, nil
	}
	if err != nil {
		return ScionConfigBreach{}, true, fmt.Errorf("state: read scion-config-breach.json: %w", err)
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return ScionConfigBreach{}, true, fmt.Errorf("state: parse scion-config-breach.json: %w", err)
	}
	return r, true, nil
}

// RemoveScionConfigBreach clears the record; an absent one is not an error.
func (s State) RemoveScionConfigBreach() error {
	return removeIfPresent(s.ScionConfigBreachFile(), "scion-config-breach.json")
}
