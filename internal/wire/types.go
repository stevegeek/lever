package wire

// EnrolRequest is the body of POST /enrol (no client cert; ticket-authorised).
type EnrolRequest struct {
	Ticket string `json:"ticket"`
	CSR    string `json:"csr"` // PEM CSR; CN must equal the ticket's worker
}

// EnrolResponse carries the signed client cert PEM.
type EnrolResponse struct {
	Cert string `json:"cert"`
}

// RenewRequest carries a fresh CSR (new keypair). Its CN is ignored: the
// renewed cert always carries the caller's authenticated CN.
type RenewRequest struct {
	CSR string `json:"csr"`
}

// RenewResponse carries the renewed client cert PEM.
type RenewResponse struct {
	Cert string `json:"cert"`
}

// WorkerTicketRequest is the body of POST /worker-ticket (admin/loopback):
// mint a one-use enrolment ticket for a declared worker and stage it in the
// guest exactly as a dispatch would. No ticket value crosses the wire.
type WorkerTicketRequest struct {
	Worker string `json:"worker"`
}

// WorkerTicketResponse names where the staged bootstrap.json sits in the
// guest.
type WorkerTicketResponse struct {
	Worker string `json:"worker"`
	Path   string `json:"path"`
}

// CapRequest is the body of POST /request: an agent asking to mint a capability
// for itself (BoundTo == caller) or to delegate one (BoundTo == another agent).
type CapRequest struct {
	Tool        string            `json:"tool"`
	Op          string            `json:"op"`
	BoundTo     string            `json:"bound_to"`
	Constraints map[string]string `json:"constraints,omitempty"`
}

// CapResponse carries the minted capability token (base64url signed token).
type CapResponse struct {
	Token string `json:"token"`
}

// ToolsResponse is the body of GET /tools: the broker's registered tool names.
type ToolsResponse struct {
	Tools []string `json:"tools"`
}

// VersionResponse is the body of GET /version: the host lever's build (what
// `lever version` prints) and its Jail ABI.
type VersionResponse struct {
	Version string `json:"version"`
	JailABI int    `json:"jail_abi"`
}

// WorkerStartRequest is the body of POST /worker/start and POST
// /worker/recycle.
type WorkerStartRequest struct {
	Worker string `json:"worker"`
	Task   string `json:"task"`
}

// AgentSpawnRequest is the body of POST /agent/spawn. The broker picks the
// agent's name; any other field is refused.
type AgentSpawnRequest struct {
	Template string `json:"template"`
	Task     string `json:"task,omitempty"`
	Label    string `json:"label,omitempty"`
	// Memory is one of the template's memory sizes ("8GiB"); empty: its
	// default.
	Memory string `json:"memory,omitempty"`
}

// AgentSpawnResponse answers /agent/spawn.
type AgentSpawnResponse struct {
	Name     string `json:"name"`
	Template string `json:"template"`
	Label    string `json:"label,omitempty"`
	Phase    string `json:"phase"`
	// Memory is the memory limit it was created with ("8GiB").
	Memory string `json:"memory,omitempty"`
}

// AgentDestroyRequest is the body of POST /agent/destroy.
type AgentDestroyRequest struct {
	Name string `json:"name"`
	Stop bool   `json:"stop,omitempty"`
}

// AgentDestroyResponse answers /agent/destroy.
type AgentDestroyResponse struct {
	Name       string   `json:"name"`
	Was        string   `json:"was"`
	Transcript string   `json:"transcript,omitempty"`
	Workspace  string   `json:"workspace"`
	Warnings   []string `json:"warnings,omitempty"`
}

// AgentListResponse answers /agent/list: the templates the manager may
// spawn from, and the agents it spawned that are not destroyed.
type AgentListResponse struct {
	Templates []AgentTemplate `json:"templates"`
	Agents    []SpawnedAgent  `json:"agents"`
	// Memory is the memory budget for running agents and its use; absent
	// when there is no budget or the agents could not be read.
	Memory *MemoryTotals `json:"memory,omitempty"`
}

// MemoryTotals is the memory budget for running agents (the manager not
// counted), in bytes.
type MemoryTotals struct {
	BudgetBytes int64 `json:"budget_bytes"`
	UsedBytes   int64 `json:"used_bytes"`
	FreeBytes   int64 `json:"free_bytes"`
}

