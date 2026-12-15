package host

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
)

// healthRow is one line of `lever health --json`.
type healthRow struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// healthReport is the whole of it. OK is that every row is OK.
type healthReport struct {
	OK     bool        `json:"ok"`
	Checks []healthRow `json:"checks"`
}

// newHealthCmd is `lever health`: the essentials of `lever doctor`, for a
// program that asks whether the instance is up. It runs five of doctor's
// checks (the broker, the manager, the manager's image, the VM's DNS and the
// memory budget) and exits non-zero when one fails, with --json for a
// parser. Nothing is changed.
func newHealthCmd(factory BackendFactory) *cobra.Command {
	var machine, backendFlag *string
	var asJSON bool
	cmd := &cobra.Command{
		Use:          "health",
		Short:        "Say whether the instance is up: the broker, the manager, its image, the network and the memory budget",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Long: "Run the essential checks of `lever doctor` and print a row each: the broker answers, the manager runs,\n" +
			"the manager's container runs the configured image, the VM resolves a public name (open egress), and\n" +
			"the memory budget. The exit status is non-zero when one fails. With --json one object is printed:\n" +
			"{\"ok\": bool, \"checks\": [{\"name\", \"ok\", \"detail\", \"fix\"}]}. Over ssh a key asks the broker's own\n" +
			"view with the remote-verb `health`.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, b, err := resolveJailBackend(factory, *machine, *backendFlag)
			if err != nil {
				return err
			}
			path, err := resolveConfigPath("")
			if err != nil {
				return fmt.Errorf("health: run it from an instance root (no lever.yaml here)")
			}
			app, err := config.Load(path)
			if err != nil {
				return err
			}
			rep := runHealthChecks(cmd.Context(), app, stateFor(path), b, productionProbes(proc.RealRunner{}))
			if asJSON {
				printJSONLine(cmd, rep)
			} else {
				for _, r := range rep.Checks {
					mark := "✓"
					if !r.OK {
						mark = "✗"
					}
					cmd.Printf("%s %s — %s\n", mark, r.Name, r.Detail)
					if !r.OK && r.Fix != "" {
						cmd.Printf("    fix: %s\n", r.Fix)
					}
				}
			}
			if !rep.OK {
				return cli.WithExitCode(fmt.Errorf("health: the instance is not healthy"), 1)
			}
			return nil
		},
	}
	machine, backendFlag = addJailTargetFlags(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print one JSON object: ok and a row for each check")
	return cmd
}

// runHealthChecks runs the five checks. A check whose own machinery fails
// (the VM is down) is a failed row, never a missing one.
func runHealthChecks(ctx context.Context, app *config.App, st state.State, b backend.Backend, probes doctorProbes) healthReport {
	_ = b.ResolveRunUser(ctx)
	var listAgents agentLister
	var lastExit exitReader
	if rt, pr, err := hostRuntime(b, app, st); err != nil {
		listAgents = failingLister(err)
	} else {
		listAgents = rt.List
		if pr != nil {
			lastExit = pr.LastExit
		}
	}
	checks := []checkResult{
		checkBrokerAlive(st, app.EffectiveJailPort(), probes),
		checkManagerLive(ctx, b.MountDest(), app.Name, listAgents, lastExit, time.Now()),
		checkManagerImage(ctx, b.MountDest(), app.Name, app.ManagerImage(), listAgents),
		checkGuestDNS(ctx, app.ClosedInternetEgress(), b.JailRunner()),
		checkMemoryBudget(app),
	}
	rep := healthReport{OK: true}
	for _, c := range checks {
		// A row with a fix and ok is doctor's warning: not a failure.
		rep.Checks = append(rep.Checks, healthRow{Name: termsafe.Sanitize(c.name), OK: c.ok, Detail: termsafe.Sanitize(c.detail), Fix: termsafe.Sanitize(c.fix)})
		rep.OK = rep.OK && c.ok
	}
	return rep
}
