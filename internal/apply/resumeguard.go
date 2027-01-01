package apply

import (
	"fmt"

	"github.com/stevegeek/lever/v2/internal/config"
)

// checkBeforeResume is the host's check before every start of the manager:
// every manager.read_only path is a real directory reached through no
// symbolic link (config.App.PrepareManagerReadOnlyHost). An error means: do
// not start it.
//
// It is the first of three layers. podmanrt's start then resolves each tree
// mount in the guest and refuses one that lands elsewhere, and after the
// start reads the kernel's mount table: a mount that is not the planned one,
// or a check that cannot run, removes the container and fails the start
// (podmanrt.ErrMountMismatch), with the record as it was before.
func checkBeforeResume(app *config.App, subject string) error {
	if err := app.PrepareManagerReadOnlyHost(); err != nil {
		return fmt.Errorf("%s: %w", subject, err)
	}
	return nil
}
