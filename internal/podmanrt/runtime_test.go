package podmanrt

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/proc"
)

func writeRaw(s *Store, body string) error { return os.WriteFile(s.path, []byte(body), 0o600) }

func TestNewChecksConfig(t *testing.T) {
	good := func() Config {
		c := testConfig(t)
		c.Runner = proc.NewFakeRunner()
		c.LockDir, c.InstructionsDir = "/state/locks", "/state/instructions"
		return c
	}
	if _, err := New(good()); err != nil {
		t.Fatalf("good config: %v", err)
	}
	for name, mut := range map[string]func(*Config){
		"no runner":           func(c *Config) { c.Runner = nil },
		"no store":            func(c *Config) { c.Store = nil },
		"instance id":         func(c *Config) { c.InstanceID = "x" },
		"project flag":        func(c *Config) { c.Project = "-x" },
		"project slash":       func(c *Config) { c.Project = "a/b" },
		"uid":                 func(c *Config) { c.UID = "1000;x" },
		"relative lock dir":   func(c *Config) { c.LockDir = "locks" },
		"relative instr dir":  func(c *Config) { c.InstructionsDir = "i" },
		"tree with comma":     func(c *Config) { c.Tree = "/a,b" },
		"guest home root":     func(c *Config) { c.GuestHome = "/" },
		"guest home tilde":    func(c *Config) { c.GuestHome = "/home/~x" },
		"guest home dollar":   func(c *Config) { c.GuestHome = "/home/$x" },
		"guest home colon":    func(c *Config) { c.GuestHome = "/home/a:b" },
		"guest home relative": func(c *Config) { c.GuestHome = "home" },
	} {
		t.Run(name, func(t *testing.T) {
			c := good()
			mut(&c)
			if _, err := New(c); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestPaths(t *testing.T) {
	c := testConfig(t)
	c.Runner = proc.NewFakeRunner()
	c.LockDir, c.InstructionsDir = "/state/locks", "/state/instructions"
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		ContainerName("proj", "worker"): "proj--worker",
		r.HomesRoot():                   "/home/lever/.lever/agents/proj",
		r.HomeDir("worker"):             "/home/lever/.lever/agents/proj/worker/home",
		r.StartDir("worker"):            "/run/user/501/lever/tickets/worker",
		r.EnvFile("worker"):             "/run/user/501/lever/env/worker.env",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestResolveGuestHome(t *testing.T) {
	fr := proc.NewFakeRunner()
	fr.Script("timeout", proc.Result{Stdout: "/home/lever"})
	h, err := ResolveGuestHome(context.Background(), fr)
	if err != nil || h != "/home/lever" {
		t.Fatalf("ResolveGuestHome = %q, %v", h, err)
	}
	if got := fr.Calls[0].Args[2:]; len(got) != 3 || got[0] != "sh" || got[1] != "-c" || got[2] != guestHomeScript {
		t.Fatalf("call = %q", fr.Calls[0].Argv())
	}
	for _, out := range []string{"", "/", "relative", "/home/a,b", "/home/a\n", "/home/$USER", "/home/~", "/home/a/../b"} {
		fr := proc.NewFakeRunner()
		fr.Script("timeout", proc.Result{Stdout: out})
		if h, err := ResolveGuestHome(context.Background(), fr); err == nil {
			t.Errorf("%q accepted as %q", out, h)
		}
	}
	fr = proc.NewFakeRunner()
	if _, err := ResolveGuestHome(context.Background(), fr); !errors.Is(err, proc.ErrUnscripted) {
		t.Fatalf("a failed call: %v", err)
	}
}

func TestVerbsAreStubs(t *testing.T) {
	r := testRuntime(t, proc.NewFakeRunner())
	ctx := context.Background()
	for name, err := range map[string]error{
		"Start":       r.Start(ctx, agentrt.StartOpts{Worker: "w"}),
		"Resume":      r.Resume(ctx, "w", ""),
		"ResumeTask":  r.ResumeTask(ctx, "w", "", "t"),
		"ResumeForce": r.ResumeForce(ctx, "w", ""),
		"Stop":        r.Stop(ctx, "w", ""),
		"Suspend":     r.Suspend(ctx, "w", ""),
	} {
		if !errors.Is(err, errNotImplemented) {
			t.Errorf("%s = %v", name, err)
		}
	}
}
