// Package broker is the host-side capability authority and brokered-tool proxy.
// It mints per-agent signed capability tokens under the request/delegation
// policy and the tool registry, and gates every MCP call so real credentials
// never enter a container.
package broker

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/broker/registry"
	"github.com/stevegeek/lever/internal/broker/rules"
	"github.com/stevegeek/lever/internal/cap/ca"
	"github.com/stevegeek/lever/internal/cap/token"
	"github.com/stevegeek/lever/internal/chatfiles"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/opsig"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

const (
	// defaultGrantTTL is session-scale because claude reads the LLM token
	// (ANTHROPIC_AUTH_TOKEN) once at startup and lever-renew refreshes only
	// every 12h. Token TTL is a backstop: the per-call epoch/revoke gate is the
	// real security cut. A lower broker.grant_ttl must stay above the renew
	// interval.
	defaultGrantTTL  = 24 * time.Hour
	defaultTicketTTL = 10 * time.Minute
)

const (
	// ReservedLLMTool is the pseudo-tool for the LLM proxy: /request can mint it,
	// but it has no /mcp/llm/ route, is hidden from /tools, and is served only
	// by /llm.
	ReservedLLMTool = registry.ReservedLLMTool
	ReservedLLMOp   = registry.ReservedLLMOp
)

// RevocationState is the persisted revocation floor + per-agent revoke list.
type RevocationState struct {
	MinEpoch int      `json:"min_epoch"`
	Revoked  []string `json:"revoked"`
	// Superseded maps an agent name to the time its record was purged: a
	// client certificate of that name issued before it is refused (see
	// Supersede). Unlike Revoked, the name itself stays usable.
	Superseded map[string]time.Time `json:"superseded,omitempty"`
}

// Config assembles a Broker.
type Config struct {
	Identity    IdentityConfig
	Persistence PersistenceConfig
	LLM         LLMConfig
	Dispatch    DispatchConfig
	Directives  DirectiveConfig
	Chat        ChatConfig
	Timeouts    TimeoutConfig
	// AgentMessages is remote.agent_messages. Zero = off.
	AgentMessages AgentMessagesConfig
	// Files is remote.files: the files of chat messages.
	Files FilesConfig
	// Usage is the token usage ledger. Zero Dir = off.
	Usage UsageConfig
	// MessageQueue is broker.messaging.queue. Zero Dir = off.
	MessageQueue MessageQueueConfig

	// Log receives the audit decisions; nil ⇒ a discard logger.
	Log *slog.Logger
	// Version and ConfigHash (a digest of the broker-relevant config) are
	// reported by /epoch so apply can restart a stale broker instead of
	// reusing it. Empty = unreported.
	Version    string
	ConfigHash string
	// InstanceID (state.EnsureInstanceID) is reported by /epoch so a host
	// caller can tell this instance's broker from another on the same ports.
	// Empty is treated as "not ours". Not DirectiveConfig.InstanceID.
	InstanceID string
	// ToolSecret is the per-boot broker-to-tool secret. The gateway sends it
	// in X-Lever-Tool-Secret to first-party tools, which refuse a request
	// without it, so X-Lever-Caller is never trusted on a direct dial past the
	// broker. Empty ⇒ no header is sent.
	ToolSecret string
	// ServiceHosts routes the tools that run on a service host, by tool
	// name. Such a tool's backend is the service host's https URL.
	ServiceHosts map[string]ServiceHostRoute
}

// ServiceHostRoute is how the gateway reaches one service-host tool.
type ServiceHostRoute struct {
	// Host is the service host's name in config, for the audit log.
	Host string
	// Transport presents the broker's client key and pins the service
	// host's server key.
	Transport http.RoundTripper
	// DiscoveryCache is the file that keeps the tool's last good initialize
	// and tools/list answers, served while the host is away ("" keeps them
	// in memory only).
	DiscoveryCache string
}

// IdentityConfig is the broker's keys, CA and policy: everything that decides
// who may obtain which capability. Zero GrantTTL/TicketTTL are defaulted.
type IdentityConfig struct {
	Keys     token.KeyPair
	CA       *ca.CA
	Tickets  *ca.TicketStore
	Rules    *rules.Policy
	Registry *registry.Registry
	// ManagerIdentity is the cert CN permitted to call the worker/msg
	// routes.
	ManagerIdentity string
	// ManagerSlug is the manager's agent name (the app name), distinct from
	// the cert CN: its record and container go by the name. Empty
	// defaults to ManagerIdentity.
	ManagerSlug string
	// ManagerClaude is carried in every envelope the broker stages for the
	// manager. nil when none is configured.
	ManagerClaude *wire.Claude
	// ManagerModel is the manager's resolved model (config ManagerModel),
	// shown on the page's info modal.
	ManagerModel string
	GrantTTL     time.Duration
	TicketTTL    time.Duration
}

