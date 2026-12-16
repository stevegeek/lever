package chatserver

import (
	"encoding/json"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
)

// Protocol is the version hello carries. A broker refuses a server with
// another number.
const Protocol = 1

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
	WordFull            = "full"            // 507: the instance's store holds its rooms or its bytes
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
}

// Page is the answer to GET /v1/rooms/{room}/messages.
type Page struct {
	Messages []msgstore.Message `json:"messages"`
	// More says messages lie beyond the page in the direction it was read.
	More bool `json:"more"`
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
