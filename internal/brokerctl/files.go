package brokerctl

import (
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
)

// Files is remote.files as the broker enforces it: for this instance's
// agents, or on a hub for its operators' messages only. Which login may use
// files is the proxy's to say.
func Files(app *config.App) broker.FilesConfig {
	if !app.FilesOn() {
		return broker.FilesConfig{}
	}
	c := broker.FilesConfig{Enabled: true, MaxBytes: app.EffectiveFilesMaxBytes(), Extensions: app.EffectiveFilesExtensions(),
		NoShares: !app.FilesSharesOn()}
	if !app.IsHub() {
		c.Tree, c.Workspaces = app.Tree, app.AgentWorkspaces()
	}
	return c
}
