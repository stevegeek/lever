package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/cli"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/httpjson"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/voice"
	"github.com/stevegeek/lever/internal/webpush"
)

func newRemoteCmd(bf BackendFactory) *cobra.Command {
	c := &cobra.Command{Use: "remote", Short: "Run / inspect the remote-access proxy (behind tailscale serve or another authenticating front)"}
	c.AddCommand(newRemoteServeCmd(bf), newRemoteStatusCmd())
	return c
}

func newRemoteServeCmd(bf BackendFactory) *cobra.Command {
	return &cobra.Command{
		Use:   "serve [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Run the remote-access proxy (foreground)",
		RunE: func(cmd *cobra.Command, args []string) error {
			daemonLogging(cmd, "remote-proxy")
			path, app, err := loadRemoteApp(args)
			if err != nil {
				return err
			}
			st := stateFor(path)
			// The proxy is what lets a contact in: the same gate as apply.
			if err := checkContactGate(app, st); err != nil {
				return err
			}
			printContactSessionWarnings(cmd, app, st)
			auditFn, auditCloser, err := remoteproxy.OpenAudit(st.RemoteAudit())
			if err != nil {
				return err
			}
			defer auditCloser.Close()

			handler, push, err := buildRemoteHandler(app, st, path, auditFn, cmd.ErrOrStderr())
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			// The push and the chat event stream share the proxy's context, and the
			// serve waits for both to end.
			pushDone, eventsDone := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(pushDone)
				if push != nil {
					push.Run(ctx)
				}
			}()
			go func() {
				defer close(eventsDone)
				remoteproxy.RunChatEvents(ctx, handler)
			}()
			printRemoteWarnings(cmd, app)
			cmd.Printf("remote proxy %q serving on %s, identity header %s\n",
				app.Name, app.RemoteListenAddr(), app.EffectiveRemoteIdentityHeader())
			if app.VoiceOn() {
				cmd.Printf("dictation on: through lever-tool-whisper's socket %s\n", app.Remote.Voice.Socket)
				if app.EffectiveReadAloud() == config.ReadAloudServer {
					cmd.Printf("read-aloud with server voices: through lever-tool-tts's socket %s (the device's voices when it is down)\n", app.Remote.Voice.SpeakSocket)
				}
			}
			err = serveRemote(ctx, app, st, handler)
			stop()
			<-pushDone
			<-eventsDone
			return err
		},
	}
}

// loadRemoteApp loads the config for `remote serve` and applies the two gates
// every proxy start must pass.
func loadRemoteApp(args []string) (string, *config.App, error) {
	path, err := resolveConfigPath(argOrEmpty(args))
	if err != nil {
		return "", nil, err
	}
	app, err := config.Load(path)
	if err != nil {
		return "", nil, err
	}
	if !app.RemoteEnabled() {
		return "", nil, errRemoteDisabled
	}
	return path, app, nil
}