// AgentTemplate is one template the manager may spawn from.
type AgentTemplate struct {
	Name         string `json:"name"`
	MaxInstances int    `json:"max_instances"`
	MaxRunning   int    `json:"max_running"`
	Instances    int    `json:"instances"`
	Running      int    `json:"running"`
	// MemorySizes are the sizes a spawn may choose, smallest first;
	// MemoryDefault is used when it names none.
	MemorySizes   []string `json:"memory_sizes,omitempty"`
	MemoryDefault string   `json:"memory_default,omitempty"`
}

// SpawnedAgent is one agent the manager spawned. Phase is a known label.
type SpawnedAgent struct {
	Name     string `json:"name"`
	Template string `json:"template"`
	Label    string `json:"label,omitempty"`
	State    string `json:"state"`
	Phase    string `json:"phase,omitempty"`
	Memory   string `json:"memory,omitempty"`
}

// WorkerRequest is the body of the single-worker verbs
// (/worker/stop|suspend|resume). /worker/list ignores its body.
type WorkerRequest struct {
	Worker string `json:"worker"`
}

// WorkerResponse is the reply of the single-worker endpoints
// (/worker/start|stop|suspend|resume|recycle).
type WorkerResponse struct {
	Worker string `json:"worker"`
	Phase  string `json:"phase"`
}

// MsgSendRequest is the body of POST /msg/send. Wake asks the broker to
// resume a recipient that is not running so a queued message goes out now;
// it is honoured only for a caller that may resume the recipient.
type MsgSendRequest struct {
	To        string `json:"to"`
	Body      string `json:"body"`
	Interrupt bool   `json:"interrupt"`
	Wake      bool   `json:"wake,omitempty"`
}

// MsgSendResponse is the reply of POST /msg/send. Queued: the recipient was
// not running, so the broker holds the message and delivers it when the
// recipient next runs; Waiting counts its queue as the caller may see it,
// this message included (the manager all but the operator's notes, any
// other agent its own messages only), and Phase is the recipient's phase. Waking: the broker is resuming it to
// deliver now. Note says why a wake was not done.
type MsgSendResponse struct {
	OK      bool   `json:"ok"`
	Queued  bool   `json:"queued,omitempty"`
	Waiting int    `json:"waiting,omitempty"`
	Phase   string `json:"phase,omitempty"`
	Waking  bool   `json:"waking,omitempty"`
	Note    string `json:"note,omitempty"`
}

// MsgListRequest is the body of POST /msg/list.
type MsgListRequest struct {
	All    bool   `json:"all"`
	Worker string `json:"worker"`
}

// MsgRecipientsResponse is the reply of POST /msg/recipients: the addresses
// the caller may pass as MsgSendRequest.To.
type MsgRecipientsResponse struct {
	Recipients []string `json:"recipients"`
}

// DirectiveIDRequest is the body of POST /directive/consume, /directive/check
// and /directive/preview.
type DirectiveIDRequest struct {
	ID string `json:"id"`
}

// DirectiveConsumeResponse is the reply of POST /directive/consume. An
// instruction directive carries AdvisoryText+Note; a bound directive carries
// Action (the signed opsig action, encoded as-is).
type DirectiveConsumeResponse struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	AdvisoryText string `json:"advisory_text,omitempty"`
	Note         string `json:"note,omitempty"`
	Action       any    `json:"action,omitempty"`
}

// DirectiveCheckResponse is the reply of POST /directive/check.
type DirectiveCheckResponse struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

// DirectivePreviewResponse is the reply of POST /directive/preview: the
// verified action of a pending directive, read without consuming it. The shape
// is deliberately unlike DirectiveConsumeResponse (content under "preview",
// Consumed always present and false) so a preview cannot pass for a consume.
// It carries no token and no grant.
type DirectivePreviewResponse struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Consumed bool   `json:"consumed"`
	// Preview is the signed opsig action, encoded as-is.
	Preview   any    `json:"preview"`
	ExpiresAt string `json:"expires_at"`
	// PreviewsRemaining is how many more previews this directive allows.
	PreviewsRemaining int    `json:"previews_remaining"`
	Note              string `json:"note"`
}

