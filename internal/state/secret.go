package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// ReadSecret reads a 0600 secret file, whitespace-trimmed. An absent file
// returns ("", nil), meaning "need to mint"; use ReadRequiredSecret when
// absence is an error. Any mode other than 0600 is treated as tampered or
// misconfigured and is an error.
func ReadSecret(path, what string) (string, error) {
	v, err := ReadRequiredSecret(path, what)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return v, err
}

// ReadRequiredSecret is ReadSecret for operator-supplied files that must
// exist: absence is an error wrapping fs.ErrNotExist.
func ReadRequiredSecret(path, what string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("state: %s: %w", what, err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		return "", fmt.Errorf("state: %s must be 0600, got %#o", what, perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("state: read %s: %w", what, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// WriteSecret persists v at path atomically, 0600, creating the parent
// directory 0700 if needed.
func WriteSecret(path, what, v string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("state: state dir: %w", err)
	}
	if err := fsutil.WriteFileAtomic(path, []byte(v), 0o600); err != nil {
		return fmt.Errorf("state: write %s: %w", what, err)
	}
	return nil
}
