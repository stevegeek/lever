package brokerctl

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/state"
)

// ChatConfigured reports whether web chat is configured: remote access is
// on, so allowed_users names an operator (config validation requires one).
// Instances whose state directory is inside the tree still have no web chat:
// the broker binds no operator socket and keeps no message store.
func ChatConfigured(app *config.App) bool {
	return app.RemoteEnabled() && len(app.Remote.AllowedUsers) > 0
}

// StateInsideTree reports whether the state directory is the tree or inside
// it, by real path or by file identity (fsutil.InsideByIdentity), which also
// sees case aliases, firmlinks and bind mounts of the tree. A state directory
// lever cannot place counts as inside.
func StateInsideTree(app *config.App, st state.State) bool {
	inside, _ := StateInsideTreeErr(app, st)
	return inside
}

// StateInsideTreeErr is StateInsideTree with the reason an identity check
// failed, for doctor to name. inside is true whenever err is not nil.
func StateInsideTreeErr(app *config.App, st state.State) (inside bool, err error) {
	tree, dir := realPath(app.Tree), realPath(st.Dir)
	if rel, err := filepath.Rel(tree, dir); err == nil &&
		(rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
		return true, nil
	}
	// A missing state directory is judged by its deepest existing ancestor:
	// where it would be created.
	inside, err = fsutil.InsideByIdentity(st.Dir, app.Tree)
	if err != nil {
		return true, fmt.Errorf("cannot prove the state directory %s is outside the tree %s: %w", st.Dir, app.Tree, err)
	}
	return inside, nil
}

func realPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	// The state directory may not exist yet: resolve its parent instead.
	if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		return filepath.Join(r, filepath.Base(abs))
	}
	return abs
}
