package host

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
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
// program that asks whether the instance is up. It runs seven of
// doctor's checks (the broker, the manager, the manager's image, the VM's DNS, the
// VM's size, the memory budget and the model credential) and exits non-zero when one fails, with --json for a
// parser. Nothing is changed.
func newHealthCmd(factory BackendFactory) *cobra.Command {
	var machine, backendFlag *string
	var asJSON bool
	cmd := &cobra.Command{
		Use:          "health",
		Short:        "Say whether the instance is up: the broker, the manager, its image, the network, the memory budget and the model credential",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Long: "Run the essential checks of `lever doctor` and print a row each: the broker answers, the manager runs,\n" +
			"the manager's container runs the configured image, the VM resolves a public name (open egress),\n" +
			"the VM size, the memory budget, and that the model API takes the credential. The exit status is non-zero when one fails. With --json one object is printed:\n" +
			"{\"ok\": bool, \"checks\": [{\"name\", \"ok\", \"detail\", \"fix\"}]}. Over ssh a key asks the broker's own\n" +
			"view with the remote-verb `health`.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, b, err := resolveJailBackend(factory, *machine, *backendFlag)
			if err != nil {
				return err
			}
			if *machine != "" || *backendFlag != "" {
				return fmt.Errorf("health: it checks the instance in this directory; for another jail run `lever doctor --machine` or `--backend`")
			}
			path, err := resolveConfigPath("")
			if err != nil {
				return fmt.Errorf("health: run it from an instance root (no lever.yaml here)")
			}
			app, err := config.Load(path)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), healthTimeout)
			defer cancel()
			rep := runHealthChecks(ctx, app, stateFor(path), b, productionProbes(proc.RealRunner{}))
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

// healthTimeout bounds a whole health run: a half-dead VM must not hang the
// monitor that asks.
const healthTimeout = 60 * time.Second

// runHealthChecks runs the seven checks. A check whose own machinery fails
// (the VM is down) is a failed row, never a missing one.
func runHealthChecks(ctx context.Context, app *config.App, st state.State, b backend.Backend, probes doctorProbes) healthReport {
	_ = b.ResolveRunUser(ctx)
	var listAgents agentLister
	var lastExit exitReader
	var listErr error
	if rt, pr, err := hostRuntime(b, app, st); err != nil {
		listAgents, listErr = failingLister(err), err
	} else {
		listAgents = func(ctx context.Context, project string) ([]agentrt.Agent, error) {
			a, err := rt.List(ctx, project)
			if err != nil && listErr == nil {
				listErr = err
			}
			return a, err
		}
		if pr != nil {
			lastExit = pr.LastExit
		}
	}
	vm, vmErr := readVMSize(ctx, b)
	checks := []checkResult{
		checkBrokerAlive(st, app.EffectiveJailPort(), probes),
		checkManagerLive(ctx, b.MountDest(), app.Name, listAgents, lastExit, time.Now()),
		checkManagerImage(ctx, b.MountDest(), app.Name, app.ManagerImage(), listAgents),
		checkGuestDNS(ctx, app.ClosedInternetEgress(), b.JailRunner()),
		checkVMSize(app, vm, vmErr),
		checkMemoryBudget(app, vm),
		checkModelCredentialAccepted(ctx, app.Broker.APIKeyFile, app.Broker.OAuthTokenFile, operatorRefusalReader(st)),
	}
	// The manager and image rows say "not checked" when the agents cannot be
	// listed (the VM is down): for a health check that is a failure.
	if listErr != nil || ctx.Err() != nil {
		why := "the VM's agents could not be read"
		if ctx.Err() != nil {
			why = "the check ran out of time"
		}
		for _, i := range []int{1, 2} {
			checks[i] = checkResult{checks[i].name, false, why, "run `lever start`, or `lever doctor` for the detail"}
		}
	}
	rep := healthReport{OK: true}
	for _, c := range checks {
		// A row with a fix and ok is doctor's warning: not a failure.
		rep.Checks = append(rep.Checks, healthRow{Name: termsafe.Sanitize(c.name), OK: c.ok, Detail: termsafe.Sanitize(c.detail), Fix: termsafe.Sanitize(c.fix)})
		rep.OK = rep.OK && c.ok
	}
	return rep
}
