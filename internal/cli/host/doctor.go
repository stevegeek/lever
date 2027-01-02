package host

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/backend/lima"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/cli"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/jailabi"
	"github.com/stevegeek/lever/v2/internal/podmanrt"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/servicehost"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/termsafe"
	"github.com/stevegeek/lever/v2/internal/wire"
)

func newDoctorCmd(factory BackendFactory) *cobra.Command {
	var machine, backendFlag *string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose the instance: backend profile, broker, tool backends, agent image version, credential, agent records",
		// A failed check is a diagnosis: exit non-zero without the usage text.
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ia := loadInstanceApp()
			// A hub's directory: the hub's rows, no backend (hub_doctor.go).
			if errors.Is(ia.err, config.ErrHubConfig) && *machine == "" && *backendFlag == "" {
				return runHubDoctor(cmd, ia.path)
			}
			_, b, err := resolveJailBackendFor(factory, ia, *machine, *backendFlag)
			if err != nil {
				return err
			}
			cmd.Println(b.Profile().Summary())

			// Without a config here doctor runs away from an instance root
			// (--machine/--backend): print the profile and stop. An invalid config that is
			// present is a real fault.
			path, err := resolveConfigPath("")
			if err != nil {
				cmd.Println("(no lever.yaml here — run doctor from an instance root for broker + external-tool checks)")
				return nil
			}
			app, err := config.Load(path)
			if err != nil {
				return err
			}
			state := stateFor(path)

			probes := productionProbes(proc.RealRunner{})
			checks := runDoctorChecks(cmd.Context(), app, state, b, probes)
			if failed := printDoctorReport(cmd, checks); failed > 0 {
				return fmt.Errorf("doctor: %d check(s) failed", failed)
			}
			return nil
		},
	}
	machine, backendFlag = addJailTargetFlags(cmd)
	return cmd
}

// printDoctorReport prints one row per check and returns how many failed. It
// is the single point where check text reaches the terminal, so guest-supplied
// content (phase, container status, name, podman's stderr) is sanitized here.
func printDoctorReport(cmd *cobra.Command, checks []checkResult) int {
	failed := 0
	for _, c := range checks {
		name, detail := termsafe.Sanitize(c.name), termsafe.Sanitize(c.detail)
		if c.ok && c.fix != "" {
			// A warning row: shown with its fix, not counted.
			cmd.Printf("! %s — %s\n", name, detail)
			cmd.Printf("    fix: %s\n", termsafe.Sanitize(c.fix))
			continue
		}
		if c.ok {
			cmd.Printf("✓ %s — %s\n", name, detail)
			continue
		}
		failed++
		cmd.Printf("✗ %s — %s\n", name, detail)
		if c.fix != "" {
			cmd.Printf("    fix: %s\n", termsafe.Sanitize(c.fix))
		}
	}
	return failed
}

