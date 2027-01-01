package brokerctl

import (
	"fmt"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/state"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// ConfigHash digests the broker-relevant configuration. apply restarts a
// running broker whose reported hash differs, so it must cover exactly the
// config a broker bakes in at start and nothing else (a manager-image change
// must not bounce the broker).
func ConfigHash(app *config.App) string {
	// A marshal failure yields "", a guaranteed mismatch (restart).
	//
	// VerifiedChat and Rooms derive in part from the remote block, which the
	// broker otherwise ignores: changing allowed_users must bounce it too.
	// Rooms is the rooms table's whole config input (RoomsConfig), so a
	// running broker never decides a message on rooms it no longer has.
	//
	// Optional groups (AgentMessages, Files, ManagerClaude, SharedFolders,
	// ManagerReadOnly, a worker's claude_settings and after_compact_note)
	// are omitted while unset, so an instance that does not use them keeps
	// its hash across upgrades; a new config.Worker field needs the same
	// omitempty tag or every instance with workers restarts its broker.
	//
	// ManagerClaude is in the manager's envelope: a restart reopens the
	// bootstrap latch so the next apply re-stages bootstrap.json. Shared
	// folders and read-only entries feed worker specs and guards a stale
	// broker would keep enforcing with old values. The broker schedules the
	// daily reset on the time it read at start.
	//
	// The manager's grants, model (the default its workers start with),
	// egress and the operator's directive settings are read once, at start.
	// A worker's default image is the manager's, and is left out: a new
	// manager image alone does not restart the broker.
	return state.HashJSON(struct {
		Broker          config.Broker
		Workers         []config.Worker
		Templates       []config.Template `json:",omitempty"`
		VerifiedChat    bool
		Rooms           rooms.Config
		AgentMessages   *agentMessagesStamp   `json:",omitempty"`
		Files           *filesStamp           `json:",omitempty"`
		ManagerClaude   *wire.Claude          `json:",omitempty"`
		SharedFolders   []config.SharedFolder `json:",omitempty"`
		ManagerReadOnly []string              `json:",omitempty"`
		DailyReset      string                `json:",omitempty"`
		// MemoryBudget derives from memory and the manager's limit, which
		// are not hashed otherwise: a change must reach the broker.
		MemoryBudget int64 `json:",omitempty"`
		// ChatServer: the broker dials the URL and pins the fingerprint at
		// start, so a change must restart it.
		// Rooms holds only the server card's id.
		ChatServer *chatServerStamp `json:",omitempty"`
		// ChatInstances: the broker builds its pins, their local names and
		// the joins (with their remote/ rooms) at start.
		ChatInstances []config.ChatInstancePin `json:",omitempty"`

		ManagerObtain   []config.Grant         `json:",omitempty"`
		ManagerDelegate []config.DelegateGrant `json:",omitempty"`
		ManagerModel    string                 `json:",omitempty"`
		EgressClosed    bool                   `json:",omitempty"`
		Directives      *directivesStamp       `json:",omitempty"`
	}{app.Broker, app.Workers, app.Templates, ChatConfigured(app), RoomsConfig(app), agentMessagesStampOf(app), filesStampOf(app), app.ManagerClaude(),
		app.SharedFolders, app.Manager.ReadOnly, app.Manager.DailyReset, memoryBudget(app), chatServerStampOf(app), app.Chat.Instances,
		app.Manager.Obtain, app.Manager.Delegate, app.Manager.Model, app.ClosedInternetEgress(), directivesStampOf(app)})
}

// directivesStamp is the part of operator: the broker checks directives with.
// signing_key and directive_expiry belong to `lever directive send`.
type directivesStamp struct {
	AllowedSigners string
	ExpiryMax      time.Duration
}

func directivesStampOf(app *config.App) *directivesStamp {
	if !app.DirectivesEnabled() {
		return nil
	}
	return &directivesStamp{AllowedSigners: app.OperatorAllowedSignersPath(), ExpiryMax: app.EffectiveDirectiveExpiryMax()}
}

// chatServerStamp is the part of chat.server the broker bakes in at start
// beyond the card's id.
type chatServerStamp struct {
	URL, Fingerprint string
}

// chatServerStampOf is nil while chat.server sets none of them (local chat),
// so an instance that does not use a central server keeps its hash.
func chatServerStampOf(app *config.App) *chatServerStamp {
	s := chatServerStamp{URL: app.Chat.Server.URL, Fingerprint: app.Chat.Server.Fingerprint}
	if s == (chatServerStamp{}) {
		return nil
	}
	return &s
}

// agentMessagesStamp is the part of remote.agent_messages the broker acts on.
type agentMessagesStamp struct {
	FollowUpAfter time.Duration
	MaxChars      int
	Contacts      []string // "login=agent,agent", config order
	// MaxOpen and ManagerMaxOpen are the configured values, 0 when unset,
	// so an instance that never sets them keeps its stamp. A worker's
	// override is in Workers.
	MaxOpen        int `json:",omitempty"`
	ManagerMaxOpen int `json:",omitempty"`
}

func agentMessagesStampOf(app *config.App) *agentMessagesStamp {
	if !app.AgentMessagesOn() {
		return nil
	}
	s := &agentMessagesStamp{FollowUpAfter: app.EffectiveAgentFollowUpAfter(), MaxChars: app.EffectiveAgentMaxChars(),
		MaxOpen: app.Remote.AgentMessages.MaxOpen, ManagerMaxOpen: app.Manager.AgentMessages.MaxOpen}
	for _, u := range app.Remote.AllowedUsers {
		if u.EffectiveTier() == config.TierContact {
			s.Contacts = append(s.Contacts, u.Login+"="+strings.Join(u.Agents, ","))
		}
	}
	return s
}

// filesStamp is the part of remote.files the broker acts on.
type filesStamp struct {
	MaxBytes   int64
	Extensions []string
	NoShares   bool `json:",omitempty"`
}

func filesStampOf(app *config.App) *filesStamp {
	if !app.FilesOn() {
		return nil
	}
	return &filesStamp{MaxBytes: app.EffectiveFilesMaxBytes(), Extensions: app.EffectiveFilesExtensions(), NoShares: !app.FilesSharesOn()}
}

// RemoteConfigHash digests the config a `lever remote serve` process captures
// at startup (see state.RemoteConfigHash). It is the only mapping of
// config.App onto state.RemoteIdentity, so state stays free of config types.
// st is unused.
func RemoteConfigHash(app *config.App, _ state.State) string {
	return state.RemoteConfigHash(remoteIdentity(app))
}

// RemoteGlobalHash digests what RemoteConfigHash covers apart from the logins
// themselves (the allowed users and the per-login file and voice
// exclusions): the settings every login shares.
func RemoteGlobalHash(app *config.App) string {
	id := remoteIdentity(app)
	id.AllowedUsers = nil
	if id.Files != nil {
		id.Files.Excluded = nil
	}
	if id.Voice != nil {
		id.Voice.Excluded = nil
	}
	return state.RemoteConfigHash(id)
}

func remoteIdentity(app *config.App) state.RemoteIdentity {
	id := state.RemoteIdentity{
		Enabled:      app.Remote.Enabled,
		Port:         app.Remote.Port,
		BaseURL:      app.Remote.BaseURL,
		AllowedUsers: remoteUserKeys(app.Remote.AllowedUsers),
		// Effective values, so spelling out the default (or changing the
		// header's case) does not bounce the proxy.
		IdentityHeader:     app.EffectiveRemoteIdentityHeader(),
		Bind:               app.EffectiveRemoteBind(),
		AllowWildcardBind:  app.Remote.AllowWildcardBind,
		TrustForwardedHost: app.Remote.TrustForwardedHost,
		Name:               app.Name,
		Backend:            app.Backend,
		AgentMessages:      app.AgentMessagesOn(),
	}
	// The chat page's agent list, tree and labels file.
	if app.RemoteEnabled() {
		id.Workers = make([]string, len(app.Workers))
		for i, w := range app.Workers {
			id.Workers[i] = w.Name
		}
		id.Tree = app.Tree
		id.LabelsFile = app.Remote.LabelsFile
		id.HubOrigins = app.Remote.HubOrigins
		id.HubTyping = app.Remote.HubTyping
		id.ChatOrigins = app.Remote.ChatOrigins
		id.ChatWriting = app.Remote.ChatWriting
		for _, h := range app.Chat.Hooks {
			id.Hooks = append(id.Hooks, fmt.Sprintf("%#v", h))
		}
		for _, p := range app.PinnedInstances() {
			if p.URL != "" {
				id.Peers = append(id.Peers, fmt.Sprintf("%s %s %s frames=%v", p.Instance, p.Name, p.URL, p.Frames))
			}
		}
		id.Spawned = len(app.Templates) > 0
		if app.FilesOn() {
			id.Files = &state.FilesIdentity{MaxBytes: app.EffectiveFilesMaxBytes(), Extensions: app.EffectiveFilesExtensions(),
				NoUploads: !app.FilesUploadsOn(), NoScripts: !app.FilesScriptsOn(), Excluded: app.FilesExcludedLogins()}
		}
		if app.VoiceOn() {
			id.Voice = &state.VoiceIdentity{Socket: app.Remote.Voice.Socket, MaxSeconds: app.EffectiveVoiceMaxSeconds(),
				Excluded: app.VoiceExcludedLogins(), NoReadAloud: app.EffectiveReadAloud() == config.ReadAloudOff}
			if app.EffectiveReadAloud() == config.ReadAloudServer {
				id.Voice.SpeakSocket = app.Remote.Voice.SpeakSocket
			}
		}
	}
	if app.PushOn() {
		id.Push = app.Remote.Push.Subject
		// Test hosts (TEST ONLY) are captured at start too; omitted when unset.
		if th := app.Remote.Push.TestHosts; len(th) > 0 {
			id.Push += "\ntest_hosts=" + strings.Join(th, ",")
		}
	}
	return id
}

// remoteUserKeys is each allowed user as one string for the proxy's config
// hash: the bare login for an operator, and the login with tier and agents
// for a contact, so changing either restarts the proxy.
func remoteUserKeys(users []config.RemoteUser) []string {
	out := make([]string, len(users))
	for i, u := range users {
		out[i] = u.Login
		if u.EffectiveTier() != config.TierOperator {
			out[i] += " tier=" + u.EffectiveTier() + " agents=" + strings.Join(u.Agents, ",")
		}
		// Only when set, so a config without see lists keeps its hash.
		if len(u.See) > 0 {
			out[i] += " see=" + strings.Join(u.See, ",")
		}
		if u.Handle != "" {
			out[i] += " handle=" + u.Handle
		}
	}
	return out
}