// buildRemoteHandler builds the proxy from lever.yaml and the broker's
// operator socket.
func buildRemoteHandler(app *config.App, st state.State, configPath string, auditFn func(remoteproxy.AuditLine), warn io.Writer) (handler http.Handler, push *remoteproxy.Push, err error) {
	push, err = remotePush(app, st, auditFn, warn)
	if err != nil {
		return nil, nil, err
	}
	records := remoteAgentStates(app, st)
	chat := remoteChat(app, st)
	cfg := remoteproxy.Config{
		ServeHost: remoteServeHost(app.Remote.BaseURL),
		// Lets the Host gate admit `lever doctor`'s loopback /healthz probe on this
		// one port.
		ListenPort:         app.EffectiveRemotePort(),
		AllowedUsers:       app.Remote.Logins(),
		LoginCurrent:       remoteLoginCurrent(app, st),
		IdentityHeader:     app.EffectiveRemoteIdentityHeader(),
		TrustForwardedHost: app.Remote.TrustForwardedHost,
		BindHost:           remoteBindHost(app),
		Audit:              auditFn,
		// The broker keeps and decides every room (remote_chat.go).
		Chat: remoteChatBackend(chat),
		// The tier of every login (remoteproxy.authorize): a login in neither
		// list is refused.
		Operators: app.Remote.LoginsWithTier(config.TierOperator),
		Contacts:  remoteContacts(app),
		// The handles the rooms name people by: the page's "To me" and the push.
		Handles: remoteHandles(app),
		// A contact's file and wake reach an agent only while its session started
		// fresh with the current skill on disk (contactSession); the broker checks
		// a contact's post itself.
		ContactSession:  func(agent string) error { return contactSession(app, st, agent) },
		ChatAgent:       remoteChatAgent(app),
		ChatCentral:     remoteChatCentral(app),
		Peers:           remotePeers(app),
		HubOrigins:      slices.Clone(app.Remote.HubOrigins),
		HubTyping:       app.Remote.HubTyping,
		Workers:         remoteWorkers(app),
		Spawned:         remoteSpawned(app, st),
		SpawnedRecord:   remoteSpawnedRecord(app, st),
		ContactSee:      remoteContactSee(app),
		AgentRecords:    records,
		Labels:          remoteLabels(app),
		Wake:            remoteWake(app, st),
		NewConversation: remoteNewConversation(app, st, configPath),
		Live:            remoteLive(app, st),
		ManagerVerb:     remoteManagerVerb(app, st, configPath),
		AgentVerb:       remoteAgentVerb(app, st),
		ManagerLine:     remoteManagerLine(app, st),
		AgentInfo:       remoteAgentInfo(app, st),
		Push:            push,
		Files:           remoteFiles(app, st),
		Voice:           remoteVoiceConfig(app),
		// Page rooms and starting an agent (remote_roomadmin.go).
		RoomAdmin: remoteRoomAdmin(remoteAdmin(app, st)),
		Spawner:   remoteSpawner(app, remoteAdmin(app, st)),
		// The web terminal, through the broker (remote_terminal.go).
		Terminal: remoteTerminal(app, st),
	}
	return remoteproxy.NewHandler(cfg), push, nil
}

// remoteVoiceConfig sends each checked clip to lever-tool-whisper's socket and,
// with read_aloud: server, each spoken part to lever-tool-tts's socket. Nil
// when off.
func remoteVoiceConfig(app *config.App) *remoteproxy.VoiceConfig {
	if !app.VoiceOn() {
		return nil
	}
	c := &voice.DictateClient{Socket: app.Remote.Voice.Socket}
	vc := &remoteproxy.VoiceConfig{MaxSeconds: app.EffectiveVoiceMaxSeconds(), Excluded: app.VoiceExcludedLogins(),
		ReadAloud: app.EffectiveReadAloud() != config.ReadAloudOff,
		NotSent:   func(err error) bool { return errors.Is(err, voice.ErrNotSent) },
		Available: c.Available, Transcribe: c.Transcribe}
	if app.EffectiveReadAloud() == config.ReadAloudServer {
		s := &voice.SpeakClient{Socket: app.Remote.Voice.SpeakSocket}
		vc.Speech = &remoteproxy.SpeechConfig{Available: s.Available, Speak: s.Speak,
			NotSent: func(err error) bool { return errors.Is(err, voice.ErrSpeakNotSent) }}
	}
	return vc
}

