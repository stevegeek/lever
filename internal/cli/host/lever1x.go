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
// lever. An install is 2.x once its agent records file exists with its gate
// done; an install with neither that file nor any 1.x file is new, and
// mark writes its records file with the gate done. An
// upgrade that has not finished (the gate held by lever-upgrade-1x import)
// is refused too. The mark makes a later run that fails before any agent
// record is written still read as 2.x (dry runs pass false).
func refuseLever1x(st state.State, mark bool) error {
	_, err := os.Lstat(st.RuntimeAgents())
	switch {
	case err == nil:
		done, err := recordsGateDone(st)
		if err != nil {
			return err
		}
		if !done {
			return errLever1x
		}
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("reading the agent records file: %w", err)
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
		f.Migration = podmanrt.MigrationDone
		return nil
	})
}

// recordsGateDone reports whether the records file's gate is done.
func recordsGateDone(st state.State) (bool, error) {
	store, err := podmanrt.OpenStore(st.RuntimeAgents(), st.RuntimeLock())
	if err != nil {
		return false, err
	}
	f, err := store.Load()
	if err != nil {
		return false, err
	}
	return f.Migration == podmanrt.MigrationDone, nil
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