// PersistenceConfig seeds the broker's persisted state at construction and
// writes it through on every change, so a restart never silently un-revokes
// or drops a directive.
type PersistenceConfig struct {
	Revocation RevocationState
	// PersistRevocation is called under the broker lock on every revocation
	// change. nil ⇒ no persistence.
	PersistRevocation func(RevocationState) error
	// PersistDirectives is called on every directive store mutation.
	Directives        DirectiveState
	PersistDirectives func(DirectiveState) error
	// Agents is the spawned-agent registry as saved; PersistAgents saves it
	// on every change, and a failed save refuses the change. nil ⇒ not
	// saved.
	Agents        AgentsState
	PersistAgents func(AgentsState) error
}

// LLMConfig configures the /llm proxy.
type LLMConfig struct {
	// APIKey is the real Anthropic key, loaded host-side from the 0600
	// api_key_file. With neither it nor OAuthTokenFile no /llm route is
	// served.
	APIKey []byte
	// OAuthTokenFile, instead of APIKey, is the 0600 file holding the Claude
	// subscription OAuth token the proxy sends upstream. Read on every
	// call, so a rotated token needs no restart; it never enters a
	// container.
	OAuthTokenFile string
	// Upstream is the proxy target; empty defaults to https://api.anthropic.com.
	// NEVER derived from a client request.
	Upstream string
}

// ManagerChangeKind is a change the broker makes to the manager.
type ManagerChangeKind int

const (
	// ManagerReenrol bounces the manager so its boot re-enrols with the
	// ticket ManagerChange.StageTicket stages.
	ManagerReenrol ManagerChangeKind = iota + 1
)

// ManagerChange is one call of DispatchConfig.EnsureManager.
type ManagerChange struct {
	Kind ManagerChangeKind
	// What names the broker to a lever command the lifecycle lock turns
	// away.
	What string
	// UnderLock runs once the lifecycle lock is held, before anything is
	// read; its error is returned as it is.
	UnderLock func() error
	// StageTicket (ManagerReenrol) stages a fresh enrolment ticket, after
	// the checks before the resume.
	StageTicket func(ctx context.Context) error
}

// ManagerOutcome is what the manager's lifecycle did.
type ManagerOutcome struct {
	Verb string
}

var (
	// ErrManagerBusy: a lever command holds the lifecycle lock.
	ErrManagerBusy = errors.New("lever is changing the manager")
	// ErrManagerRefused: a check refused the change (the manager's tree
	// mounts, before or after the resume).
	ErrManagerRefused = errors.New("the manager's checks refused the change")
)

