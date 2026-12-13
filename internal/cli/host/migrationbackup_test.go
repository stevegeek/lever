package host

import (
	"errors"
	"testing"

	"github.com/stevegeek/lever/internal/convbackup"
)

// The manager's backup before its move off scion: a registration found
// with no home (an earlier run moved it) or no conversation is nothing to
// back up, but a lookup that found no registration at all fails, so the
// hub's delete never runs over a home lever did not look for.
func TestMigrationBackup(t *testing.T) {
	if id, err := migrationBackup(convbackup.Meta{}, false, convbackup.ErrNoHome); err != nil || id != "" {
		t.Fatalf("no home: %q %v", id, err)
	}
	if id, err := migrationBackup(convbackup.Meta{}, false, nil); err != nil || id != "" {
		t.Fatalf("no conversation: %q %v", id, err)
	}
	if id, err := migrationBackup(convbackup.Meta{ID: "b1"}, true, nil); err != nil || id != "b1" {
		t.Fatalf("saved: %q %v", id, err)
	}
	if _, err := migrationBackup(convbackup.Meta{}, false, convbackup.ErrNoRegistration); err == nil || !errors.Is(err, convbackup.ErrNoRegistration) {
		t.Fatalf("no registration: %v", err)
	}
	boom := errors.New("boom")
	if _, err := migrationBackup(convbackup.Meta{}, false, boom); !errors.Is(err, boom) {
		t.Fatalf("other: %v", err)
	}
}
