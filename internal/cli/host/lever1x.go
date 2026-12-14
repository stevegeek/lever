package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/state"
)

// errLever1x is the refusal of `lever up` and `lever apply` on a 1.x
// install. Lever 2.0 holds no upgrade code: the separate lever-upgrade-1x
// tool carries a 1.x install over.
var errLever1x = errors.New("this is a Lever 1.x install: upgrade it with lever-upgrade-1x (see the upgrade guide)")

// lever1xFiles are state files only a 1.x install has before its upgrade:
// the hub's controller token and lever's record of its hub identities.
// lever-upgrade-1x import removes them.
var lever1xFiles = []string{"controller.pat", "hub-identity.json"}

// refuseLever1x refuses a 1.x install, the only 1.x knowledge left in
// lever:
//   - no agent records file: a 1.x install when any 1.x file is there,
//     else a new install;
//   - a records file whose gate is done: a 2.x install;
//   - a gate held (partial): an upgrade lever-upgrade-1x import has not
//     finished;
//   - a gate pending: a 1.x install when any 1.x file is there (an upgrade
//     that has not started), else a 2.x install the gate was never opened
//     on.
//
// mark writes the gate done for a 2.x install that lacks it (a new one
// above all), so a later run that fails before any agent record is written
// still reads as 2.x (dry runs pass false).
func refuseLever1x(st state.State, mark bool) error {
	gate, err := recordsGate(st)
	if err != nil {
		return err
	}
	switch gate {
	case podmanrt.MigrationDone:
		return nil
	case podmanrt.MigrationPartial:
		return errLever1x
	}
	for _, name := range lever1xFiles {
		if _, err := os.Lstat(filepath.Join(st.Dir, name)); err == nil {
			return errLever1x
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("reading the state directory: %w", err)
		}
	}
	if !mark {
		return nil
	}
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		return err
	}
	return store.Update(func(f *podmanrt.File) error {
		if f.Migration == podmanrt.MigrationPending {
			f.Migration = podmanrt.MigrationDone
		}
		return nil
	})
}

// recordsGate is the records file's gate; "" when there is no records file.
func recordsGate(st state.State) (string, error) {
	if _, err := os.Lstat(st.RuntimeAgents()); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("reading the agent records file: %w", err)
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

// stage1StoreNotice is the one line `lever up` and `lever apply` print
// while a pre-release build's message store is still in the state
// directory (plan 5.1): it is not read, not moved and not deleted.
func stage1StoreNotice(st state.State) string {
	if _, err := os.Lstat(st.MsgStore()); err != nil {
		return ""
	}
	return fmt.Sprintf("lever: chat history from a pre-release build is in %s and is not shown.", st.MsgStore())
}