// DispatchConfig is the host-side worker dispatch and messaging wiring.
type DispatchConfig struct {
	// BrokerCAPEM and BrokerURL are copied into each worker's staged
	// bootstrap so it trusts the same CA and dials the same broker.
	Runtime     WorkerRuntime
	Workers     []WorkerSpec
	BrokerCAPEM string
	BrokerURL   string
	// JailClosed: the instance's egress is closed (for lists only; the jail's
	// own chain enforces it).
	JailClosed bool
	// InstanceProject is the instance's project (the tree's jail mount),
	// shared by the manager and all workers.
	InstanceProject string
	// Rooms is the host config the rooms are built from
	// (brokerctl.RoomsConfig). Two agents may message each other only if
	// they share a room. Its Manager must be the manager's slug: a broker
	// whose table cannot be built refuses every message between agents.
	Rooms rooms.Config
	// BeginSession is called just before a worker is created fresh or
	// resumed in a new session (`lever worker new-session`); its commit
	// records that start once the runtime took it. A plain resume records
	// nothing: the remote proxy lets a contact post to an agent only while
	// its last fresh start saw the skill on disk. nil ⇒ nothing is recorded.
	BeginSession func(agent string) (commit func() error)
	// AutoReenrol gates the natural-lapse healer: "all" | "manager" | "off"
	// (empty = all).
	AutoReenrol string
	// MaxRunningWorkers is broker.max_running_workers. 0 = no cap.
	MaxRunningWorkers int
	// MemoryBudget is the bytes the running agents' memory limits may add
	// up to (the manager not counted). 0 = no budget.
	MemoryBudget int64
	// Tree is the instance tree, the confinement anchor for staging. It is
	// agent-writable and the broker writes there as the operator, so every
	// staging write is confined to it, refuses agent-planted symlinks and
	// replaces bootstrap.json by rename. Empty ⇒ the staging dir's parent
	// (Broker.treePath).
	Tree string
	// LiveSettle is how long a started or resumed worker must STAY live
	// before its dispatch is reported up (agentrt.LiveBudget.Settle). Zero is
	// the first-observation gate.
	LiveSettle time.Duration
	// ReadOnlyDirs is manager.read_only. Non-empty makes worker workspace
	// creation strict (ensureWorkspaceDir): no symlink on the path, and no
	// workspace that is, contains or lies in one of these, since a worker
	// mounts its dir read-write and would undo the protection.
	ReadOnlyDirs []string
	// RecordVolumes reads a worker's record volumes so a resume is refused
	// when the record holds a shared folder or cache mount the config no
	// longer grants (refuseStaleShares); a failed read refuses (fail
	// closed). nil skips it.
	RecordVolumes RecordVolumesFunc
	// SharedGuard checks that the running manager holds its tree plan
	// (config.App.ManagerTreeMounts) before any worker starts or resumes.
	// nil skips it. ErrSharedCheckUnavailable means the mounts could not be
	// read.
	SharedGuard func(ctx context.Context) error
	// EnsureManager makes the broker's changes to the manager through its
	// one lifecycle (apply.EnsureManager): it takes lever's lifecycle lock
	// (busy: ErrManagerBusy), runs UnderLock, refuses a manager whose tree
	// mounts are not as planned (ErrManagerRefused), and gates the manager
	// after the bounce. It resumes the manager's record as stored: only
	// `lever up` and `lever apply` write its shape. Only the manager's own
	// lapsed certificate starts the bounce. Worker resumes never go through
	// it. nil: the broker never changes the manager (fail closed), as with
	// the state directory inside the tree.
	EnsureManager func(ctx context.Context, c ManagerChange) (ManagerOutcome, error)
	// Tickets stages an agent's enrolment envelope in the guest, outside the
	// instance tree: the manager mounts the whole tree, so nothing an agent
	// must redeem may be written there. The manager's heal stages its ticket
	// the same way, in the manager's own start directory. nil ⇒ every
	// dispatch and every heal fails closed.
	Tickets TicketStager
	// Purge deletes a worker's record and staged ticket (recycle
	// only). nil ⇒ every recycle fails closed.
	Purge WorkerPurger
	// ContainerRunning reads podman's own state for the worker's container,
	// which no agent can set (the hub's phase and status are agent-settable
	// text). A recycle refuses a running one. nil ⇒ only the hub record is
	// read.
	ContainerRunning func(ctx context.Context, worker string) (bool, error)
	// AgentMigrated reports whether an agent's lifecycle verbs may run: the
	// upgrade from 1.x (lever-upgrade-1x import) is not still moving it.
	// agent "" is a new agent. An agent that may not, or a gate that cannot
	// be read, answers 503 (migrationReady). nil ⇒ no gate (tests).
	AgentMigrated func(agent string) (bool, error)
	// CapturePane prints the last rows of agent's tmux pane, in its
	// container (jail.AgentProbe.CapturePane): the live stream
	// (panewatch.go). nil ⇒ the route answers 502.
	CapturePane func(ctx context.Context, agent string, rows int) (string, error)
	// AsksQuestion reports whether agent's claude waits for an answer in its
	// terminal (jail.AgentProbe.AsksQuestion).
	AsksQuestion func(ctx context.Context, agent string) (bool, error)
	// Terminal runs the web terminal's execs (terminal.go). nil: no
	// terminal on this backend; PathOperatorAgentsTerminal answers 501.
	Terminal *TerminalExec
	// Templates are the shapes of spawned agents (config templates:).
	Templates []TemplateSpec
	// ArchiveDir is the host directory (0700, outside the tree) where
	// destroy archives a workspace. Empty ⇒ archive fails and keeps it.
	ArchiveDir string
	// BackupConversation saves agent's conversation on the host before a
	// destroy and returns the backup's id. nil ⇒ none is taken.
	BackupConversation func(ctx context.Context, agent string) (string, error)
	// DailyBackup backs up a spawned agent's conversation when its newest
	// backup is a day old or more, and returns the new backup's id ("" when
	// none was due or there was nothing to save).
	DailyBackup func(ctx context.Context, agent string) (string, error)
	// RemoveConversations deletes a destroyed agent's conversation backups
	// (`lever agent gc`) and returns their size; dryRun only counts. nil:
	// none are kept.
	RemoveConversations func(agent string, dryRun bool) (int64, error)
	// Sessions turns on the workers' named sessions; a nil Home leaves them
	// off.
	Sessions WorkerSessionsConfig
	// ConversationDir is the host directory (outside the tree) of the
	// spawned agents' conversation backups, one convbackup.Store per agent:
	// destroy moves its backup into the agent's archive, and restore reads
	// the backups of agents destroyed before that. Empty: none are read.
	ConversationDir string
	// Activity stores the activity podman agents report on /agent/status
	// (status.go). nil: the route answers 204 and stores nothing.
	Activity ActivitySink
	// EventDir is the directory of the broker event log (eventlog.go),
	// <state>/runtime. Empty: no log.
	EventDir string
}

// TimeoutConfig bounds request handling on the jail listener per route class.
// They are per route because a server-level ReadTimeout/WriteTimeout would cut
// a streamed /llm completion. /mcp/<name>/ and /worker/* deliberately have no
// handler bound (see JailHandler). Zero fields take the defaults.
type TimeoutConfig struct {
	// Body bounds request body delivery on every jail route, /llm included.
	Body time.Duration
	// Control bounds the JSON control routes, handler start to response.
	Control time.Duration
}

