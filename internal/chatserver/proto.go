package chatserver

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// Protocol is the version of the protocol. The client sends it on every
// call in ProtocolHeader, and the server refuses a call with another value
// or none (HTTP 426, WordProtocol); hello carries it back.
const Protocol = 2

// ProtocolHeader carries the caller's protocol version on every call.
const ProtocolHeader = "X-Lever-Protocol"

// VersionText is the refusal of a caller of another protocol version, the
// same words on both sides.
func VersionText(server, caller int) string {
	return fmt.Sprintf("chat: this server speaks protocol %d and the caller %d: "+
		"run the chat server on a hub of this version, and upgrade every instance of that hub together", server, caller)
}

// Limits of the protocol, on both sides.
const (
	// MaxBody bounds a request body.
	MaxBody = 256 << 10
	// MaxResponse bounds a response body. The client refuses a larger one;
	// the server trims a page of history to fit it.
	MaxResponse = 1 << 20
	// MaxPage is the most messages one page of history holds.
	MaxPage = 200
	// MaxSummaryRooms is the most rooms one summary request names.
	MaxSummaryRooms = 256
	// MaxSinceOwn is how many of the others' newest times a summary keeps
	// after the reader's own last message.
	MaxSinceOwn = 32
	// MaxRoomList is the most triples one page of GET /v1/rooms holds.
	MaxRoomList = 256
	// MaxRefusedKeys is how many refused keys GET /v1/status keeps.
	MaxRefusedKeys = 16
)

// Error words, the "error" of an answer that is not 200.
const (
	WordUnauthenticated = "unauthenticated" // 401: the connection proved no instance
	WordForbidden       = "forbidden"       // 403: a room, id or party of another instance, or a bad signature
	WordBadRequest      = "bad-request"     // 400: malformed, unknown field, a refused value
	WordNotFound        = "not-found"       // 404: no such route
	WordTooLarge        = "too-large"       // 413: a body over MaxBody
	WordPending         = "pending"         // 403: the instance asked to connect and the operator has not approved it
	WordConflict        = "conflict"        // 409: the id is held by another message
	WordKeyReused       = "key-reused"      // 409: the key is held by another message, which the answer carries
	WordFinal           = "final"           // 409: the delivery state is final
	WordStore           = "store"           // 500: the store failed
	WordQuota           = "quota"           // 429: the instance used its posts or bytes this hour
	WordFull            = "full"            // 507: the instance's store holds its rooms or its bytes, or a guest's share of an owner's store is full: waiting an hour does not help, only rotation or the owner's deletion frees it
	WordProtocol        = "protocol"        // 426: the call carries another protocol version, or none
	WordDeleted         = "deleted"         // 410: the room's record is a tombstone
)

// Hello is the answer to GET /v1/hello.
type Hello struct {
	Protocol int `json:"protocol"`
	// Caller is the instance the server authenticated the connection as.
	Caller string `json:"caller"`
	// Card is the server's identity card, in the card's own JSON form
	// (identity.Card.Marshal); absent when the server has no identity (a
	// local server).
	Card json.RawMessage `json:"card,omitempty"`
	// State is "approved" for an instance the server serves, and "pending"
	// for a key the server does not know, which may send a request.
	State string `json:"state,omitempty"`
}

// ConnectRequest is the body of POST /v1/connect: the instance's own
// identity card, as it makes it (identity.Card.Marshal).
type ConnectRequest struct {
	Card json.RawMessage `json:"card"`
}

