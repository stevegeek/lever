package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"gopkg.in/yaml.v3"
)

// Chat is the `chat:` block: where the instance's chat is kept, the keys of
// other instances this instance pins, and the hub whose rooms it joins.
type Chat struct {
	Server ChatServer `yaml:"server"`
	// Instances pins other instances of the central server by id and
	// fingerprint. A message of another instance counts as that instance's
	// only while the server gives the id the key with the pinned fingerprint.
	Instances []ChatInstancePin `yaml:"instances"`
	// Hub lets this instance's agents join rooms that the named instance
	// makes on the central server, with no rooms[] entry per room.
	Hub *ChatHub `yaml:"hub"`
}

// ChatInstancePin is one `chat.instances` entry: an instance id (lever
// identity show) and its fingerprint, got from its operator by another
// channel.
type ChatInstancePin struct {
	Instance    string `yaml:"instance"`
	Fingerprint string `yaml:"fingerprint"`
}

// ChatHub is `chat.hub`: the instance (an id chat.instances pins) whose
// rooms of two members, that instance and this one, this instance joins.
// Agents are the agents of this instance that may take part, Operators the
// logins of the hub that count as this instance's operator there, and
// MaxRooms bounds the rooms joined (default DefaultHubRooms).
type ChatHub struct {
	Instance  string   `yaml:"instance"`
	Operators []string `yaml:"operators"`
	Agents    []string `yaml:"agents"`
	MaxRooms  int      `yaml:"max_rooms"`
}

// Bounds of chat.instances and chat.hub. MaxHubRooms and the 16 configured
// shared rooms (MaxSharedRooms) together are the 64 rooms the chat client
// accepts in one directory answer.
const (
	MaxChatInstances = 64
	MaxHubOperators  = 32
	DefaultHubRooms  = 16
	MaxHubRooms      = 48
)

// EffectiveMaxRooms is max_rooms, or DefaultHubRooms when unset.
func (h ChatHub) EffectiveMaxRooms() int {
	if h.MaxRooms == 0 {
		return DefaultHubRooms
	}
	return h.MaxRooms
}

// ChatServer is `chat.server`: `local` (the default, also when unset), or a
// central server named by its URL, its card file and the fingerprint the
// operator got from the server's operator by another channel. The
// fingerprint is the pin: the card file is read at load and must match it.
//
// AdminSocket, on the instance that runs the server on the same host, is the
// server's admin socket: with it this instance makes shared rooms (it is a
// hub). Any process that reaches the socket is the server's full admin, so
// the path must lie outside the tree and every jail mount.
type ChatServer struct {
	URL         string `yaml:"url"`
	Card        string `yaml:"card"`
	Fingerprint string `yaml:"fingerprint"`
	AdminSocket string `yaml:"admin_socket"`
}

// ChatServerLocal is the scalar form of the default.
const ChatServerLocal = "local"

var (
	chatKeys         = []string{"server", "instances", "hub"}
	chatServerKeys   = []string{"url", "card", "fingerprint", "admin_socket"}
	chatInstanceKeys = []string{"instance", "fingerprint"}
	hubBlockKeys     = []string{"instance", "operators", "agents", "max_rooms"}
	fingerprintRE    = regexp.MustCompile(`^[0-9a-f]{4}( [0-9a-f]{4}){7}$`)
)

// UnmarshalYAML refuses unknown keys.
func (c *Chat) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat", chatKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain Chat
	return n.Decode((*plain)(c))
}

// UnmarshalYAML refuses unknown keys.
func (p *ChatInstancePin) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.instances[]", chatInstanceKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatInstancePin
	return n.Decode((*plain)(p))
}

// UnmarshalYAML refuses unknown keys.
func (h *ChatHub) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.hub", hubBlockKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatHub
	return n.Decode((*plain)(h))
}