// pushTestHosts is a test-only exception: remote.push.test_hosts and
// LEVER_PUSH_TEST_HOSTS must name the same 127.0.0.1 addresses. Either alone is
// an error, so neither a stray shell variable nor a copied config key widens
// where the proxy may connect.
func pushTestHosts(app *config.App, env string) (webpush.TestHosts, error) {
	fromEnv, err := webpush.ParseTestHosts(env)
	if err != nil {
		return nil, err
	}
	fromCfg, err := webpush.ParseTestHosts(strings.Join(app.Remote.Push.TestHosts, ","))
	if err != nil {
		return nil, err
	}
	if !maps.Equal(fromEnv, fromCfg) {
		return nil, fmt.Errorf("remote.push: the test push hosts need both remote.push.test_hosts and %s, naming the same "+
			"127.0.0.1:<port> addresses (config %q, environment %q); TEST ONLY — for a real instance set neither",
			webpush.TestHostsEnv, strings.Join(app.Remote.Push.TestHosts, ","), env)
	}
	return fromEnv, nil
}

// remotePush builds the Web Push service of a proxy or a hub, or nil when off. A malformed
// LEVER_PUSH_TEST_HOSTS stops the serve; a fault in the push files keeps the
// proxy serving with push off, and says so.
func remotePush(app *config.App, st state.State, auditFn func(remoteproxy.AuditLine), warn io.Writer) (*remoteproxy.Push, error) {
	if !app.PushOn() {
		return nil, nil
	}
	if brokerctl.StateInsideTree(app, st) {
		fmt.Fprintf(warn, "lever: warning: remote.push is on, but the state directory is inside the tree, where agents could read "+
			"the push key and subscriptions: push stays off\n")
		return nil, nil
	}
	test, err := pushTestHosts(app, os.Getenv(webpush.TestHostsEnv))
	if err != nil {
		return nil, err
	}
	if len(test) > 0 {
		fmt.Fprintf(warn, "lever: warning: %s=%s: TEST ONLY — this process may push over plain http to those loopback addresses\n",
			webpush.TestHostsEnv, os.Getenv(webpush.TestHostsEnv))
	}
	p, err := remoteproxy.NewPush(remoteproxy.PushOptions{Dir: st.PushDir(), Subject: app.Remote.Push.Subject,
		TestHosts: test, Logins: app.Remote.Logins(), Audit: auditFn})
	if err != nil {
		fix := ""
		if errors.Is(err, webpush.ErrBadKey) || errors.Is(err, remoteproxy.ErrBadPushStore) {
			fix = "; remove that file and restart the proxy"
			if app.IsHub() {
				fix = "; remove that file and restart the hub's service"
			}
		}
		fmt.Fprintf(warn, "lever: warning: remote.push: %v: push stays off%s (see `lever doctor`)\n", err, fix)
		return nil, nil
	}
	return p, nil
}

// remoteChatAgent is the manager, whose agent name is the instance name; empty
// when remote access is off.
func remoteChatAgent(app *config.App) string {
	if !app.RemoteEnabled() {
		return ""
	}
	return app.Name
}

// remoteHandles is each person's handle by login, as the broker's rooms
// have them (brokerctl.RoomsConfig).
func remoteHandles(app *config.App) map[string]string {
	h, _ := app.Handles()
	return h
}

func remoteContacts(app *config.App) map[string][]string {
	out := map[string][]string{}
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierContact {
			out[u.Login] = u.Agents
		}
	}
	return out
}

func remoteContactSee(app *config.App) map[string][]string {
	out := map[string][]string{}
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierContact && len(u.See) > 0 {
			out[u.Login] = u.See
		}
	}
	return out
}

func remoteWorkers(app *config.App) []string {
	out := make([]string, len(app.Workers))
	for i, w := range app.Workers {
		out[i] = w.Name
	}
	return out
}

