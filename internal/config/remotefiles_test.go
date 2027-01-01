package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chatfiles"
	"gopkg.in/yaml.v3"
)

func filesApp() *App {
	return &App{Name: "boss", Tree: "/t", Workers: []Worker{{Name: "w1", Dir: "workers/w1"}},
		Remote: Remote{Enabled: true, BaseURL: "https://mac.ts.net",
			AllowedUsers: []RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: TierContact, Agents: []string{"w1"}}}}}
}

func TestRemoteFilesValidation(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(a *App)
		want string
	}{
		"off":              {func(a *App) {}, ""},
		"on":               {func(a *App) { a.Remote.Files.Enabled = true }, ""},
		"max 100 MiB":      {func(a *App) { a.Remote.Files.MaxBytes = 100 << 20 }, ""},
		"max over":         {func(a *App) { a.Remote.Files.MaxBytes = 100<<20 + 1 }, "max_bytes"},
		"max negative":     {func(a *App) { a.Remote.Files.MaxBytes = -1 }, "max_bytes"},
		"ext ok":           {func(a *App) { a.Remote.Files.Extensions = []string{"pdf", "xlsm"} }, ""},
		"ext dot":          {func(a *App) { a.Remote.Files.Extensions = []string{".pdf"} }, "extensions"},
		"ext upper":        {func(a *App) { a.Remote.Files.Extensions = []string{"PDF"} }, "extensions"},
		"ext dup":          {func(a *App) { a.Remote.Files.Extensions = []string{"pdf", "pdf"} }, "twice"},
		"ext html":         {func(a *App) { a.Remote.Files.Extensions = []string{"pdf", "html", "htm"} }, ""},
		"ext xhtml":        {func(a *App) { a.Remote.Files.Extensions = []string{"xhtml"} }, "active content"},
		"ext xml":          {func(a *App) { a.Remote.Files.Extensions = []string{"xml"} }, "active content"},
		"ext svg":          {func(a *App) { a.Remote.Files.Extensions = []string{"svg"} }, "active content"},
		"ext mjs":          {func(a *App) { a.Remote.Files.Extensions = []string{"mjs"} }, "active content"},
		"read_only upper":  {func(a *App) { a.Remote.Files.Enabled = true; a.Manager.ReadOnly = []string{".LEVER-FILES"} }, "read_only"},
		"read_only inside": {func(a *App) { a.Remote.Files.Enabled = true; a.Manager.ReadOnly = []string{".lever-files/out"} }, "read_only"},
		"read_only root":   {func(a *App) { a.Remote.Files.Enabled = true; a.Manager.ReadOnly = []string{"."} }, "read_only"},
		"read_only other":  {func(a *App) { a.Remote.Files.Enabled = true; a.Manager.ReadOnly = []string{"kb"} }, ""},
		"read_only off":    {func(a *App) { a.Manager.ReadOnly = []string{".lever-files"} }, ""},
		"worker in files":  {func(a *App) { a.Remote.Files.Enabled = true; a.Workers[0].Dir = ".Lever-Files/w1" }, "overlaps"},
		"read_only files":  {func(a *App) { a.Remote.Files.Enabled = true; a.Manager.ReadOnly = []string{".lever-files"} }, "read_only"},
		"worker off files": {func(a *App) { a.Workers[0].Dir = ".lever-files/w1" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := filesApp()
			tc.mut(a)
			err := a.validateRemote()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestFilesGetters(t *testing.T) {
	a := filesApp()
	if a.FilesOn() || a.EffectiveFilesMaxBytes() != 25<<20 || !slices.Equal(a.EffectiveFilesExtensions(), chatfiles.DefaultExtensions) {
		t.Fatal("defaults")
	}
	a.Remote.Files = Files{Enabled: true, MaxBytes: 1 << 20, Extensions: []string{"pdf"}}
	if !a.FilesOn() || a.EffectiveFilesMaxBytes() != 1<<20 || !slices.Equal(a.EffectiveFilesExtensions(), []string{"pdf"}) {
		t.Fatal("set")
	}
	a.EffectiveFilesExtensions()[0] = "x"
	if a.Remote.Files.Extensions[0] != "pdf" {
		t.Fatal("the getter must return a copy")
	}
	a.Remote.Enabled = false
	if a.FilesOn() {
		t.Fatal("files need remote access")
	}
	a.Remote.Enabled = true
	ws := a.AgentWorkspaces()
	if ws["boss"] != "." || ws["w1"] != "workers/w1" || len(ws) != 2 {
		t.Fatalf("%v", ws)
	}
}

func TestDefaultFilesExtensionsHoldNoActiveContent(t *testing.T) {
	for _, e := range chatfiles.DefaultExtensions {
		if slices.Contains(filesActiveExts, e) || !filesExtRE.MatchString(e) {
			t.Errorf("default extension %q", e)
		}
	}
}

func TestFilesDirectionsAndLoginSwitch(t *testing.T) {
	a := filesApp()
	a.Remote.Files.Enabled = true
	if !a.FilesUploadsOn() || !a.FilesSharesOn() || !a.FilesScriptsOn() || len(a.FilesExcludedLogins()) != 0 {
		t.Fatal("defaults: both directions and scripts on, nobody excluded")
	}
	no, yes := false, true
	a.Remote.Files.Uploads, a.Remote.Files.Shares = &no, &yes
	if a.FilesUploadsOn() || !a.FilesSharesOn() {
		t.Fatal("uploads off")
	}
	a.Remote.Files.Shares = &no
	if a.FilesSharesOn() || !a.FilesScriptsOn() {
		t.Fatal("shares off")
	}
	a.Remote.Files.Scripts = &no
	if a.FilesScriptsOn() {
		t.Fatal("scripts off")
	}
	a.Remote.AllowedUsers[1].Files = &no
	a.Remote.AllowedUsers[0].Files = &yes
	if got := a.FilesExcludedLogins(); !slices.Equal(got, []string{"c@x"}) {
		t.Fatalf("%v", got)
	}
	if a.Remote.AllowedUsers[1].FilesAllowed() || !a.Remote.AllowedUsers[0].FilesAllowed() {
		t.Fatal("FilesAllowed")
	}
	a.Remote.Files.Enabled = false
	if a.FilesUploadsOn() || a.FilesSharesOn() || len(a.FilesExcludedLogins()) != 0 {
		t.Fatal("off: no direction is on and nobody is listed")
	}
}

func TestAllowedUserFilesKey(t *testing.T) {
	var u struct {
		Users []RemoteUser `yaml:"users"`
	}
	if err := yaml.Unmarshal([]byte("users:\n- {login: c@x, tier: contact, agents: [w1], files: false}\n- {login: op@x, files: true}\n- d@x\n"), &u); err != nil {
		t.Fatal(err)
	}
	if u.Users[0].Files == nil || *u.Users[0].Files || u.Users[1].Files == nil || !*u.Users[1].Files || u.Users[2].Files != nil {
		t.Fatalf("%+v", u.Users)
	}
	if err := yaml.Unmarshal([]byte("users:\n- {login: c@x, files: maybe}\n"), &u); err == nil {
		t.Fatal("a non-bool files was accepted")
	}
	var f Files
	if err := yaml.Unmarshal([]byte("enabled: true\nuploads: false\nshares: true\n"), &f); err != nil || f.Uploads == nil || *f.Uploads || !*f.Shares {
		t.Fatalf("%+v %v", f, err)
	}
	if err := yaml.Unmarshal([]byte("uploads: sometimes\n"), &f); err == nil {
		t.Fatal("a non-bool uploads was accepted")
	}
}