// UnmarshalYAML takes `local` or a map of url, card and fingerprint, and
// refuses anything else.
func (s *ChatServer) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != ChatServerLocal {
			return fmt.Errorf("config: line %d: chat.server must be %q or a map of url, card and fingerprint", n.Line, ChatServerLocal)
		}
		*s = ChatServer{}
		return nil
	}
	if err := strictKeys(n, "chat.server", chatServerKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatServer
	if err := n.Decode((*plain)(s)); err != nil {
		return err
	}
	if s.URL == "" || s.Card == "" || s.Fingerprint == "" {
		return fmt.Errorf("config: line %d: a central chat.server needs url, card and fingerprint", n.Line)
	}
	return nil
}

// Central reports whether chat is kept on a central server.
func (c Chat) Central() bool { return c.Server.URL != "" }

// validateIdentity checks `description:` and `chat:`. It reads no file;
// loadChatServerCard does that.
func (a *App) validateIdentity() error {
	if err := identity.CheckText("description", a.Description, identity.MaxDescription); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if !a.Chat.Central() {
		if len(a.Chat.Instances) > 0 || a.Chat.Hub != nil {
			return errors.New("config: chat.instances and chat.hub need a central chat.server")
		}
		return nil
	}
	s := a.Chat.Server
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return fmt.Errorf("config: chat.server.url %q must be https://<host>[:<port>] with no path, query or user", s.URL)
	}
	if !fingerprintRE.MatchString(s.Fingerprint) {
		return fmt.Errorf("config: chat.server.fingerprint must be eight groups of four lower-case hex digits separated by single spaces, as `lever identity check` prints it")
	}
	if p := s.AdminSocket; p != "" && (!filepath.IsAbs(p) || filepath.Clean(p) != p) {
		return fmt.Errorf("config: chat.server.admin_socket %q must be an absolute, clean path (the chat server's admin socket on this host)", p)
	}
	pins, err := a.validateChatInstances()
	if err != nil {
		return err
	}
	return a.validateChatHub(pins)
}

// validateChatInstances checks chat.instances and returns the pins, id ->
// 32 hex digits. An id a shared room's operators also pin must have the
// same fingerprint there: one id, one key.
func (a *App) validateChatInstances() (map[string]string, error) {
	if len(a.Chat.Instances) > MaxChatInstances {
		return nil, fmt.Errorf("config: chat.instances lists %d instances; at most %d", len(a.Chat.Instances), MaxChatInstances)
	}
	pins := map[string]string{}
	for _, p := range a.Chat.Instances {
		fp := SharedOperatorFingerprint(p.Fingerprint)
		switch {
		case !ids.ValidInstance(p.Instance):
			return nil, fmt.Errorf("config: chat.instances: %q is not an instance id (lever identity show prints it)", p.Instance)
		case fp == "":
			return nil, fmt.Errorf("config: chat.instances: instance %s has no fingerprint (eight groups of four hex digits, from lever identity show on that instance)", p.Instance)
		case pins[p.Instance] != "":
			return nil, fmt.Errorf("config: chat.instances lists instance %s twice", p.Instance)
		}
		pins[p.Instance] = fp
	}
	for _, r := range a.Rooms {
		if r.Shared == nil {
			continue
		}
		for _, o := range r.Shared.Operators {
			if fp, ok := pins[o.Instance]; ok && fp != SharedOperatorFingerprint(o.Fingerprint) {
				return nil, fmt.Errorf("config: rooms: room %q: shared operator %s of %s has another fingerprint than chat.instances pins for that instance; one instance has one key", r.Name, o.Login, o.Instance)
			}
		}
	}
	return pins, nil
}