// remoteSpawned reads the broker's registry of spawned agents over the 0600
// operator socket. Nil
// when no template is configured, or when the state directory is inside the
// tree: the broker then binds no operator socket and keeps no registry.
func remoteSpawned(app *config.App, st state.State) func(ctx context.Context) ([]remoteproxy.SpawnedAgent, error) {
	if len(app.Templates) == 0 || brokerctl.StateInsideTree(app, st) {
		return nil
	}
	sock := st.OperatorSock()
	return func(ctx context.Context) ([]remoteproxy.SpawnedAgent, error) {
		var resp broker.AgentListResponse
		// Live agents only: tombstones are never pruned, and the reply is
		// bounded. A destroyed agent's link reads its one record
		// (remoteSpawnedRecord).
		if err := operatorGet(ctx, sock, broker.PathOperatorAgentList+"?registry=1", &resp); err != nil {
			return nil, err
		}
		out := make([]remoteproxy.SpawnedAgent, 0, len(resp.Agents))
		for _, a := range resp.Agents {
			out = append(out, spawnedOf(a))
		}
		return out, nil
	}
}

// spawnedOf is a broker registry entry as the remote proxy reads it.
func spawnedOf(a broker.AgentEntry) remoteproxy.SpawnedAgent {
	s := remoteproxy.SpawnedAgent{Name: a.Name, Template: a.Template, Label: a.Label, State: a.State,
		Orphaned: a.Orphaned, DestroyedAt: a.DestroyedAt, Transcript: a.Transcript}
	if a.WaitingSince != nil {
		s.WaitingSince = *a.WaitingSince
	}
	return s
}

// remoteSpawnedRecord is remote.Spawned's one-record read, destroyed agents
// included; nil when remoteSpawned is.
func remoteSpawnedRecord(app *config.App, st state.State) func(ctx context.Context, name string) (remoteproxy.SpawnedAgent, bool, error) {
	if remoteSpawned(app, st) == nil {
		return nil
	}
	sock := st.OperatorSock()
	return func(ctx context.Context, name string) (remoteproxy.SpawnedAgent, bool, error) {
		var resp broker.AgentListResponse
		if err := operatorGet(ctx, sock, broker.PathOperatorAgentList+"?all=1&registry=1&name="+url.QueryEscape(name), &resp); err != nil {
			return remoteproxy.SpawnedAgent{}, false, err
		}
		for _, a := range resp.Agents {
			if a.Name == name {
				return spawnedOf(a), true, nil
			}
		}
		return remoteproxy.SpawnedAgent{}, false, nil
	}
}

// remoteFiles is remote.files, or nil when off. The ledger stays off when the
// state directory is inside the tree, where an agent could write a record.
func remoteFiles(app *config.App, st state.State) *remoteproxy.FilesConfig {
	if !app.FilesOn() {
		return nil
	}
	c := &remoteproxy.FilesConfig{Tree: app.Tree, Workspaces: app.AgentWorkspaces(),
		MaxBytes: app.EffectiveFilesMaxBytes(), Extensions: app.EffectiveFilesExtensions(),
		NoUploads: !app.FilesUploadsOn(), NoShares: !app.FilesSharesOn(), Excluded: app.FilesExcludedLogins()}
	if !brokerctl.StateInsideTree(app, st) {
		c.LedgerDir = st.FilesLedger()
	}
	return c
}

func remoteLabels(app *config.App) func() map[string]string {
	if app.Remote.LabelsFile == "" {
		return nil
	}
	return (&remoteproxy.LabelSource{Tree: app.Tree, Rel: app.Remote.LabelsFile}).Labels
}

// remoteAgentStates reads the agents' states from the broker's 0600
// operator socket, through a short shared cache. Nil when the state
// directory is inside the tree: the broker then binds no operator socket,
// and every state reads unknown.
func remoteAgentStates(app *config.App, st state.State) func(context.Context) (map[string]remoteproxy.AgentRecord, error) {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	client := udsClient(st.OperatorSock())
	return cachedAgentRecords(func(ctx context.Context) ([]broker.AgentState, error) {
		var out []broker.AgentState
		err := httpjson.Get(ctx, client, udsURL+broker.PathOperatorAgentsState, &out)
		return out, err
	}, time.Now)
}

// agentRecordsTTL bounds how stale the chat page's states may be; the page
// polls every few seconds during a wake.
const agentRecordsTTL = 3 * time.Second