// ConnectAnswer answers a request: the key's state (approved, pending,
// refused or revoked) and the fingerprint the operator will compare.
type ConnectAnswer struct {
	State       string `json:"state"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// SharedDirectory is the answer to GET /v1/shared: the shared rooms the
// caller is a member of, with each member's key, so the caller's broker can
// check a message another instance signed. The server vouches for the
// members here: a broker takes a foreign key from this answer, over the
// connection it pinned the server on, and from nowhere else.
type SharedDirectory struct {
	Rooms []SharedRoomView `json:"rooms"`
}

// SharedRoomView is one shared room in the directory.
type SharedRoomView struct {
	ID      string             `json:"id"`
	Name    string             `json:"name"`
	Members []SharedMemberView `json:"members"`
}

// SharedMemberView is one member of a shared room: the instance, its name as
// its card says it, its public key and the agents of it that may be named.
type SharedMemberView struct {
	Instance string   `json:"instance"`
	Name     string   `json:"name,omitempty"`
	Key      []byte   `json:"key"`
	Agents   []string `json:"agents"`
}

// PostAnswer is the answer to a post: the message's sequence number in its
// room. A replay of a stored post answers its first number.
type PostAnswer struct {
	Seq uint64 `json:"seq"`
	// Epoch names the numbering Seq is in (see RoomTriple.Epoch).
	Epoch uint64 `json:"epoch,omitempty"`
}

// Page is the answer to GET /v1/rooms/{room}/messages.
type Page struct {
	Messages []msgstore.Message `json:"messages"`
	// More says messages lie beyond the page in the direction it was read.
	More bool `json:"more"`
	// Epoch names the numbering the page's numbers are in (see
	// RoomTriple.Epoch).
	Epoch uint64 `json:"epoch,omitempty"`
}

// Mark kinds.
const (
	MarkRead     = "read"
	MarkDelivery = "delivery"
)

// Mark is the body of POST /v1/rooms/{room}/marks: a read mark for one of
// the caller's parties, or a delivery state for one of the caller's agents.
type Mark struct {
	Kind string `json:"kind"`
	// Read: the reader (a party) and the newest message it read.
	Reader string `json:"reader,omitempty"`
	Upto   string `json:"upto,omitempty"`
	// Delivery: the message, the recipient agent and its new state.
	ID    string `json:"id,omitempty"`
	Party string `json:"party,omitempty"`
	State string `json:"state,omitempty"`
}

// SummaryRequest is the body of POST /v1/summary.
type SummaryRequest struct {
	Reader string   `json:"reader"`
	Rooms  []string `json:"rooms"`
}

// Summary is one reader's view of one room. It holds ids, numbers and
// times, never text.
type Summary struct {
	Unread    int             `json:"unread"` // at most msgstore.MaxUnread
	Read      string          `json:"read,omitempty"`
	LastOwn   *msgstore.Stamp `json:"last_own,omitempty"`
	LastOther *msgstore.Stamp `json:"last_other,omitempty"`
	// OtherSinceOwn is the times of the others' messages after LastOwn,
	// the newest MaxSinceOwn of them, oldest first.
	OtherSinceOwn []time.Time `json:"other_since_own,omitempty"`
	// Epoch names the caller's numbering of the room (see
	// RoomTriple.Epoch).
	Epoch uint64 `json:"epoch,omitempty"`
}

// SummaryAnswer is the answer to POST /v1/summary: a summary for each room
// asked for.
type SummaryAnswer struct {
	Rooms map[string]Summary `json:"rooms"`
}

// ErrorAnswer is the body of every answer that is not 200.
type ErrorAnswer struct {
	Error  string `json:"error"`
	Detail string `json:"detail,omitempty"`
	// Message is the message that holds the key, on WordKeyReused.
	Message *msgstore.Message `json:"message,omitempty"`
}

// RoomTriple is one room of GET /v1/rooms: its id, and the rev and digest
// (identity.Record.DigestHex) of the record the server would serve the
// caller. Never the record itself.
type RoomTriple struct {
	ID   string `json:"id"`
	Rev  uint64 `json:"rev"`
	Hash string `json:"hash"`
	// Epoch names the caller's numbering of the room's rows. A member's
	// numbers restart when its span is closed and opened again, and every
	// number restarts when the room is deleted and made again; the epoch
	// then changes, and a reader that keeps a number (a feed cursor)
	// starts again from 0. It is not ordered, only compared; 0 means not
	// known (a store from before epochs, or a deleted room).
	Epoch uint64 `json:"epoch,omitempty"`
}

// RoomList is the answer to GET /v1/rooms?owner=<id>&after=<id>: the
// caller's view of the owner's rooms with ids above after, in id order, at
// most MaxRoomList. More says rooms lie beyond the page; the next page
// starts after the last id.
type RoomList struct {
	Rooms []RoomTriple `json:"rooms"`
	More  bool         `json:"more"`
}

// PutAnswer is the answer to PUT /v1/rooms/{id}: the rev the server holds
// now.
type PutAnswer struct {
	Rev uint64 `json:"rev"`
}

// Status is the answer to GET /v1/status, for the supervising instance on
// the Unix listener only.
type Status struct {
	// Refused is the last MaxRefusedKeys keys a TLS handshake refused, newest
	// first.
	Refused []RefusedKey `json:"refused"`
	// EqualRev counts records refused for an equal rev with other content.
	EqualRev uint64 `json:"equal_rev"`
	// Sandbox is what the server's process says of its sandbox
	// (SandboxStatus.String: "unavailable" where it has none); "" for a
	// server that does not run as a child.
	Sandbox string `json:"sandbox"`
}

// RefusedKey is one key no pin lists: the hex SHA-256 of the key, how often
// it was refused and when last.
type RefusedKey struct {
	Key   string    `json:"key"`
	Count uint64    `json:"count"`
	Last  time.Time `json:"last"`
}