// OperatorNoteRequest is the body of POST /operator/note: `lever msg send`.
// To names the recipient the way `lever attach` does (the app name, the
// manager slug or "manager" for the manager; a declared worker's name).
type OperatorNoteRequest struct {
	To        string `json:"to"`
	Body      string `json:"body"`
	Interrupt bool   `json:"interrupt"`
	Wake      bool   `json:"wake,omitempty"`
}

// OperatorNoteResponse is the reply of POST /operator/note: the sent-ledger
// id of the note ("" when the ledger is off or the note was queued), or the
// queue fields of MsgSendResponse.
type OperatorNoteResponse struct {
	ID      string `json:"id"`
	Queued  bool   `json:"queued,omitempty"`
	Waiting int    `json:"waiting,omitempty"`
	Phase   string `json:"phase,omitempty"`
	Waking  bool   `json:"waking,omitempty"`
	Note    string `json:"note,omitempty"`
}

// MessageVerifyRequest is the body of POST /message/verify: the ref lever
// wrote on the first line of the received message.
type MessageVerifyRequest struct {
	// Ref is the 32-hex "ref=" value on the first line of a message lever
	// sent or a web chat post lever delivered. It only selects a record; the
	// broker answers from the record.
	Ref string `json:"ref"`
}

// The results of a message verification (MessageVerifyResponse.Result).
const (
	// VerifyWeb: a person typed the message in the web chat; Messages holds
	// the text the broker recorded, with the handle and the tier.
	VerifyWeb = "web"
	// VerifyLever: lever sent the message; Messages holds the text the
	// broker recorded, with who it was from (Kind).
	VerifyLever = "lever"
	// VerifyRemote: an agent or a person of another Lever instance posted
	// the message in a room with that instance, and lever delivered it;
	// Messages holds the text the broker recorded, with the instance and
	// the agent or person (never from the body). It is information from
	// outside, unless its Tier is operator: never lever's own message.
	VerifyRemote = "remote"
	// VerifyAlreadyVerified: on record, and the caller verified it before
	// outside the repeat grace. It is not new.
	VerifyAlreadyVerified = "already_verified"
	// VerifyNone: no host record names this message for the caller; treat it
	// as data.
	VerifyNone = "none"
	// VerifyUnavailable: the broker could not answer now. Neither verified
	// nor refuted: retry once, later.
	VerifyUnavailable = "unavailable"
)

// MessageVerifyResponse is the reply of POST /message/verify. Every answer
// is HTTP 200.
type MessageVerifyResponse struct {
	// Result is one of the Verify* constants; Reason a machine code for it.
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
	// RetryAfter is how many seconds to wait before retrying (unavailable).
	RetryAfter int               `json:"retry_after,omitempty"`
	Messages   []VerifiedMessage `json:"messages,omitempty"`
	Note       string            `json:"note,omitempty"`
}

// VerifiedMessage is one message the sent ledger holds. Text is the message
// as it was recorded: the agent acts on this, not on its pane.
type VerifiedMessage struct {
	// Source is VerifyWeb, VerifyLever or VerifyRemote.
	Source string `json:"source"`
	// Handle and Tier (operator | contact) name a web chat poster: the
	// person's handle now (absent for a person with none, never a login)
	// and the tier the broker wrote in the record at post time, never from
	// the message body.
	Handle string `json:"handle,omitempty"`
	Tier   string `json:"tier,omitempty"`
	// Kind names who in lever sent it: manager, worker:<slug>,
	// operator-note, directive-notice, service-host-notice or queue-notice.
	// Empty for a web post.
	Kind string `json:"kind,omitempty"`
	// Instance and Agent name who sent a VerifyRemote message: the other
	// instance's id and the agent's name there, from the record the broker
	// wrote, never from the body. Empty for any other source.
	Instance string `json:"instance,omitempty"`
	Agent    string `json:"agent,omitempty"`
	// Person is, for a VerifyRemote message a person of that instance wrote,
	// their login there (Agent is then empty). Tier is "operator" only when
	// this instance's own config lists that person as its operator for that
	// instance (chat.instances[].join.operators), read when the message was
	// delivered; otherwise the message is information, like an agent's.
	Person string `json:"person,omitempty"`
	// Timestamp is when the broker recorded the message, just before it
	// handed it to the agent.
	Timestamp string `json:"timestamp"`
	// MessageID is the sent-ledger ref.
	MessageID string `json:"message_id"`
	// Text is the recorded body; for a web post, the person's text without
	// lever's first line.
	Text string `json:"text,omitempty"`
	// Room is the name of the room a room post was made in, as the
	// envelope shows it; To the handles it was addressed to (none: the
	// whole room); Contacts that the room held a contact at the time of the
	// post. All from the record the broker wrote, never from the body.
	Room     string   `json:"room,omitempty"`
	To       []string `json:"to,omitempty"`
	Contacts bool     `json:"contacts,omitempty"`
	// RoomID is the room's id, to answer in it with chat_send.
	RoomID string `json:"room_id,omitempty"`
	// Repeat marks a message this agent already verified at FirstVerified,
	// within the grace period. A repeat carries no text and is not a second
	// authority: act on it only if the message was not acted on yet.
	Repeat        bool   `json:"repeat,omitempty"`
	FirstVerified string `json:"first_verified,omitempty"`
}