// strandedCreatedAfter is how long the chat page lets a running record sit
// over a container podman lists as created before it shows the agent down. A
// start leaves created within seconds (the image is pulled before the
// create); one a guest kill interrupted between create and start stays
// there (T0314). The chat page sees no history of the record, so it goes by
// time; the broker's resume checks podman before it recovers one.
const strandedCreatedAfter = 2 * time.Minute

// createdGap is the longest gap between two refreshes over which the chat
// page keeps counting how long a record has sat over a created container.
// An open page lists agents every 15 s (chatui LIST_MS); a throttled hidden
// tab starts the count again once it polls steadily.
const createdGap = 30 * time.Second

// createdSpan is when refreshes first and last saw a running record over a
// created container, with no gap longer than createdGap between them.
type createdSpan struct{ first, last time.Time }

// agentRecordsRefresh bounds one state list, which runs on its own context.
const agentRecordsRefresh = 10 * time.Second

// errAgentListPanicked is not cached, so the next caller refreshes again.
var errAgentListPanicked = errors.New("the agent state list failed unexpectedly")

type agentFlight struct {
	done chan struct{}
	recs map[string]remoteproxy.AgentRecord
	err  error
}

// cachedAgentRecords wraps the broker's agent states in a short cache keyed
// by name. Every login and the contact fence share it, so no caller may
// spoil it for the others:
//
//   - one refresh at a time, on its own context, so a caller that gives up
//     does not cancel the list others wait on;
//   - a caller waits only as long as its own context allows, and no lock is
//     held across the broker call;
//   - a broker error is cached for the TTL, but never a context-class
//     error, which says nothing about the broker.
func cachedAgentRecords(list func(context.Context) ([]broker.AgentState, error), now func() time.Time) func(context.Context) (map[string]remoteproxy.AgentRecord, error) {
	var (
		mu     sync.Mutex
		at     time.Time
		recs   map[string]remoteproxy.AgentRecord
		lerr   error
		flight *agentFlight
		// createdSince: when a refresh first saw each running record over a
		// created container, and last saw it so (by name). Only refresh
		// touches it, one at a time.
		createdSince = map[string]createdSpan{}
	)
	refresh := func(f *agentFlight, ctx context.Context) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentRecordsRefresh)
		defer cancel()
		agents, err := func() (agents []broker.AgentState, err error) {
			// A panic here would end the proxy and leave the flight open for good.
			defer func() {
				if recover() != nil {
					agents, err = nil, errAgentListPanicked
				}
			}()
			return list(ctx)
		}()
		if err == nil {
			f.recs = map[string]remoteproxy.AgentRecord{}
			seen := map[string]createdSpan{}
			for _, a := range agents {
				if !broker.IsAgentName(a.Name) {
					continue
				}
				rec := agentRecordOf(a)
				if rec.Phase == agentrt.PhaseRunning && a.ContainerCreated {
					t := now()
					span, ok := createdSince[a.Name]
					// Refreshes run only while someone polls: after a gap the record may
					// have started and come back over created since, so the count starts
					// again.
					if !ok || t.Sub(span.last) > createdGap {
						span.first = t
					}
					span.last = t
					seen[a.Name] = span
					rec.ContainerDown = t.Sub(span.first) >= strandedCreatedAfter
				}
				f.recs[a.Name] = rec
			}
			createdSince = seen
		}
		f.err = err
		mu.Lock()
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, errAgentListPanicked) {
			recs, lerr, at = f.recs, err, now()
		}
		flight = nil
		mu.Unlock()
		close(f.done)
	}
	records := func(ctx context.Context) (map[string]remoteproxy.AgentRecord, error) {
		mu.Lock()
		if !at.IsZero() && now().Sub(at) < agentRecordsTTL {
			r, e := recs, lerr
			mu.Unlock()
			if e != nil {
				return nil, e
			}
			return maps.Clone(r), nil
		}
		f := flight
		if f == nil {
			f = &agentFlight{done: make(chan struct{})}
			flight = f
			go refresh(f, ctx)
		}
		mu.Unlock()
		select {
		case <-f.done:
			if f.err != nil {
				return nil, f.err
			}
			return maps.Clone(f.recs), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return records
}

// agentRecordOf reduces the broker's state of an agent to what the chat page
// may show. The broker already reduced phase and activity to known words;
// they pass the same check again here.
func agentRecordOf(a broker.AgentState) remoteproxy.AgentRecord {
	return remoteproxy.AgentRecord{Phase: agentrt.PhaseLabel(a.Phase),
		Activity: agentrt.ActivityLabel(a.Activity), ContainerDown: a.ContainerDown}
}

// remoteWake asks the broker's 0600 operator socket, the host user's own
// channel, to resume a worker for the chat login (its narrower rules: For).
// The broker derives the login's tier itself. Nil when the state directory
// is inside the tree: the broker then binds no operator socket.
func remoteWake(app *config.App, st state.State) func(ctx context.Context, login, worker string) error {
	if brokerctl.StateInsideTree(app, st) {
		return nil
	}
	client := udsClient(st.OperatorSock())
	return func(ctx context.Context, login, worker string) error {
		// The broker's refusal reason rides in a header that httpjson does
		// not keep; a recording transport per call reads it.
		rec := &reasonRecorder{base: client.Transport}
		c := *client
		c.Transport = rec
		err := httpjson.Post(ctx, &c, udsURL+broker.PathOperatorWorkerResume,
			broker.WorkerResumeRequest{For: &broker.ResumeFor{Worker: worker, Login: login}}, nil)
		if err != nil {
			return &remoteproxy.WakeError{Status: httpjson.Status(err), Reason: rec.reason, Err: err}
		}
		return nil
	}
}

// reasonRecorder keeps the broker's refusal reason header of the answer it
// carries.
type reasonRecorder struct {
	base    http.RoundTripper
	reason  string
	changed bool // the broker's X-Lever-Changed
}

func (r *reasonRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	base := r.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if resp != nil {
		r.reason = resp.Header.Get(broker.ReasonHeader)
		r.changed = resp.Header.Get(broker.ChangedHeader) == "true"
	}
	return resp, err
}

// serveRemote stamps the config this process actually loaded. apply reuses a
// live proxy only when the stamp matches, and a proxy can be started by hand,
// so stamping here keeps a hand-started proxy from inheriting the record of
// an apply-started one. See ServeConfig.Stamp.
func serveRemote(ctx context.Context, app *config.App, st state.State, handler http.Handler) error {
	return remoteproxy.Serve(ctx, remoteproxy.ServeConfig{
		Port: app.EffectiveRemotePort(),
		Bind: app.EffectiveRemoteBind(),
		// config.validateRemoteBind already refused every address the jail could reach
		// and an unacknowledged wildcard.
		AllowNonLoopback: !app.RemoteBindLoopback(),
		Handler:          handler,
		PIDPath:          st.RemotePID(),
		Stamp: func() error {
			return st.WriteRemoteStamp(cli.VersionString(), brokerctl.RemoteConfigHash(app, st))
		},
	})
}

// remoteBindHost is the specific bind address (loopback included, so a front
// that rewrites Host to 127.0.0.2 or [::1] is admitted) as the Host gate's
// "<addr>:<port>", or "" for a wildcard bind: lever does not guess which
// interface a front dialed.
func remoteBindHost(app *config.App) string {
	if app.RemoteBindWildcard() {
		return ""
	}
	return app.EffectiveRemoteBind()
}

// printRemoteWarnings restates config.App.RemoteWarnings on every bring-up.
func printRemoteWarnings(cmd *cobra.Command, app *config.App) {
	for _, w := range append(app.RemoteWarnings(), app.HandleWarnings()...) {
		cmd.PrintErrf("lever: warning: %s\n", w)
	}
}

func remoteProbeHost(app *config.App) string {
	h, _, err := net.SplitHostPort(app.RemoteProbeAddr())
	if err != nil {
		return "127.0.0.1"
	}
	return h
}

// remoteServeHost is url.Parse(baseURL).Host, port included: the handler
// matches an Origin's host:port exactly (remoteproxy.Config.ServeHost).
// config.Load guarantees a well-formed base_url when remote is enabled; the
// empty result for bad input makes the proxy fail every request closed.
func remoteServeHost(baseURL string) string {
	if baseURL == "" {
		return ""
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	return u.Host
}

func newRemoteStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status [CONFIG]",
		Args:  cobra.MaximumNArgs(1),
		Short: "Show the remote-access proxy's status",
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := resolveConfigPath(argOrEmpty(args))
			if err != nil {
				return err
			}
			// A hub's proxy is lever hub serve's; its status reads the same.
			app, err := config.LoadHubAware(path)
			if err != nil {
				return err
			}
			st := stateFor(path)

			pid, found, alive := state.PIDStatus(st.RemotePID())
			switch {
			case !found:
				cmd.Println("proxy: not running (no remote.pid)")
			case !alive:
				cmd.Printf("proxy: not running (remote.pid names pid %d, but that process is gone)\n", pid)
			default:
				addr := app.RemoteProbeAddr()
				if err := tcpDial(addr); err != nil {
					cmd.Printf("proxy: pid %d recorded but nothing is listening on %s\n", pid, addr)
				} else {
					cmd.Printf("proxy: running, pid %d, listening on %s\n", pid, addr)
				}
			}

			cmd.Printf("identity header: %s\n", app.EffectiveRemoteIdentityHeader())
			if app.RemoteBindLoopback() {
				cmd.Printf("tailscale command: tailscale serve --bg --https=443 http://%s\n", app.RemoteListenAddr())
				if app.EffectiveRemoteBind() != config.DefaultRemoteBind {
					// Checked against tailscale 1.102.4: any IP with an explicit scheme is
					// accepted. Older releases refuse every target but localhost/127.0.0.1.
					cmd.Println("  note: this target is not 127.0.0.1; older tailscale releases refuse it (\"only localhost or " +
						"127.0.0.1 proxies are currently supported\") — use a current tailscale, or the default bind")
				}
			}
			for _, w := range app.RemoteWarnings() {
				cmd.Printf("lever: warning: %s\n", w)
			}

			if app.Remote.BaseURL != "" {
				cmd.Printf("serve URL: %s\n", app.Remote.BaseURL)
			} else {
				// Reachable only with remote disabled: an enabled block without base_url is
				// rejected at config load.
				cmd.Println("base_url not set — remote access needs both `remote.enabled: true` and `remote.base_url` (the front's public https origin) set in lever.yaml; set both, then `lever apply`")
			}
			return nil
		},
	}
}

// remotePeers are the pinned instances with a page address (url), for the
// page's links to an agent of theirs; config only, nothing is called.
func remotePeers(app *config.App) []remoteproxy.Peer {
	var out []remoteproxy.Peer
	for _, p := range app.PinnedInstances() {
		if p.URL != "" {
			out = append(out, remoteproxy.Peer{Instance: p.Instance, Name: p.Name, URL: p.URL, Frames: p.Frames})
		}
	}
	return out
}

// remoteChatCentral is the host of the central chat server chat is kept on,
// "" for local chat: the page shows it to operators.
func remoteChatCentral(app *config.App) string {
	if !app.Chat.Central() {
		return ""
	}
	u, err := url.Parse(app.Chat.Server.URL)
	if err != nil || u.Host == "" {
		return app.Chat.Server.URL
	}
	return u.Host
}
