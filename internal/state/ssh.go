package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
)

// SSHDir holds what the removed `lever ssh` kept on the host: the ids of the
// tunnel tokens it minted and did not revoke. Apply revokes them and forgets
// each id (hubIdentity.revokeSSHTokens). Never a token itself.
func (s State) SSHDir() string { return filepath.Join(s.Dir, "ssh") }

// sshTokensDir has one empty file per minted token id.
func (s State) sshTokensDir() string { return filepath.Join(s.SSHDir(), "tokens") }

// tokenIDRE is what a hub token id may look like as a file name.
var tokenIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ForgetSSHToken drops a token id; an absent one is not an error.
func (s State) ForgetSSHToken(id string) error {
	if !tokenIDRE.MatchString(id) {
		return fmt.Errorf("state: token id %q is not a plain id", id)
	}
	return removeIfPresent(filepath.Join(s.sshTokensDir(), id), "ssh token record")
}

// SSHTokens lists the recorded token ids, sorted.
func (s State) SSHTokens() ([]string, error) {
	ents, err := os.ReadDir(s.sshTokensDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("state: list ssh tokens: %w", err)
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && tokenIDRE.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}