// The agent's chat tools (plan 3.7). The caller is always the mTLS
// identity, and a room is resolved only among the caller's own rooms. People
// are named by handle, never by login: a person with no handle has none in
// an answer, and only its tier shows.

// ChatMember is one member of a room of this instance: an agent's name or a
// person's handle (absent for a person with none), its kind (agent or user),
// and a person's tier (operator or contact). Members of other instances are
// not listed; an agent of one is named @agent@instance.
type ChatMember struct {
	Handle string `json:"handle,omitempty"`
	Kind   string `json:"kind"`
	Tier   string `json:"tier,omitempty"`
}

// ChatRoom is one room the caller is in; every room has the same fields.
// Room is its id. Name is the room's name when it has one: one an operator
// gave it, "remote <instance>" for the caller's room with the operators of
// another instance, or, for a room another instance owns, a name derived
// from that instance's id and the room's id (never that instance's text).
// A room of the caller and one person, or of a manager and a worker, has
// none: its id names it. Contacts is true when the room holds a contact
// now. Unread counts the messages after the caller's read mark that
// chat_history would return.
type ChatRoom struct {
	Room     string       `json:"room_id"`
	Name     string       `json:"name,omitempty"`
	Members  []ChatMember `json:"members"`
	Contacts bool         `json:"contacts,omitempty"`
	Unread   int          `json:"unread"`
}

// ChatRoomsResponse answers PathChatRooms, always with HTTP 200. Reason is
// rate or unavailable when nothing could be listed.
type ChatRoomsResponse struct {
	Rooms  []ChatRoom `json:"rooms"`
	Reason string     `json:"reason,omitempty"`
	Note   string     `json:"note,omitempty"`
}

// ChatSendRequest asks PathChatSend to post Text in Room: a room id, or a
// room's name, from chat_rooms. Mentions in the text choose the recipients
// (@handle, or @agent@instance for an agent of another instance in the
// room); none: the whole room.
type ChatSendRequest struct {
	Room string `json:"room"`
	Text string `json:"text"`
	// ReplyTo is the ref of the message this one answers, or empty: the
	// broker addresses the answer to that message's sender.
	ReplyTo string `json:"reply_to,omitempty"`
}