const (
	defaultJailBodyTimeout    = 30 * time.Second
	defaultJailControlTimeout = 30 * time.Second
)

func (tc TimeoutConfig) withDefaults() TimeoutConfig {
	return TimeoutConfig{
		Body:    cmp.Or(tc.Body, defaultJailBodyTimeout),
		Control: cmp.Or(tc.Control, defaultJailControlTimeout),
	}
}

// DirectiveConfig configures the operator-directive UDS admin channel.
type DirectiveConfig struct {
	// Verifier gates the channel: nil means directives are disabled and every
	// /directive/* route 404s.
	Verifier *opsig.Verifier
	// InstanceID is this instance's name; every signed directive op fails
	// closed when its Instance differs.
	InstanceID string
	// AuditPath is the bounded JSON-lines directive audit log. Empty ⇒ no-op.
	AuditPath string
	// ExpiryMax clamps a directive's expires_at, on top of opsig's 24h cap.
	ExpiryMax time.Duration
}

// Broker is the running capability authority + brokered-tool proxy.
type Broker struct {
	keys      token.KeyPair
	ca        *ca.CA
	tickets   *ca.TicketStore
	rules     *rules.Policy
	reg       *registry.Registry
	manager   string
	grantTTL  time.Duration
	ticketTTL time.Duration
	log       *slog.Logger
	// backendErrs holds one *backendErrLimit per tool name, shared by every
	// gateway handler built for that tool.
	backendErrs sync.Map

	apiKey      []byte
	oauthFile   string
	llmUpstream *url.URL
	// usage records each Messages API call's tokens; nil records nothing.
	usage *usageMeter
	// sessions is the workers' named sessions; nil while they are off.
	sessions *WorkerSessionsConfig

	runtime       WorkerRuntime
	beginSession  func(agent string) (commit func() error)
	tree          string
	readOnlyDirs  []string
	recordVolumes RecordVolumesFunc
	sharedGuard   func(ctx context.Context) error
	ensureManager func(ctx context.Context, c ManagerChange) (ManagerOutcome, error)
	// afterWorkspaceMkdir is a test seam between a strict workspace mkdir
	// and the walk that follows it.
	afterWorkspaceMkdir func()
	workers             *agentRegistry
	brokerCAPEM         string
	brokerURL           string
	// liveAttempts/liveInterval bound waitWorkerLive's poll (test seams).
	liveAttempts int
	liveInterval time.Duration
	liveSettle   time.Duration

	instanceProject string
	jailClosed      bool
	managerSlug     string // the manager's agent name (app name), ≠ the cert CN
	managerClaude   *wire.Claude
	managerModel    string // the manager's resolved model, for the page's info
	// rooms decides who may message whom (roomsreg.go), through the seam
	// of roomsiface.go; nil refuses every message between agents.
	rooms brokerRooms

	// workerLocks serialises the read-phase-then-act paths of one worker:
	// two at once would both read "suspended" and both resume, or a bounce
	// undo a stop (lockWorker).
	workerLocksMu sync.Mutex
	workerLocks   map[string]chan struct{}
	// onWorkerLockWait is a test seam run when lockWorker starts to wait.
	onWorkerLockWait func(name string)
	// admitting holds the starts admitted and not yet returned (admitMu).
	maxRunningWorkers int
	memoryBudget      int64
	admitMu           sync.Mutex
	admitting         map[string]int

	mu         sync.Mutex
	minEpoch   int
	revoked    map[string]bool
	superseded map[string]time.Time
	persist    func(RevocationState) error
	// clock is Supersede's test seam (nil: time.Now).
	clock        func() time.Time
	bootstrapped bool // /bootstrap latch (one manager ticket per process)

	directives *DirectiveStore

	// reenrolNow is a test seam. reenrolMu guards the reenrol maps only.
	autoReenrol      string
	ticketStager     TicketStager
	purger           WorkerPurger
	containerRunning func(ctx context.Context, worker string) (bool, error)
	agentMigrated    func(agent string) (bool, error)
	capturePane      func(ctx context.Context, agent string, rows int) (string, error)
	asksQuestion     func(ctx context.Context, agent string) (bool, error)
	questions        agentQuestions // question.go
	panes            paneWatch      // the live output stream (panewatch.go)
	recycleRate      *rateWindow    // recycles per worker
	reenrolEvents    chan string
	reenrolNow       func() time.Time
	// reenrolLockWait bounds how long a heal waits for the worker lock
	// before it skips (reenrolLockWaitDefault when zero).
	reenrolLockWait time.Duration
	reenrolMu       sync.Mutex
	reenrolLast     map[string]time.Time
	reenrolTries    map[string]int

	directiveVerifier  *opsig.Verifier
	instanceID         string
	dirAudit           *directiveAudit
	directiveExpiryMax time.Duration
	dirRate            *rateWindow

	// eventsPoll spaces the hub reads of a worker events long poll
	// (eventsPollDefault when zero).
	eventsPoll time.Duration

	// msgPhaseTimeout bounds the phase read before a send
	// (msgPhaseTimeoutDefault when zero).
	msgPhaseTimeout time.Duration

	verifyRate     *rateWindow // every verify call
	verifyMissRate *rateWindow // verify calls that match no record
	chatUses       *chatUses
	sent           *sentRecord
	// chat is the chat server and chatID the identity that signs every
	// message (roompost.go); nil: no chat. chatReady says the server is up
	// (nil: always). contactSession checks a contact's recipient's session.
	chat           ChatServer
	shared         sharedFeed // the feed of rooms with other instances (roomsfeed.go)
	chatID         *identity.Identity
	chatReady      func() bool
	chatWhy        func() string
	contactSession func(agent string) error
	// central and operatorSeenPath are ChatConfig's.
	central          bool
	operatorSeenPath string
	// joins is each reader's bound in a room: the record's spans and the
	// first sight of a room of another owner (recordJoins); nil with no
	// rooms on records, when no room is read.
	joins roomJoins
	// roomsCfg is the config the rooms were built from.
	roomsCfg rooms.Config
	// policy is config's policy beside the rooms (Tier, Handle, Pin):
	// kept with no rooms too (noRooms). nil when config's policy was
	// refused: then no login has a tier.
	policy *rooms.Policy
	// roomChanges counts each operator's room changes, and pageSpawns its
	// agents started from the page, over the last hour.
	roomChanges hourBudget
	pageSpawns  hourBudget
	// confirmKey keys the room confirm tokens (needConfirm); drawn at start.
	confirmKey [32]byte
	// drawID draws a spawned agent's name (newInstanceID when nil); a test
	// seam.
	drawID func() (string, error)
	// dropped counts the messages acceptMessage refused, by room.
	dropped dropCounts
	// feedDrops throttles the feed's audit lines, by room and reason
	// (feedAudit).
	feedDrops dropCounts
	// msgDenials throttles the audit lines of refused msg sends, by
	// caller and cause (msgDenyAudit).
	msgDenials dropCounts
	// chatEvents fans the broker's own chat events out to the streams.
	chatEvents chatFanout
	// lostPosts holds the ids of posts whose store failed as far as this
	// broker knows (replay answers them failed).
	lostPosts lostSet
	// ownPosts is each agent's posts in rooms that hold a contact, as this
	// broker stored them: the contact rules count them even when the
	// server hides them.
	ownPosts ownPosts
	// states is the delivery states waiting to be written back (setState).
	states stateRetry
	// sweepJob is the sweep of old pending states Start starts
	// (sweepOldPending), and sweepStop ends one that is waiting to retry,
	// for tests; sweepEvery is its retry (sweepRetry when zero).
	sweepJob   sync.WaitGroup
	sweepStop  chan struct{}
	sweepEvery time.Duration
	// recRooms is b.rooms when the standing rooms are on records
	// (roomsnew.go), else nil; recJob is its loop (runRecords), recStop
	// ends it, recordEvery is its repair period (0: each minute) and
	// recordRetry its first wait before failed rooms are tried again (0:
	// recordRetryFirst). roomsOff is why the rooms could not be built at
	// start ("" when they were): every room is then refused.
	recRooms    *recordRooms
	recJob      sync.WaitGroup
	recStop     chan struct{}
	recordEvery time.Duration
	recordRetry time.Duration
	roomsOff    string
	// webQueue is the in-memory delivery queue (chatdeliver.go), and
	// chatLocks one mutex per room and per sender (lockFor).
	webQueue  webQueues
	chatLocks sync.Map
	// chatPing is the events stream's keep-alive (chatPingDefault when
	// zero); a field so tests need not wait 20 s.
	chatPing time.Duration

	agentMsgs   AgentMessagesConfig
	contactRate *rateWindow // chat_send calls
	// sendHour counts agents' posts over the last hour, sendBytes their
	// text per room, and webPosts each login's posts (chatlimits.go).
	sendHour  hourBudget
	sendBytes hourBudget
	webPosts  hourBudget
	// chatReads counts each agent's chat_rooms and chat_history calls over
	// the last hour (chathistory.go).
	chatReads hourBudget

	// files is remote.files. fileSends counts each sender's bytes of files
	// over a day and fileKept over the time they are kept, fileRecv each agent's from each sender; uploads are the
	// page's files that wait for their post.
	files       FilesConfig
	fileSends   hourBudget
	fileKept    hourBudget
	fileRecv    hourBudget
	uploads     uploads
	places      messagePlaces
	fileTurns   fileTurns
	queuedFiles queuedFiles

	version         string
	configHash      string
	epochInstanceID string
	toolSecret      string
	timeouts        TimeoutConfig
	serviceHosts    map[string]ServiceHostRoute
	// archiveDir, backupConversation and spawnRate serve spawn and
	// destroy (spawn.go).
	archiveDir          string
	backupConversation  func(ctx context.Context, agent string) (string, error)
	dailyBackup         func(ctx context.Context, agent string) (string, error)
	removeConversations func(agent string, dryRun bool) (int64, error)
	conversationDir     string
	restoreRateOnce     sync.Once
	restoreRate         *rateWindow
	// captureSem lets one conversation capture run at a time: each holds the
	// whole compressed conversation in memory (convbackup's cap is 512 MiB).
	captureSem chan struct{}
	// agentWatch and agentLoopEvery serve the agents loop (agentloop.go).
	agentWatch     agentWatch
	fetchRateOnce  sync.Once
	fetchRate      *rateWindow
	tailRateOnce   sync.Once
	tailRate       *rateWindow
	attachRateOnce sync.Once
	attachRate     *rateWindow
	// deadlineJobs counts the deadline destroys under way (deadline.go).
	deadlineJobs   sync.WaitGroup
	agentLoopEvery time.Duration
	spawnRate      *rateWindow
	spawnDayMu     sync.Mutex
	// spawnDays counts each limited spawner's spawns in its day.
	spawnDays map[string]*winCount
	// inheritedUnsettled are the records a previous broker left spawning or
	// destroying: the only ones ReconcileAgents settles.
	inheritedUnsettled map[string]bool
	// hostWatch tracks which service hosts answer, for the "host is back"
	// notice (hostwatch.go). hostProbe and hostWatchEvery are for tests.
	hostWatch      hostWatch
	hostProbe      func(context.Context, hostTarget) bool
	hostWatchEvery time.Duration
	// queue is the message queue (msgqueue.go), nil when off. queueEvery
	// is for tests; queueJobs counts the wakes, deliveries and notice sends
	// under way, wakeSem bounds the wakes, and notices are the queue
	// notices waiting to go out.
	queue      *msgQueue
	queueEvery time.Duration
	queueJobs  sync.WaitGroup
	wakeSem    chan struct{}
	notices    queueNotices
	// activity, events and status serve /agent/status and the event log
	// (status.go, eventlog.go).
	activity ActivitySink
	events   *eventLog
	status   statusState
	pastes   pasteWatch
	// bgCtx is the serving context, for background work (background).
	bgMu  sync.Mutex
	bgCtx context.Context
	// started runs Start once.
	started sync.Once
	// term is the web terminal's sessions and keyboards (terminal.go).
	term *terminals
	// agentWords is the other instances' agents' states (agentstates.go).
	agentWords agentStates
	// offers is the agents the other instances offer (agentoffers.go).
	offers agentOffers
}