// validateChatHub checks chat.hub against the pins. Whether the hub is the
// chat server itself or this instance is checked where those ids are known
// (loadChatServerCard, and the broker at start).
func (a *App) validateChatHub(pins map[string]string) error {
	h := a.Chat.Hub
	if h == nil {
		return nil
	}
	switch {
	case !ids.ValidInstance(h.Instance):
		return fmt.Errorf("config: chat.hub.instance %q is not an instance id (lever identity show prints it)", h.Instance)
	case pins[h.Instance] == "":
		return fmt.Errorf("config: chat.hub.instance %s is not in chat.instances; pin its fingerprint there", h.Instance)
	case h.MaxRooms < 0 || h.MaxRooms > MaxHubRooms:
		return fmt.Errorf("config: chat.hub.max_rooms is %d; it must be 1 to %d (unset: %d)", h.MaxRooms, MaxHubRooms, DefaultHubRooms)
	case len(h.Agents) == 0:
		return errors.New("config: chat.hub lists no agents; list the agents of this instance that may join the hub's rooms")
	case len(h.Operators) > MaxHubOperators:
		return fmt.Errorf("config: chat.hub lists %d operators; at most %d", len(h.Operators), MaxHubOperators)
	}
	for i, ag := range h.Agents {
		switch {
		case !a.knownAgent(ag):
			return fmt.Errorf("config: chat.hub.agents lists %q, which is not a declared worker or the manager (%s)", ag, a.Name)
		case slices.Contains(h.Agents[:i], ag):
			return fmt.Errorf("config: chat.hub.agents lists %q twice", ag)
		}
	}
	for i, l := range h.Operators {
		switch {
		case !ids.ValidLogin(l):
			return fmt.Errorf("config: chat.hub.operators lists %q, which is not a login (lower case, no spaces or '/' ':' ',')", l)
		case slices.Contains(h.Operators[:i], l):
			return fmt.Errorf("config: chat.hub.operators lists %q twice", l)
		}
	}
	return nil
}

// loadChatServerCard reads the pinned server card of a central chat.server,
// verifies its signature, and requires its fingerprint to equal the one in
// lever.yaml. The path was resolved against the instance root at load,
// before checkHostPathsOutsideTree refused it in the tree or behind a link
// into the tree. Its last component may not be a symbolic link. A swapped
// file fails the fingerprint anyway.
func (a *App) loadChatServerCard() error {
	if !a.Chat.Central() {
		return nil
	}
	s := a.Chat.Server
	b, err := readCardFile(s.Card)
	if err != nil {
		return fmt.Errorf("config: chat.server.card %q: %w", s.Card, err)
	}
	c, err := identity.ParseCard(b)
	if err != nil {
		return fmt.Errorf("config: chat.server.card %q: %w", s.Card, err)
	}
	if c.Kind != identity.KindServer {
		return fmt.Errorf("config: chat.server.card %q is a card of kind %q, not of a chat server", s.Card, c.Kind)
	}
	// The card's own fingerprint is not printed: an operator must get it
	// from the server's operator, not copy it from what the file says.
	if c.Fingerprint() != s.Fingerprint {
		return fmt.Errorf("config: chat.server.card %q does not match chat.server.fingerprint; "+
			"get the server's fingerprint from its operator by another channel, and do not take it from the card file", s.Card)
	}
	a.chatServerCard = &c
	if h := a.Chat.Hub; h != nil && h.Instance == c.ID {
		return fmt.Errorf("config: chat.hub.instance is the chat server's own id; name the instance that makes the rooms")
	}
	// A shared room's id is owned by the server, not by an instance: an id of
	// another owner would name some instance's own room.
	for _, r := range a.Rooms {
		if r.Shared == nil {
			continue
		}
		if owner, ok := ids.RoomOwner(r.Shared.ID); !ok || owner != c.ID {
			return fmt.Errorf("config: rooms: room %q: shared.id is not a room of the pinned chat server (its id is owned by %s)", r.Name, owner)
		}
	}
	return nil
}

// ChatServerCard is the verified card of a central chat server, and false in
// local mode or for an App that was not loaded from a file.
func (a *App) ChatServerCard() (identity.Card, bool) {
	if a.chatServerCard == nil {
		return identity.Card{}, false
	}
	return *a.chatServerCard, true
}

// readCardFile opens p without following a final symbolic link and requires
// a regular file of at most identity.MaxCardBytes. O_NONBLOCK: a FIFO does
// not hang the open; the regular-file check then refuses it.
func readCardFile(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow|syscall.O_NONBLOCK, 0)
	if err != nil {
		if fi, lerr := os.Lstat(p); lerr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("is a symbolic link; name the card file itself")
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, identity.MaxCardBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > identity.MaxCardBytes {
		return nil, fmt.Errorf("is over %d bytes", identity.MaxCardBytes)
	}
	return b, nil
}
