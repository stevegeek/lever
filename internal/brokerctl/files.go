package brokerctl

import (
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

// Files is remote.files as the broker enforces it: for this instance's
// agents, or on a hub for its operators' messages only. Which login may use
// files is the proxy's to say.
func Files(app *config.App) broker.FilesConfig {
	var c broker.FilesConfig
	if app.FilesOn() {
		c = broker.FilesConfig{Enabled: true, MaxBytes: app.EffectiveFilesMaxBytes(), Extensions: app.EffectiveFilesExtensions(),
			NoShares: !app.FilesSharesOn()}
	}
	if !app.IsHub() {
		c.Tree, c.Workspaces = app.Tree, app.AgentWorkspaces()
	}
	return c
}

// stagedFiles is Files with the private copies in the state directory, on the
// disk, unless an agent can see that directory.
func stagedFiles(app *config.App, st state.State) broker.FilesConfig {
	c := Files(app)
	if app.IsHub() || !StateInsideTree(app, st) {
		c.Stage = st.Dir
	}
	return c
}