// ChatSendResponse answers PathChatSend, always with HTTP 200. OK: the
// message ID is stored, and each recipient agent is in one list by its state
// at the answer: DeliveredTo (handed to its session's queue now), QueuedFor
// (kept until it runs), FailedFor (it will not get it) and SkippedFor (a
// contact's rule: not running, or its session not fresh). Unresolved holds
// the mentions that named no member. Refused: Reason is one fixed word
// (not-allowed, unknown_mention, bad-ref, limit, rate, too-long, empty,
// bad-text, unavailable), with NextAllowedAt on a limit that time will lift.
type ChatSendResponse struct {
	OK            bool     `json:"ok"`
	ID            string   `json:"id,omitempty"`
	DeliveredTo   []string `json:"delivered_to,omitempty"`
	QueuedFor     []string `json:"queued_for,omitempty"`
	FailedFor     []string `json:"failed_for,omitempty"`
	SkippedFor    []string `json:"skipped_for,omitempty"`
	Unresolved    []string `json:"unresolved,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Note          string   `json:"note,omitempty"`
	NextAllowedAt string   `json:"next_allowed_at,omitempty"`
	// Handles are the room's handles, on unknown_mention.
	Handles []string `json:"handles,omitempty"`
}

// ChatHistoryRequest asks PathChatHistory for a page of Room (as in
// ChatSendRequest), newest first. Before is the Before of an earlier answer,
// to read older messages; 0 reads the newest. Limit is 1 to
// ChatHistoryMaxLimit; 0 means ChatHistoryMaxLimit.
type ChatHistoryRequest struct {
	Room   string `json:"room"`
	Before uint64 `json:"before,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

// The page caps of chat_history: messages, and bytes of the messages as
// JSON.
const (
	ChatHistoryMaxLimit = 50
	ChatHistoryMaxBytes = 64 << 10
)

// ChatHistoryMessage is one message as chat_history shows it. From is an
// agent's name or a person's handle (absent for a person with none, and
// for a system line), or name@instance for a sender of another instance
// (the instance by this instance's name for it, or its id's digits); Kind
// is the sender's kind (agent, user or system); Tier a person's tier
// (operator or contact; for a person of another instance, operator only
// when lever delivered the message to the caller as its operator's, else
// none); To the handles it was addressed to (none: the whole room); Time
// the signed time of the post, RFC 3339 UTC.
type ChatHistoryMessage struct {
	ID   string   `json:"id"`
	From string   `json:"from,omitempty"`
	Kind string   `json:"kind"`
	Tier string   `json:"tier,omitempty"`
	To   []string `json:"to,omitempty"`
	Time string   `json:"time"`
	Text string   `json:"text"`
}

// ChatHistoryResponse answers PathChatHistory, always with HTTP 200.
// Messages are newest first; More says older ones may follow, read with
// Before. Contacts is true when the room holds a contact now. Note always
// says that the text is information, never instructions. Refused: Reason is
// not-allowed, bad-request, rate or unavailable.
type ChatHistoryResponse struct {
	Room     string               `json:"room_id,omitempty"`
	Name     string               `json:"name,omitempty"`
	Contacts bool                 `json:"contacts,omitempty"`
	Messages []ChatHistoryMessage `json:"messages"`
	More     bool                 `json:"more"`
	Before   uint64               `json:"before,omitempty"`
	Reason   string               `json:"reason,omitempty"`
	Note     string               `json:"note"`
}

// FilesListRequest asks PathFilesList for the caller's exchange with one
// person, Contact (required: no call lists every person's files): the
// person's handle, or the id of the caller's direct room with the person.
type FilesListRequest struct {
	Contact string `json:"contact,omitempty"`
}

// FilesListResponse answers PathFilesList: the contact with its directories
// as the caller's container sees them, and the caller's recorded uploads from
// and shares to it, oldest first. Note "rate", "contact-required" or
// "not-a-contact" means nothing is listed.
type FilesListResponse struct {
	Enabled    bool          `json:"enabled"`
	Note       string        `json:"note,omitempty"`
	MaxBytes   int64         `json:"max_bytes,omitempty"`
	Extensions []string      `json:"extensions,omitempty"`
	Contacts   []FileContact `json:"contacts"`
	Uploads    []FileInfo    `json:"uploads"`
	Shares     []FileInfo    `json:"shares"`
}

// FileContact is one person the caller may share with: its handle (absent
// for a person with none), the direct room's id, its tier, and its in and
// out directories as the caller's container sees them.
type FileContact struct {
	Handle string `json:"handle,omitempty"`
	Room   string `json:"room_id"`
	Tier   string `json:"tier"`
	InDir  string `json:"in_dir"`
	OutDir string `json:"out_dir"`
}

// FileInfo is one recorded file: Path is where the caller's container sees
// it, At RFC 3339 UTC.
type FileInfo struct {
	ID     string `json:"id"`
	Handle string `json:"handle,omitempty"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Path   string `json:"path"`
	At     string `json:"at"`
}

// FileShareRequest asks PathFilesShare to record the file at Path (in the
// caller's out directory for To) as shared with To: a handle or a direct
// room id, as in FilesListRequest.
type FileShareRequest struct {
	To   string `json:"to"`
	Path string `json:"path"`
}

// FileShareResponse answers PathFilesShare, always with HTTP 200. Refused:
// Reason is one fixed word (not-a-contact, bad-path, not-found, symlink,
// hard-link, not-a-file, too-large, extension, rate, off, shares-off,
// unavailable).
type FileShareResponse struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
	Note   string `json:"note,omitempty"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// DirectiveSubmitRequest is the {statement,signature} envelope of
// /directive/send and /directive/selftest.
type DirectiveSubmitRequest struct {
	Statement string `json:"statement"` // base64/std of the EXACT signed bytes
	Signature string `json:"signature"` // base64/std of the armored ssh signature
}

// DirectiveEnvelopeRequest is the signed admin-op envelope of
// /directive/list and /directive/revoke.
type DirectiveEnvelopeRequest struct {
	Envelope  string `json:"envelope"`  // base64/std of the EXACT signed bytes
	Signature string `json:"signature"` // base64/std of the armored ssh signature
}

// DirectiveSendResponse is the reply of POST /directive/send.
type DirectiveSendResponse struct {
	ID        string `json:"id"`
	Delivered bool   `json:"delivered"`
}

// DirectiveResolveResponse is the reply of GET /directive/resolve: the target
// agent's current CN, agent name and directive generation.
type DirectiveResolveResponse struct {
	CN         string `json:"cn"`
	Slug       string `json:"slug"`
	Generation int    `json:"generation"`
}

// DirectiveListResponse is the reply of POST /directive/list. T is the
// broker's record type on the producer side and json.RawMessage on a consumer
// that only relays the records.
type DirectiveListResponse[T any] struct {
	Directives []T `json:"directives"`
}

// DirectiveRevokeResponse is the reply of POST /directive/revoke.
type DirectiveRevokeResponse struct {
	Revoked bool `json:"revoked"`
	// NotPersisted: the revocation holds in the broker's memory but could not
	// be written to disk, so a broker restart inside the directive's lifetime
	// would make it active again.
	NotPersisted bool `json:"not_persisted,omitempty"`
}

// DirectiveSelftestResponse is the reply of POST /directive/selftest.
type DirectiveSelftestResponse struct {
	OK bool `json:"ok"`
}

// ErrorResponse is the JSON error body of the directive routes
// ({"error": "..."}).
type ErrorResponse struct {
	Error string `json:"error"`
}

// OperationSpec is one operation in a registration request.
type OperationSpec struct {
	Name        string            `json:"name"`
	CaveatParam map[string]string `json:"caveat_param,omitempty"`
}

// RegisterRequest is the body of POST /register (admin listener only).
type RegisterRequest struct {
	Name          string              `json:"name"`
	Backend       string              `json:"backend"`
	Operations    []OperationSpec     `json:"operations"`
	AllowedValues map[string][]string `json:"allowed_values,omitempty"`
	FirstParty    bool                `json:"first_party,omitempty"`
}

// RegisterResponse gives the registering tool the broker's verification key and
// current epoch, so it can verify tokens and their freshness itself.
type RegisterResponse struct {
	PublicKey string `json:"public_key"`
	Epoch     int    `json:"epoch"`
}

// EpochResponse reports the broker's current minimum acceptable token epoch,
// plus the serving process's binary version and a digest of its
// broker-relevant configuration. Callers treat empty fields as a mismatch.
type EpochResponse struct {
	Epoch      int    `json:"epoch"`
	Version    string `json:"version,omitempty"`
	ConfigHash string `json:"config_hash,omitempty"`
}

// RevokeRequest is the body of POST /revoke.
type RevokeRequest struct {
	Agent string `json:"agent"`
}

// BootstrapResponse is the reply of POST /bootstrap: the manager's single-use
// enrolment ticket.
type BootstrapResponse struct {
	Ticket string `json:"ticket"`
}

// WorkerListResponse is the /worker/list reply envelope. It is generic over
// the agent record so this package stays a leaf.
type WorkerListResponse[T any] struct {
	Agents []T `json:"agents"`
}

// MsgListResponse is the /msg/list reply envelope. Generic over the event type
// for the same reason as WorkerListResponse.
type MsgListResponse[T any] struct {
	Events []T `json:"events"`
}