// Start starts the background work of the chat: the sweep of old pending
// delivery states, the records loop, and with pinned instances the joins
// and the feed. ServeListeners and ServeHub call it once the broker serves,
// so nothing runs before its fields are set; it runs once.
func (b *Broker) Start() {
	b.started.Do(func() {
		if b.chat != nil && b.chatID != nil && b.rooms != nil {
			b.sweepJob.Add(1)
			go b.sweepOldPending(time.Now())
		}
		if b.files.Tree != "" { // with files off too: those received before still go
			b.recJob.Add(1)
			go b.runFileSweep()
		}
		if b.recRooms != nil {
			b.recJob.Add(1)
			go b.runRecords()
			b.recJob.Add(1)
			go b.runAgentStates()
			if len(b.recRooms.pins.all()) > 0 {
				// The rooms of the instances this one pins (roomsjoin.go)
				// and the feed of every room with another member instance
				// (roomsfeed.go).
				b.recJob.Add(2)
				go b.runJoins()
				go b.runRoomsFeed()
			}
		}
	})
}

// New builds a Broker from c. Its background work starts with Start.
func New(c Config) *Broker {
	id, pe, llm, d, dir := c.Identity, c.Persistence, c.LLM, c.Dispatch, c.Directives
	if id.GrantTTL <= 0 {
		id.GrantTTL = defaultGrantTTL
	}
	if id.TicketTTL <= 0 {
		id.TicketTTL = defaultTicketTTL
	}
	if id.ManagerSlug == "" {
		id.ManagerSlug = id.ManagerIdentity
	}
	if c.Log == nil {
		c.Log = slog.New(slog.DiscardHandler)
	}
	revoked := make(map[string]bool, len(pe.Revocation.Revoked))
	for _, a := range pe.Revocation.Revoked {
		revoked[a] = true
	}
	superseded := make(map[string]time.Time, len(pe.Revocation.Superseded))
	for a, at := range pe.Revocation.Superseded {
		superseded[a] = at
	}
	up, _ := url.Parse(cmp.Or(llm.Upstream, "https://api.anthropic.com")) // operator/test-controlled, validated at serve time
	workers := newAgentRegistry(d.Workers)
	workers.load(d.Templates, pe.Agents, d.Tree)
	workers.persist = pe.PersistAgents
	// A name being or already destroyed stays revoked even if the revocation
	// file lost it: the registry is the record of every name used.
	addRevoked := false
	inherited := map[string]bool{}
	for _, rec := range workers.recordList() {
		if rec.State == AgentSpawning || rec.State == AgentDestroying {
			inherited[rec.Name] = true
		}
		if (rec.State == AgentDestroyed || rec.State == AgentDestroying) && !revoked[rec.Name] {
			revoked[rec.Name] = true
			addRevoked = true
		}
	}
	for _, name := range workers.retiredList() {
		if !revoked[name] {
			revoked[name] = true
			addRevoked = true
		}
	}
	// A config worker that left the config since the last start is
	// superseded (as a purge does): a name declared again is a new
	// identity, which reads no history and gets no queued delivery of the
	// old one (readBound, queueGeneration), and the old leaves are refused.
	cutoff := time.Now().Truncate(time.Second).Add(time.Second)
	left := workers.leftConfig(pe.Agents.Declared)
	for _, name := range left {
		if superseded[name].Before(cutoff) {
			superseded[name] = cutoff
			addRevoked = true
		}
	}
	if id.Rules != nil {
		mgr := id.ManagerIdentity
		id.Rules.SetTemplateResolver(func(requester, agent string) (string, bool) {
			return workers.delegateTemplateOf(requester, agent, mgr)
		})
		for _, rec := range workers.recordList() {
			// A moved agent (dir_root changed) is driven no more and holds
			// no grants: its old directory is no longer read-only for the
			// manager.
			if t, ok := workers.template(rec.Template); ok && rec.State == AgentActive && inPlace(rec, t) && !rec.IsCommand() {
				id.Rules.AddAgent(rec.Name, agentObtain(t, rec), t.Delegate)
			}
		}
	}
	b := &Broker{
		keys: id.Keys, ca: id.CA, tickets: id.Tickets, rules: id.Rules, reg: id.Registry,
		manager: id.ManagerIdentity, managerSlug: id.ManagerSlug, managerClaude: id.ManagerClaude, managerModel: id.ManagerModel,
		grantTTL: id.GrantTTL, ticketTTL: id.TicketTTL,
		log: c.Log, version: c.Version, configHash: c.ConfigHash, epochInstanceID: c.InstanceID, toolSecret: c.ToolSecret,
		serviceHosts: c.ServiceHosts,
		timeouts:     c.Timeouts.withDefaults(),
		minEpoch:     pe.Revocation.MinEpoch, revoked: revoked, superseded: superseded, persist: pe.PersistRevocation,
		directives: newDirectiveStore(pe.Directives, pe.PersistDirectives, c.Log),
		apiKey:     llm.APIKey, oauthFile: llm.OAuthTokenFile, llmUpstream: up, usage: newUsageMeter(c.Usage, c.Log),
		runtime: d.Runtime, workers: workers, brokerCAPEM: d.BrokerCAPEM, brokerURL: d.BrokerURL,
		instanceProject: d.InstanceProject, jailClosed: d.JailClosed, beginSession: d.BeginSession, tree: d.Tree, readOnlyDirs: d.ReadOnlyDirs,
		recordVolumes: d.RecordVolumes, sharedGuard: d.SharedGuard,
		ensureManager: d.EnsureManager,
		liveAttempts:  defaultLiveAttempts, liveInterval: defaultLiveInterval, liveSettle: d.LiveSettle,
		maxRunningWorkers: d.MaxRunningWorkers,
		memoryBudget:      d.MemoryBudget,
		autoReenrol:       cmp.Or(d.AutoReenrol, autoReenrolAll),
		ticketStager:      d.Tickets,
		purger:            d.Purge,
		containerRunning:  d.ContainerRunning,
		agentMigrated:     d.AgentMigrated,
		capturePane:       d.CapturePane,
		asksQuestion:      d.AsksQuestion,
		recycleRate:       newRateWindow(recycleRateLimit),
		reenrolEvents:     make(chan string, reenrolQueueDepth),
		reenrolNow:        time.Now,
		reenrolLast:       map[string]time.Time{},
		reenrolTries:      map[string]int{},
		directiveVerifier: dir.Verifier, instanceID: dir.InstanceID,
		dirAudit: newDirectiveAudit(dir.AuditPath), directiveExpiryMax: dir.ExpiryMax,
		dirRate:    newRateWindow(directiveRateLimit),
		verifyRate: newRateWindow(verifyRateLimit), verifyMissRate: newRateWindow(verifyMissLimit),
		chatUses: newChatUses(c.Chat.UsedPath, time.Now()),
		sent:     &sentRecord{dir: c.Chat.SentLedgerDir},
		chat:     c.Chat.Server, chatID: c.Chat.Identity, chatReady: c.Chat.Ready, chatWhy: c.Chat.Why, contactSession: c.Chat.ContactSession,
		central: c.Chat.Central, operatorSeenPath: c.Chat.OperatorSeenPath,
		sweepStop:   make(chan struct{}),
		recStop:     make(chan struct{}),
		agentWords:  agentStates{nudge: make(chan struct{}, 1)},
		agentMsgs:   c.AgentMessages.withDefaults(),
		contactRate: newRateWindow(contactCallLimit),
		files:       c.Files.withDefaults(),
		fileSends:   hourBudget{window: 24 * time.Hour}, fileRecv: hourBudget{window: 24 * time.Hour}, fileKept: hourBudget{window: chatfiles.Keep},
		archiveDir: d.ArchiveDir, backupConversation: d.BackupConversation, dailyBackup: d.DailyBackup, removeConversations: d.RemoveConversations, conversationDir: d.ConversationDir, agentLoopEvery: time.Minute,
		captureSem: make(chan struct{}, 1),
		spawnRate:  newRateWindow(managerSpawnRateLimit), inheritedUnsettled: inherited,
		queue: newMsgQueue(c.MessageQueue), wakeSem: make(chan struct{}, queueWakesAtOnce),
	}
	b.roomsCfg = d.Rooms
	// crypto/rand.Read never fails (it crashes the program instead).
	_, _ = rand.Read(b.confirmKey[:])
	b.policy = b.newPolicy(d.Rooms)
	if c.Chat.Records != nil && b.chat != nil && b.chatID != nil {
		// The standing rooms on records (roomsnew.go): brokerctl asks for
		// them where the keyed chat child runs.
		b.rooms = b.newRoomsOnRecords(d.Rooms, c.Chat.Records)
	}
	// Otherwise chat is off and the broker has no rooms: every room
	// question gets noRooms' answer (roomsiface.go).
	if b.recRooms != nil {
		b.joins = recordJoins{r: b.recRooms}
	}
	b.term = newTerminals(d.Terminal)
	b.activity = d.Activity
	if d.EventDir != "" {
		b.events = newEventLog(d.EventDir)
	}
	b.webQueue.b = b
	if d.Sessions.Home != nil && d.Sessions.Limits != nil {
		sc := d.Sessions
		b.sessions = &sc
		// A worker that left the config is a new identity if it is declared
		// again (above), so its stored sessions go with it: they would
		// otherwise stay on the host, shown by nothing.
		for _, name := range left {
			if _, err := b.sessions.Store.Remove(name, false); err != nil {
				b.log.Warn("worker sessions: could not remove the store of a worker that left the config", "worker", name, "err", err)
			}
		}
	}
	saved := true
	if addRevoked {
		b.mu.Lock()
		if err := b.saveRevocationLocked(); err != nil {
			b.log.Error("broker.persist_revocation", "err", err.Error())
			saved = false
		}
		b.mu.Unlock()
	}
	// The config's names are saved only once the cutoffs of those that left
	// are: a start that could not save them sees them leave again.
	if saved {
		if err := workers.saveDeclared(pe.Agents.Declared); err != nil {
			b.log.Error("broker.persist_agents", "err", err.Error())
		}
	}
	return b
}

