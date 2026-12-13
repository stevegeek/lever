package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/state"
)

// oldHubSecrets are the model credentials lever stored as the controller's
// hub secrets while scion started the manager. From stage 3 the token goes
// through the manager's env file at each start and api-key mode needs no
// placeholder, so the hub holds no model credential.
var oldHubSecrets = []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"}

// hubSecretsRemovedFile marks that removeOldHubSecrets finished, so it runs
// once per instance.
func hubSecretsRemovedFile(st state.State) string {
	return filepath.Join(st.Dir, "hub-secrets-removed")
}

// removeOldHubSecrets deletes oldHubSecrets once, as the controller, best
// effort: a failure is a warning and the next apply tries again. With no
// recorded controller it is done at once (errNoController). The controller's
// assertion must resolve to the recorded controller, as for the write that
// stored them, so a migrated hub where another user holds the controller's
// address loses nothing of that user's.
func removeOldHubSecrets(ctx context.Context, hc *hubapi.Client, st state.State, warn func(format string, args ...any)) {
	if _, err := os.Stat(hubSecretsRemovedFile(st)); err == nil {
		return
	}
	if err := deleteOldHubSecrets(ctx, hc, st); errors.Is(err, errNoController) {
		// No controller ever stored them: there is nothing to delete, now
		// or at any later apply.
	} else if err != nil {
		warn("removing the old model credentials from the hub's secrets: %v; the next `lever apply` tries again", err)
		return
	}
	if err := fsutil.WriteFileAtomic(hubSecretsRemovedFile(st), []byte("1\n"), 0o600); err != nil {
		warn("recording that the hub's old secrets are gone: %v", err)
	}
}

// errNoController is deleteOldHubSecrets finding no recorded controller. The
// secrets were only ever written as the recorded controller, so with none
// there is nothing to delete, and removeOldHubSecrets records it as done.
var errNoController = errors.New("no controller is recorded")

func deleteOldHubSecrets(ctx context.Context, hc *hubapi.Client, st state.State) error {
	rec, found, err := st.LoadHubIdentity()
	if err != nil {
		return fmt.Errorf("reading the hub identity record: %w", err)
	}
	if !found || rec.ControllerID == "" {
		return errNoController
	}
	me, err := hc.Me(ctx)
	if err != nil {
		return fmt.Errorf("asserting the controller: %w", err)
	}
	if me.ID != rec.ControllerID {
		return fmt.Errorf("the controller's assertion resolves to hub user %s, not the controller %s; nothing was deleted", me.ID, rec.ControllerID)
	}
	var errs []error
	for _, key := range oldHubSecrets {
		if err := hc.DeleteUserSecret(ctx, key); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
		}
	}
	return errors.Join(errs...)
}