// runDoctorChecks evaluates every check in the order an operator reads:
// process liveness first, then each later check's prerequisites. Tests pin it.
func runDoctorChecks(ctx context.Context, app *config.App, state state.State, b backend.Backend, probes doctorProbes) []checkResult {
	// The jail runner sets XDG_RUNTIME_DIR from the run user's uid, and rootless
	// podman finds agent containers only under the right one; the default (501,
	// the OrbStack host uid) is wrong on Lima (1000). A down machine keeps the
	// default and the checks that need it report it.
	_ = b.ResolveRunUser(ctx)
	jr := b.JailRunner()
	vm, vmErr := readVMSize(ctx, b)
	// The one runtime's listing: every agent's record, the manager's
	// included, with podman's phase and container status.
	var listAgents agentLister
	var lastExit exitReader
	var recordVolumes recordVolumeReader
	var egressState egressStateReader
	var imageLabel imageLabelReader
	if rt, pr, err := hostRuntime(b, app, state); err != nil {
		listAgents = failingLister(err)
	} else {
		listAgents = rt.List
		if pr != nil {
			lastExit = pr.LastExit
			recordVolumes = recordVolumesOf(pr)
			egressState = pr.EgressState
			imageLabel = pr.ImageLabel
		}
	}
	inspectMounts := func(ctx context.Context, containerID string) ([]string, error) {
		return jail.ContainerMountTargets(ctx, jr, containerID)
	}
	inspectMountsRW := func(ctx context.Context, ref string) ([]jail.Mount, error) {
		return jail.ContainerMounts(ctx, jr, ref)
	}
	// The live half reads from the guest side, never a program in the container.
	liveMounts := func(ctx context.Context, ref string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
		return jail.ContainerLiveMounts(ctx, jr, ref, want)
	}
	probeDevice := func(ctx context.Context, ref, path string) (bool, error) {
		return jail.ContainerHasCharDevice(ctx, jr, ref, path)
	}
	inspectNetMode := func(ctx context.Context, ref string) (string, error) {
		return jail.ContainerNetworkMode(ctx, jr, ref)
	}
	// Only a time and a boolean come back from the agent's container.
	agentSession := jail.AgentProbe{R: jr}
	guestKernel := sync.OnceValues(func() (guestKernelProbe, error) { return readGuestKernelProbe(ctx, jr) })
	workerNames := make([]string, 0, len(app.Workers))
	workerDirs := make(map[string]string, len(app.Workers))
	workerClaude := make(map[string]*wire.Claude, len(app.Workers))
	for _, w := range app.Workers {
		workerNames = append(workerNames, w.Name)
		workerDirs[w.Name] = app.WorkerDir(w)
		workerClaude[w.Name] = app.WorkerClaude(w)
	}

	spawnedState, spawnedErr := brokerctl.LoadAgents(state)

	// One read of the chat state for the rows chat rooms, chat messages
	// and message queue.
	chatRep, chatWhy := chatRecordsReport(app, state)
	// One read of the broker's chat answer for the rows chat rooms and chat.
	chatLive := onceChatLive(chatLiveGetter(ctx, state))
	checks := []func() checkResult{
		func() checkResult { return checkBrokerAlive(state, app.EffectiveJailPort(), probes) },
		func() checkResult {
			return checkInstancePorts(app, state, instancePortsProbesFor(ctx, state, probes))
		},
		func() checkResult {
			return checkManagerLive(ctx, b.MountDest(), app.Name, listAgents, lastExit, time.Now())
		},
		func() checkResult {
			return checkClaudeSettings(ctx, b.MountDest(), claudeAgents(app.Name, app.ManagerClaude(), workerNames, workerClaude), listAgents, agentSession.ClaudeSettings)
		},
		func() checkResult {
			return checkBackgroundSessions(ctx, b.MountDest(), networkCheckedAgents(app.Name, workerNames), listAgents, agentSession.BackgroundSessions)
		},
		func() checkResult {
			return checkQuestions(ctx, b.MountDest(), append(networkCheckedAgents(app.Name, workerNames), liveSpawned(spawnedState)...), listAgents, agentSession.AsksQuestion)
		},
		func() checkResult { return checkJailRules(ctx, jr) },
		func() checkResult { return checkGuestDNS(ctx, app.ClosedInternetEgress(), jr) },
		func() checkResult {
			return checkPodmanStorage(ctx, func(ctx context.Context) (jail.StoreHealth, error) { return jail.ReadStoreHealth(ctx, jr) })
		},
		func() checkResult {
			return checkNestedVirt(ctx, app.NestedVirt, app.Backend == config.BackendLima, jr, jail.ContainerName(projectKey(b.MountDest()), app.Name), probeDevice)
		},
		func() checkResult {
			return checkAgentNestedVirt(ctx, b.MountDest(), app, jr, spawnedState, spawnedErr, listAgents, probeDevice)
		},
		func() checkResult {
			p, err := guestKernel()
			return checkGuestCrashRecovery(app.Backend, p, err)
		},
		func() checkResult {
			p, err := guestKernel()
			return checkGuestKernel(app, p, err)
		},
		func() checkResult {
			var p guestBootProbe
			var err error
			if app.Backend == config.BackendLima {
				p, err = readGuestBootProbe(ctx, jr)
			}
			return checkLastGuestBoot(app.Backend, state.GuestLogs(), p, err)
		},
		func() checkResult {
			var s lima.HostSwap
			var err error
			if app.Backend == config.BackendLima && runtime.GOOS == "linux" {
				var machine string
				if m, ok := b.(interface{ Machine() string }); ok {
					machine = m.Machine()
				}
				s, err = readVMHostSwap(machine)
			}
			return checkVMHostSwap(app, runtime.GOOS, s, lima.HostHasSwap(), err)
		},
		func() checkResult {
			var p asyncPFProbe
			var err error
			if app.Backend == config.BackendLima {
				p, err = readAsyncPFProbe(ctx, jr)
			}
			return checkGuestAsyncPF(app.Backend, p, err)
		},
		func() checkResult { return checkGuestSwap(ctx, app, jr) },
		func() checkResult { return checkAgentCert(state, time.Now()) },
		func() checkResult { return checkLastBringup(state, time.Now()) },
		func() checkResult { return checkToolBackends(app.Broker.Tools, app.InstanceDir(), probes) },
		func() checkResult { return checkClaudeVersion(app.ManagerImage(), app.ManagerImageTarPath(), probes) },
		func() checkResult {
			return checkLeverVersion(app.ManagerImage(), app.ManagerImageTarPath(), cli.Version, cli.VersionString(), jailabi.JailABI, probes)
		},
		func() checkResult {
			return checkManagerImage(ctx, b.MountDest(), app.Name, app.ManagerImage(), listAgents)
		},
		func() checkResult {
			return checkModelCredentialAccepted(ctx, app.Broker.APIKeyFile, app.Broker.OAuthTokenFile, operatorRefusalReader(state))
		},
		func() checkResult { return checkMcpJsonInTree(app.Tree) },
		func() checkResult { return checkTreeBackup(app, state, time.Now()) },
		func() checkResult { return checkDailyReset(app, state, time.Now()) },
		func() checkResult { return checkOperatorSkills(app, state) },
		func() checkResult { return checkDirectives(app, state) },
		func() checkResult { return checkRemote(ctx, app, state, probes, jr) },
		func() checkResult { return checkRemoteExposure(app) },
		func() checkResult { return checkChatServer(app, state) },
		func() checkResult { return checkPeerAddresses(app) },
		func() checkResult { return checkHubOrigins(app) },
		func() checkResult { return checkChatOrigins(app) },
		func() checkResult {
			return checkChatSandbox(app, chatserver.SandboxSupport(), brokerctl.ChatSandboxMode(), lastChatSandbox(state))
		},
		func() checkResult { return checkChatChild(app, state, processAlive) },
		func() checkResult { return checkChatKeys(app, state) },
		func() checkResult { return checkChatStore(app, state) },
		func() checkResult { return checkChatState(app, state) },
		func() checkResult { return checkChatRooms(state, chatRep, chatWhy, chatLive) },
		func() checkResult { return checkChatMessages(state, chatRep) },
		func() checkResult { return checkQueuedMessages(app, state, chatRep) },
		func() checkResult { return checkChatLive(chatLive) },
		func() checkResult { return checkUnanswered(chatLive) },
		func() checkResult { return checkOperatorSeen(app, state) },
		func() checkResult { return checkChatLabels(app) },
		func() checkResult { return checkVMSize(app, vm, vmErr) },
		func() checkResult { return checkMemoryBudget(app, vm) },
		func() checkResult { return checkPush(app, state) },
		func() checkResult { return checkFiles(app, state) },
		func() checkResult { return checkChatHooks(ctx, app) },
		func() checkResult { return checkVoice(app) },
		func() checkResult { return checkVoiceTool(ctx, app) },
		func() checkResult { return checkVoiceModel(app) },
		func() checkResult { return checkTTSTool(ctx, app) },
		func() checkResult { return checkTTSModel(app) },
		func() checkResult { return checkAgentMessages(app, state, liveAgentMessages(ctx, app, state)) },
		func() checkResult { return checkSentLedger(app, state) },
		func() checkResult { return checkUsageLedger(app, state, time.Now()) },
		func() checkResult { return checkWorkerSessions(app, state) },
		func() checkResult { return checkGuestClock(ctx, jr, time.Now) },
		func() checkResult {
			return checkWorkerTicketMounts(ctx, b.MountDest(), workerNames, listAgents, inspectMounts)
		},
		func() checkResult {
			return checkManagerReadOnly(ctx, b.MountDest(), app.Name, app.ManagerTreeMounts(), listAgents, inspectMountsRW, liveMounts)
		},
		func() checkResult {
			return checkSharedFolders(ctx, b.MountDest(), app, listAgents, inspectMountsRW, recordVolumes, liveMounts)
		},
		func() checkResult { return checkWorkerTreeBootstraps(app.Tree, workerDirs) },
		func() checkResult { return checkRecyclableWorkers(app.Workers) },
		func() checkResult {
			return checkOrphanRecords(ctx, b.MountDest(), app.Name, append(slices.Clone(workerNames), liveSpawned(spawnedState)...), listAgents)
		},
		func() checkResult { return checkWorkerEgress(ctx, b.MountDest(), app, listAgents, egressState) },
		func() checkResult { return checkSpawnedAgents(app, spawnedState, spawnedErr) },
		func() checkResult {
			return checkAgentImages(ctx, b.MountDest(), app, spawnedState, listAgents, imageLabel)
		},
		func() checkResult {
			return checkAgentNetwork(ctx, b.MountDest(), networkCheckedAgents(app.Name, workerNames), listAgents, inspectNetMode)
		},
	}
	out := make([]checkResult, 0, len(checks))
	for _, run := range checks {
		// A check with nothing to say (voice rows while voice is off) adds no row.
		if r := run(); r.name != "" {
			out = append(out, r)
		}
	}
	var held func(context.Context, string) bool
	if ib, ok := b.(backend.ImageBuilder); ok {
		held = ib.ImageHeld
	}
	out = append(out, checkTemplateImages(ctx, app, state, spawnedState, held)...)
	return append(out, checkServiceHosts(ctx, app, state, servicehost.Probe)...)
}

func recordVolumesOf(pr *podmanrt.Runtime) recordVolumeReader {
	return func(ctx context.Context, _, agent string) ([]jail.Mount, error) {
		vols, err := pr.Volumes(ctx, agent)
		if err != nil {
			return nil, err
		}
		out := make([]jail.Mount, 0, len(vols))
		for _, v := range vols {
			out = append(out, jail.Mount{Source: v.Source, Destination: v.Target, RW: !v.ReadOnly})
		}
		return out, nil
	}
}