// managerSpawnRateLimit is the manager's spawns per minute.
const managerSpawnRateLimit = 4

// MinEpoch returns the current minimum acceptable token epoch.
func (b *Broker) MinEpoch() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.minEpoch
}

// BumpEpoch invalidates every token minted at the current epoch (revoke-all).
func (b *Broker) BumpEpoch() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.minEpoch++
	b.persistLocked()
}

// Revoke blocks one agent from any further authorization.
func (b *Broker) Revoke(agent string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.revoked[agent] = true
	b.persistLocked()
}

func (b *Broker) now() time.Time {
	if b.clock != nil {
		return b.clock()
	}
	return time.Now()
}

// persistLocked requires b.mu held.
func (b *Broker) persistLocked() {
	if err := b.saveRevocationLocked(); err != nil {
		b.log.Error("broker.persist_revocation", "err", err.Error())
	}
}

// saveRevocationLocked requires b.mu held.
func (b *Broker) saveRevocationLocked() error {
	if b.persist == nil {
		return nil
	}
	revoked := make([]string, 0, len(b.revoked))
	for a := range b.revoked {
		revoked = append(revoked, a)
	}
	var superseded map[string]time.Time
	if len(b.superseded) > 0 {
		superseded = maps.Clone(b.superseded)
	}
	return b.persist(RevocationState{MinEpoch: b.minEpoch, Revoked: revoked, Superseded: superseded})
}

func (b *Broker) isRevoked(agent string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.revoked[agent]
}

// audit logs a decision; detail is "" for plain allows.
func (b *Broker) audit(op, caller, decision, detail string, kvs ...any) {
	// The audit log outlives the incident and a runtime error's detail can
	// echo a container env: redact here as the backstop for any detail that
	// did not pass through the runtime's own masking.
	detail = logging.Redact(detail)
	args := append([]any{"op", op, "caller", caller, "decision", decision, "detail", detail}, kvs...)
	b.log.Info("broker.decision", args...)
}
