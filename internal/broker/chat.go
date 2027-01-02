package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

// ChatConfig configures message verification: the host records an agent's
// message_verify call is answered from.
type ChatConfig struct {
	// UsedPath persists the one-use rule across restarts. "" keeps it in
	// memory only.
	UsedPath string
	// SentLedgerDir is the sent ledger. "" means the state directory is
	// inside the tree: sends go out unrecorded and no lever message can be
	// verified.
	SentLedgerDir string
	// Server is the chat server, which keeps every room's messages, and
	// Identity the instance identity that signs each message and verifies
	// each one read back. Without both there is no chat: every chat route
	// answers 503 and no party message is posted or delivered, agent
	// messaging included.
	Server   ChatServer
	Identity *identity.Identity
	// Ready reports the chat server up (nil: always). While it is down chat
	// answers 503 and nothing is delivered.
	Ready func() bool
	// Why says why the chat server is not up, in a line (nil or "": no
	// reason known); `lever doctor` shows it.
	Why func() string
	// ContactSession reports why a contact's post may not reach the agent
	// now (its session is not fresh), or nil. nil: a contact's post reaches
	// no agent.
	ContactSession func(agent string) error
	// Central says chat is kept on a central server; a hub's broker needs
	// it (NewHub).
	Central bool
	// OperatorSeenPath persists the ids of messages counted as an operator's
	// across restarts, against a replay. "": memory only.
	OperatorSeenPath string
	// Records keeps the standing rooms and the rooms made on the page on
	// room records (roomsnew.go, roomspage.go); nil: the broker has no
	// rooms, and every room question is refused (noRooms).
	Records *ChatRecords
}

// ChatRecords is what standing rooms on records need beside the chat
// server: the local records directory, the server's
// record routes and the reader's key history.
type ChatRecords struct {
	// Dir is .lever-state/chat-records: own/<id>.json, outside the server's
	// directory.
	Dir string
	// Server is the chat server's record routes (chatclient.Client).
	Server RecordServer
	// Retired is retired.json and PinHistory pins.json (identity.ReadRetired,
	// ReadPins). The current key is never taken as retired: an entry equal
	// to it (a rotation that stopped half way) is left out.
	Retired    identity.RetiredKeys
	PinHistory identity.PinHistory
	// Pins are the current pins of the other instances whose key config
	// gives in full: a hub's chat.serve.instances, or a chat.instances
	// entry with a card. PinNames is the local name config gives each
	// pinned instance (the page's label; never the other instance's own
	// word).
	Pins     []identity.Pin
	PinNames map[string]string
	// Fingerprints are the chat.instances entries with no card: instance
	// id -> the pinned fingerprint (any spacing). A fingerprint commits to
	// one key (identity.Fingerprint), so the key is resolved without a
	// card (pins.go): from pins.json, or from the instance's own entry in a
	// record, accepted only on a full match; until then the instance is not
	// pinned (its rows are unverified, nothing reaches an agent). Trust
	// comes from the pin, never from the record.
	Fingerprints map[string]string
	// Joins is chat.instances[].join by pinned instance: the
	// rooms that instance owns in which this one takes part.
	Joins map[string]JoinPolicy
	// SavePins writes pins.json (identity.WritePins in the identity
	// directory, whose lock the broker's process holds): at start and each
	// time a fingerprint pin is resolved. nil: the history is not written.
	SavePins func(identity.PinHistory) error
}

// JoinPolicy is one pin's chat.instances[].join: Agents are this
// instance's agents (names, or patterns of rooms.RemoteJoin) that may take
// part in the rooms the pinned instance owns, Operators the logins of that instance that count as this
// instance's operator (in its rooms this instance joined, and in this
// instance's remote/ rooms with it), MaxRooms bounds the rooms joined,
// Wake gives those operators a local operator's wake in remote/ rooms, and
// ReadAll shows those agents, in chat_history, the messages of other
// instances lever did not send them (readsAll).
type JoinPolicy struct {
	Agents    []string
	Operators []string
	MaxRooms  int
	Wake      bool
	ReadAll   bool
}

// RecordServer is the chat server's record routes as the broker uses them
// (chatclient.Client). Every answer is untrusted: a record is verified
// against the local file before it counts.
type RecordServer interface {
	// Record is the server's record of id, or an *chatclient.Error with
	// status 404 when it holds none.
	Record(ctx context.Context, id string) ([]byte, error)
	PutRecord(ctx context.Context, rec []byte) (uint64, error)
	Rooms(ctx context.Context, owner, after string) ([]chatclient.RoomTriple, bool, error)
}

// chatRepeatGrace is how long a verified message still verifies for the same
// agent, marked as a repeat. A repeat is not a second authority (the skill
// acts on it only if not acted on yet); it exists so a genuine envelope that
// injected text made the agent check early is not lost.
const chatRepeatGrace = 10 * time.Minute

// useRetention outlasts the longest verify window (sentledger.Window).
const useRetention = 2 * sentledger.Window

const usesRotateAt = 4 << 20

// chatUses records which messages each agent has verified, so each verifies
// once. A verified message is keyed by "lever:" + its sent id, whatever its
// kind. It is written through to path (0600) and re-read before each use,
// so neither a restart nor a second broker during a handoff re-opens a
// message inside its window.
//
// Every persistence failure fails closed. A use that cannot be written is
// not granted. If the record cannot be read at start, then until
// sentledger.Window has passed every entry recorded before start is refused
// (notBefore): the broker cannot know which were used.
type chatUses struct {
	mu        sync.Mutex
	path      string
	used      map[string]time.Time // caller + "\x00" + message id → when verified
	notBefore time.Time            // zero unless the record could not be read at start
	degraded  time.Time            // until when notBefore applies
}

