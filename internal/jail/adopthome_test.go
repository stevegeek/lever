package jail

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/proc"
)

// envRunner runs commands for real with env added: HOME stands for the run
// user's home in the guest, and PATH holds the fake podman.
type envRunner struct{ env map[string]string }

func (e envRunner) Run(ctx context.Context, _ map[string]string, name string, args ...string) (proc.Result, error) {
	return proc.RealRunner{}.Run(ctx, e.env, name, args...)
}
func (e envRunner) RunIn(ctx context.Context, dir string, _ map[string]string, name string, args ...string) (proc.Result, error) {
	return proc.RealRunner{}.RunIn(ctx, dir, e.env, name, args...)
}
func (e envRunner) RunStdin(ctx context.Context, stdin io.Reader, _ map[string]string, name string, args ...string) (proc.Result, error) {
	return proc.RealRunner{}.RunStdin(ctx, stdin, e.env, name, args...)
}

// adoptFixture is a guest home holding scion's registration of the tree
// /srv/lever, and the paths AdoptScionHome is given.
type adoptFixture struct {
	r     envRunner
	home  string // the run user's home
	entry string // scion's registration directory
	tree  string
	root  string // Lever's homes root
}

func newAdoptFixture(t *testing.T) adoptFixture {
	t.Helper()
	home := filepath.Join(realDir(t), "u")
	entry := filepath.Join(home, ".scion", "project-configs", "lever__c857bb16", ".scion")
	if err := os.MkdirAll(entry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry, "settings.yaml"), []byte("workspace_path: /srv/lever\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := fakePodmanBin(t)
	env["HOME"] = home
	return adoptFixture{r: envRunner{env}, home: home, entry: entry, tree: "/srv/lever",
		root: filepath.Join(home, ".lever", "agents", "lever")}
}

func (f adoptFixture) src(agent string) string {
	return filepath.Join(f.entry, "agents", agent, "home")
}
func (f adoptFixture) dest(agent string) string {
	return filepath.Join(f.root, agent, "home")
}

// scionHome makes scion's home of agent with a transcript and a .scion
// holding a token.
func (f adoptFixture) scionHome(t *testing.T, agent string) {
	t.Helper()
	for _, d := range []string{".claude/projects/-workspace", ".scion/secrets"} {
		if err := os.MkdirAll(filepath.Join(f.src(agent), d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		".claude/projects/-workspace/s.jsonl": "{}\n",
		".scion/agent-token":                  "secret",
		".scion/secrets/key":                  "secret",
	} {
		if err := os.WriteFile(filepath.Join(f.src(agent), p), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f adoptFixture) adopt(agent string) (AdoptResult, error) {
	return AdoptScionHome(context.Background(), f.r, f.tree, agent, f.dest(agent))
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestAdoptScionHomeMovesThenIsDone(t *testing.T) {
	f := newAdoptFixture(t)
	f.scionHome(t, "w")
	got, err := f.adopt("w")
	if err != nil || got != HomeMoved {
		t.Fatalf("first run: %v, %v; want moved", got, err)
	}
	if exists(f.src("w")) {
		t.Fatal("scion's home is still there after the move")
	}
	if b, err := os.ReadFile(filepath.Join(f.dest("w"), ".claude/projects/-workspace/s.jsonl")); err != nil || string(b) != "{}\n" {
		t.Fatalf("the transcript did not move: %q, %v", b, err)
	}
	// The move keeps modes (S2): the transcript stays 0600.
	if fi, err := os.Stat(filepath.Join(f.dest("w"), ".claude/projects/-workspace/s.jsonl")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("transcript mode: %v, %v", fi, err)
	}
	if exists(filepath.Join(f.dest("w"), ".scion")) {
		t.Fatal(".scion (the hub token and scion's secrets) was not removed from the moved home")
	}
	for _, d := range []string{filepath.Join(f.home, ".lever"), filepath.Join(f.home, ".lever", "agents"), f.root, filepath.Join(f.root, "w")} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want 0700", d, fi, err)
		}
	}
	// The second run finds it moved and changes nothing.
	got, err = f.adopt("w")
	if err != nil || got != HomeAlreadyMoved {
		t.Fatalf("second run: %v, %v; want already moved", got, err)
	}
	if !exists(filepath.Join(f.dest("w"), ".claude/projects/-workspace/s.jsonl")) {
		t.Fatal("the second run lost the transcript")
	}
}

func TestAdoptScionHomeFinishesAnInterruptedRemoval(t *testing.T) {
	f := newAdoptFixture(t)
	// A run that moved the home and stopped before removing .scion.
	if err := os.MkdirAll(filepath.Join(f.dest("w"), ".scion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.dest("w"), ".scion", "agent-token"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := f.adopt("w")
	if err != nil || got != HomeAlreadyMoved {
		t.Fatalf("%v, %v; want already moved", got, err)
	}
	if exists(filepath.Join(f.dest("w"), ".scion")) {
		t.Fatal(".scion was left in an already moved home")
	}
}

func TestAdoptScionHomeNeitherExists(t *testing.T) {
	f := newAdoptFixture(t)
	got, err := f.adopt("w")
	if err != nil || got != HomeCreatedEmpty {
		t.Fatalf("%v, %v; want created empty", got, err)
	}
	fi, err := os.Stat(f.dest("w"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the new home: %v, %v", fi, err)
	}
	if ents, _ := os.ReadDir(f.dest("w")); len(ents) != 0 {
		t.Fatalf("the new home is not empty: %v", ents)
	}
}

func TestAdoptScionHomeRefusals(t *testing.T) {
	t.Run("both exist", func(t *testing.T) {
		f := newAdoptFixture(t)
		f.scionHome(t, "w")
		if err := os.MkdirAll(f.dest("w"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := f.adopt("w"); !errors.Is(err, ErrHomeBothExist) {
			t.Fatalf("got %v, want ErrHomeBothExist", err)
		}
		if !exists(filepath.Join(f.src("w"), ".scion", "agent-token")) {
			t.Fatal("a refused run changed scion's home")
		}
	})
	t.Run("two registrations", func(t *testing.T) {
		f := newAdoptFixture(t)
		f.scionHome(t, "w")
		other := filepath.Join(f.home, ".scion", "project-configs", "old", ".scion")
		if err := os.MkdirAll(other, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "settings.yaml"), []byte("workspace_path: /srv/lever\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := f.adopt("w"); !errors.Is(err, ErrScionHomeAmbiguous) {
			t.Fatalf("got %v, want ErrScionHomeAmbiguous", err)
		}
		if !exists(f.src("w")) || exists(f.dest("w")) {
			t.Fatal("a refused run moved the home")
		}
	})
	t.Run("no registration", func(t *testing.T) {
		f := newAdoptFixture(t)
		if err := os.RemoveAll(filepath.Join(f.home, ".scion")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.adopt("w"); !errors.Is(err, ErrScionNoRegistration) {
			t.Fatalf("got %v, want ErrScionNoRegistration", err)
		}
		if exists(f.dest("w")) {
			t.Fatal("a failed lookup created an empty home")
		}
	})
	t.Run("source is a link", func(t *testing.T) {
		f := newAdoptFixture(t)
		target := filepath.Join(f.home, "elsewhere")
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(f.src("w")), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, f.src("w")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.adopt("w"); !errors.Is(err, ErrScionHomeNotPlainDir) {
			t.Fatalf("got %v, want ErrScionHomeNotPlainDir", err)
		}
		if exists(f.dest("w")) || !exists(target) {
			t.Fatal("a refused run moved or removed something")
		}
	})
	t.Run("destination is a link", func(t *testing.T) {
		f := newAdoptFixture(t)
		target := filepath.Join(f.home, "elsewhere")
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(f.dest("w")), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, f.dest("w")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.adopt("w"); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("got %v, want a link refusal", err)
		}
	})
}

func TestAdoptScionHomeChecksArguments(t *testing.T) {
	r := codeRunner{calls: new([]string)}
	ctx := context.Background()
	for _, c := range []struct{ tree, agent, dest string }{
		{"/lever", "-w", "/home/u/.lever/agents/p/-w/home"},
		{"lever", "w", "/home/u/.lever/agents/p/w/home"},
		{"/lever", "w", "/home/u/.lever/agents/p/x/home"},
		{"/lever", "w", "/home/u/.lever/agents/p/w/other"},
		{"/lever", "w", "/a/w/home"},
		{"/lever", "w", "/home/u/.lever/agents/p/w/../w/home"},
	} {
		if _, err := AdoptScionHome(ctx, r, c.tree, c.agent, c.dest); err == nil {
			t.Errorf("%+v: accepted", c)
		}
	}
	if len(*r.calls) != 0 {
		t.Fatalf("a refused call reached the guest: %v", *r.calls)
	}
	// The arguments are passed, never spliced into the script.
	ok := codeRunner{res: proc.Result{Stdout: "1"}, calls: new([]string)}
	got, err := AdoptScionHome(ctx, ok, "/lever", "w", "/home/u/.lever/agents/p/w/home")
	if err != nil || got != HomeAlreadyMoved {
		t.Fatalf("%v, %v", got, err)
	}
	if !strings.HasSuffix((*ok.calls)[0], "_ /lever w /home/u/.lever/agents/p/w/home") {
		t.Fatalf("argv: %s", (*ok.calls)[0])
	}
	for code, want := range map[int]error{
		adoptExitAmbiguous:   ErrScionHomeAmbiguous,
		adoptExitNoRegistry:  ErrScionNoRegistration,
		adoptExitNotPlainDir: ErrScionHomeNotPlainDir,
		adoptExitBothExist:   ErrHomeBothExist,
		adoptExitCrossDevice: ErrHomeCrossDevice,
	} {
		bad := codeRunner{res: proc.Result{Code: code}, calls: new([]string)}
		if _, err := AdoptScionHome(ctx, bad, "/lever", "w", "/home/u/.lever/agents/p/w/home"); !errors.Is(err, want) {
			t.Errorf("exit %d = %v, want %v", code, err, want)
		}
	}
	if _, err := AdoptScionHome(ctx, codeRunner{res: proc.Result{Stdout: "x"}, calls: new([]string)}, "/lever", "w", "/home/u/.lever/agents/p/w/home"); err == nil {
		t.Fatal("an unknown result was accepted")
	}
}
