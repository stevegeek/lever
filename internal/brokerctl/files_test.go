package brokerctl

import (
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
)

func TestFilesConfigFromApp(t *testing.T) {
	no := false
	app := &config.App{Name: "hello", Tree: t.TempDir(), Workers: []config.Worker{{Name: "w1", Dir: "workers/w1"}},
		Remote: config.Remote{Enabled: true, AllowedUsers: []config.RemoteUser{{Login: "op@x"}}}}
	// The tree is passed on with files off too: old received files still go.
	if c := Files(app); c.Enabled || c.Tree != app.Tree || c.Workspaces["w1"] == "" {
		t.Fatalf("off by default: %+v", c)
	}
	app.Remote.Files.Enabled = true
	c := Files(app)
	if !c.Enabled || c.Tree != app.Tree || c.Workspaces["hello"] != "." || c.Workspaces["w1"] != "workers/w1" ||
		c.MaxBytes != 25<<20 || len(c.Extensions) == 0 || c.NoShares {
		t.Fatalf("%+v", c)
	}
	app.Remote.Files.Shares = &no
	if !Files(app).NoShares {
		t.Fatal("shares: false is not passed on")
	}
	app.Remote.Enabled = false
	if Files(app).Enabled {
		t.Fatal("files need remote access")
	}
}

// A hub has no tree: its files are those of its operators' messages.
func TestFilesConfigOfAHub(t *testing.T) {
	app := &config.App{Name: "hub", Hub: &config.Hub{}, Remote: config.Remote{Enabled: true, Files: config.Files{Enabled: true},
		AllowedUsers: []config.RemoteUser{{Login: "op@x"}}}}
	if c := Files(app); !c.Enabled || c.Tree != "" || c.Workspaces != nil {
		t.Fatalf("%+v", c)
	}
}