type chatUseLine struct {
	Caller string    `json:"caller"`
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
}

func useKey(caller, id string) string { return caller + "\x00" + id }

const usesLabel = "record of verified messages"

// readUses reads path and its rotated copy. A directory or file another user
// can write, a symlink, or a swapped file is hostledger.ErrUnsafe, so no one
// but the broker's user can mark a message used or make the broker start
// degraded.
func readUses(path string, now time.Time) ([]chatUseLine, error) {
	if err := hostledger.CheckDir(filepath.Dir(path), usesLabel); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []chatUseLine
	for _, p := range []string{path + ".1", path} {
		err := hostledger.ReadFile(p, usesLabel, func(l []byte) {
			var c chatUseLine
			if json.Unmarshal(l, &c) == nil && c.ID != "" && now.Sub(c.At) <= useRetention {
				out = append(out, c)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rotateUses rotates only when the current .1 is older than useRetention, so
// a rotation never drops a use that can still matter. It never follows a
// symlink and does nothing in an unsafe directory.
func rotateUses(path string, now time.Time) {
	if hostledger.CheckDir(filepath.Dir(path), usesLabel) != nil {
		return
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= usesRotateAt {
		return
	}
	if old, err := os.Lstat(path + ".1"); err == nil && now.Sub(old.ModTime()) <= useRetention {
		return
	}
	_ = os.Rename(path, path+".1")
}

// newChatUses never rewrites the record: a rewrite could drop a use another
// broker appends during a restart handoff.
func newChatUses(path string, now time.Time) *chatUses {
	u := &chatUses{path: path, used: map[string]time.Time{}}
	if path == "" {
		return u
	}
	keep, err := readUses(path, now)
	if err != nil {
		u.notBefore, u.degraded = now, now.Add(sentledger.Window)
		return u
	}
	for _, c := range keep {
		u.used[useKey(c.Caller, c.ID)] = c.At
	}
	return u
}

var errUseNotRecorded = errors.New("cannot record the verification")

type useWant struct {
	id       string
	recorded time.Time
}

type useGot struct {
	at    time.Time
	fresh bool
}

func (u *chatUses) take(caller, id string, recorded, now time.Time) (time.Time, bool, error) {
	got, err := u.takeAll(caller, []useWant{{id: id, recorded: recorded}}, now)
	if err != nil {
		return time.Time{}, false, err
	}
	return got[0].at, got[0].fresh, nil
}

// late reports from memory alone that caller used id longer than
// chatRepeatGrace ago: another verify of it is refused whatever the file
// says.
func (u *chatUses) late(caller, id string, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	at, ok := u.used[useKey(caller, id)]
	return ok && now.Sub(at) > chatRepeatGrace
}

// takeAll is all or nothing: it checks every id before it writes one append,
// so a failure never leaves a match used without its text reaching the agent.
func (u *chatUses) takeAll(caller string, want []useWant, now time.Time) ([]useGot, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, w := range want {
		if !u.notBefore.IsZero() && now.Before(u.degraded) && w.recorded.Before(u.notBefore) {
			return nil, errors.New("the record of verified messages could not be read at broker start")
		}
	}
	for k, t := range u.used {
		if now.Sub(t) > useRetention {
			delete(u.used, k)
		}
	}
	if u.path != "" {
		// Another broker may have recorded a use since this one started.
		lines, err := readUses(u.path, now)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errUseNotRecorded, err)
		}
		for _, c := range lines {
			if t, ok := u.used[useKey(c.Caller, c.ID)]; !ok || c.At.Before(t) {
				u.used[useKey(c.Caller, c.ID)] = c.At
			}
		}
	}
	got := make([]useGot, len(want))
	var buf []byte
	var fresh []string
	for i, w := range want {
		k := useKey(caller, w.id)
		if t, ok := u.used[k]; ok {
			got[i] = useGot{at: t}
			continue
		}
		if slices.Contains(fresh, k) {
			got[i] = useGot{at: now}
			continue
		}
		fresh = append(fresh, k)
		got[i] = useGot{at: now, fresh: true}
		line, _ := json.Marshal(chatUseLine{Caller: caller, ID: w.id, At: now})
		buf = append(append(buf, line...), '\n')
	}
	if u.path != "" && len(buf) > 0 {
		rotateUses(u.path, now)
		f, err := os.OpenFile(u.path, os.O_CREATE|os.O_RDWR|os.O_APPEND|hostledger.ONoFollow, 0o600)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errUseNotRecorded, err)
		}
		// After a torn last line, start on a new line.
		if fi, err := f.Stat(); err == nil && fi.Size() > 0 {
			last := make([]byte, 1)
			if _, err := f.ReadAt(last, fi.Size()-1); err == nil && last[0] != '\n' {
				buf = append([]byte{'\n'}, buf...)
			}
		}
		_, werr := f.Write(buf)
		cerr := f.Chmod(0o600)
		if err := errors.Join(werr, cerr, f.Close()); err != nil {
			return nil, fmt.Errorf("%w: %v", errUseNotRecorded, err)
		}
	}
	for _, k := range fresh {
		u.used[k] = now
	}
	return got, nil
}
