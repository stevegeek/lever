// Command lever-upgrade-1x carries a Lever 1.x install over to 2.0. Lever
// itself holds no upgrade code; this separate tool does, run by hand from
// the instance root (the directory of lever.yaml):
//
//	lever-upgrade-1x export   # with Lever 1.x installed and up
//	# install Lever 2.0
//	lever-upgrade-1x import
//	lever up
//
// An instance imported before runs it once more, with lever stopped:
//
//	lever-upgrade-1x convert-chat
//
// See docs-site/_guides/upgrade-from-1x.md and internal/upgrade1x.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stevegeek/lever/internal/backend/lima"
	"github.com/stevegeek/lever/internal/backend/registry"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/buildstamp"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/upgrade1x"
	"github.com/stevegeek/lever/internal/upgrade1x/hubauth"
	"github.com/stevegeek/lever/internal/upgrade1x/hubread"
)

// Version is stamped by the Makefile (-X main.Version=...).
var Version = "dev"

// hubEndpoint is where the 1.x hub listens in the VM.
const hubEndpoint = "http://127.0.0.1:8080"

const usage = `usage: lever-upgrade-1x <command> [flags]

Carries a Lever 1.x install over to 2.0. Run it from the instance root (the
directory of lever.yaml). See the upgrade guide.

commands:
  export   with Lever 1.x installed and up: read the hub into the bundle
           (<state>/upgrade/1x-bundle), then stop the 1.x instance
  import   with Lever 2.0 installed: move the agents, import the chat
           history, remove scion from the VM; then run ` + "`lever up`" + `
  convert-chat
           with Lever 2.0 installed and stopped: write the chat history an
           import wrote as ordinary messages; Lever 2.0.0-beta.2 and later
           show no other kind
  version  print this tool's version
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "lever-upgrade-1x: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errors.New("no command")
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "the instance's lever.yaml (default: ./lever.yaml)")
	var lever *string
	var skipChat *bool
	switch cmd {
	case "export":
		lever = fs.String("lever", "lever", "the Lever 1.x binary that stops the instance")
	case "import":
		skipChat = fs.Bool("skip-chat", false, "go on without importing the chat history (it stays in the bundle)")
	case "convert-chat":
	case "version":
		fmt.Fprintln(stdout, buildstamp.Describe(Version))
		return nil
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s takes no arguments", cmd)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cmd == "convert-chat" {
		return convertChat(*cfgPath, stdout)
	}
	env, err := buildEnv(ctx, *cfgPath, stdout)
	if err != nil {
		return err
	}
	if cmd == "export" {
		env.StopLever1x = stopLever1x(*lever, filepath.Dir(env.ConfigPath), stdout, stderr)
		return upgrade1x.Export(ctx, env.Env)
	}
	return upgrade1x.Import(ctx, env.Env, upgrade1x.ImportOpts{SkipChat: *skipChat})
}

// convertChat needs neither the VM nor a 1.x config.
func convertChat(cfgPath string, out io.Writer) error {
	cfgPath, err := configPath(cfgPath)
	if err != nil {
		return err
	}
	app, err := config.LoadNoHostChecks(cfgPath)
	if err != nil {
		return fmt.Errorf("loading %s: %w", cfgPath, err)
	}
	return upgrade1x.ConvertChat(&upgrade1x.Env{App: app, State: state.ForConfig(filepath.Dir(cfgPath)), Out: out})
}

// configPath is p, or lever.yaml in the working directory.
func configPath(p string) (string, error) {
	if p != "" {
		return p, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, config.CanonicalName), nil
}

type cmdEnv struct {
	*upgrade1x.Env
	ConfigPath string
}

func buildEnv(ctx context.Context, cfgPath string, out io.Writer) (cmdEnv, error) {
	cfgPath, err := configPath(cfgPath)
	if err != nil {
		return cmdEnv{}, err
	}
	app, err := config.LoadLever1x(cfgPath)
	if err != nil {
		return cmdEnv{}, fmt.Errorf("loading %s: %w (apart from its scion: block and remote.landing, it must load under Lever 2.0's format; see the upgrade guide)", cfgPath, err)
	}
	st := state.ForConfig(filepath.Dir(cfgPath))
	machine := "lever-" + app.Name
	be, err := registry.Select(app.Backend, proc.RealRunner{}, machine)
	if err != nil {
		return cmdEnv{}, err
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = be.ResolveRunUser(rctx)
	cancel()
	if err != nil {
		return cmdEnv{}, fmt.Errorf("the VM %s does not answer (%v). It must be running: export runs while Lever 1.x is up, and import needs the VM export left running (if it was stopped since, start it: `limactl start %s` on Lima, `orb start %s` on OrbStack)", machine, err, machine, machine)
	}
	jr := be.JailRunner()
	root := jail.New(jail.Config{Host: proc.RealRunner{}, Prefix: rootPrefix(app.Backend, machine), UID: "0"})
	target, _ := url.Parse(hubEndpoint)
	runUser := be.RunUser()
	prefix := func() []string {
		argv, err := registry.JailArgv(app.Backend, machine, runUser)
		if err != nil {
			return nil
		}
		return argv
	}
	e := &upgrade1x.Env{
		App: app, State: st, Out: out,
		Jail: jr, Root: root,
		JailMount: be.MountDest(), JailUID: be.RunUID(),
		Version: buildstamp.Describe(Version),
		Hub:     hubread.Hub{Target: target, DialContext: hubread.JailDial(prefix)},
		GuestClock: func(ctx context.Context) (hubauth.Clock, error) {
			return guestClock(ctx, jr)
		},
		Runtime: func() (*podmanrt.Runtime, error) {
			id, err := st.ReadInstanceID()
			if err != nil {
				return nil, err
			}
			return brokerctl.HostRuntime(app, st, jr, be.RunUID(), id, "")
		},
	}
	return cmdEnv{Env: e, ConfigPath: cfgPath}, nil
}

// rootPrefix runs a command as root in the VM.
func rootPrefix(backend, machine string) []string {
	if backend == config.BackendLima {
		return append(lima.JailPrefix(machine), "sudo", "-n")
	}
	return []string{"orb", "-u", "root", "-m", machine}
}

// guestClock reads the VM's clock: the hub checks an assertion's times
// against it, and their lifetime is too short to absorb an unknown skew.
func guestClock(ctx context.Context, jr proc.Runner) (hubauth.Clock, error) {
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, 64), 15*time.Second)
	defer cancel()
	before := time.Now()
	res, err := jr.Run(ctx, nil, "date", "-u", "+%s")
	after := time.Now()
	if err != nil {
		return hubauth.Clock{}, fmt.Errorf("could not read the VM's clock: %w", err)
	}
	epoch, err := strconv.ParseInt(strings.TrimSpace(res.Stdout), 10, 64)
	if err != nil {
		return hubauth.Clock{}, errors.New("could not read the VM's clock: unexpected `date` output")
	}
	return hubauth.ClockFromGuestEpoch(epoch, before.Add(after.Sub(before)/2)), nil
}

// stopLever1x runs `lever stop --keep-vm` with the 1.x binary in the
// instance root: the agents are suspended, the hub and the host daemons
// stopped, and the VM stays up for the rest of the export and for import.
func stopLever1x(lever, dir string, stdout, stderr io.Writer) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		c := exec.CommandContext(ctx, lever, "stop", "--keep-vm")
		c.Dir, c.Stdout, c.Stderr = dir, stdout, stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("`%s stop --keep-vm`: %w", lever, err)
		}
		return nil
	}
}
