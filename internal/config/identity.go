package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	// Serve makes a hub run the central chat server for the instances it
	// lists (hub: only).
	Serve *ChatServe `yaml:"serve"`
}

// ChatInstancePin is one `chat.instances` entry: an instance id (lever
// identity show) and its fingerprint, got from its operator by another
// channel. Name is this instance's own label for it, shown in place of the
// id's digits; Join lets this instance take part in the rooms it owns.
// Card, optional, is that instance's card file (lever identity card on
// it): read at load and checked against the id and the fingerprint, it
// gives the pinned key itself (Pin). Without it the pin is the fingerprint
// alone.
type ChatInstancePin struct {
	Instance    string    `yaml:"instance"`
	Fingerprint string    `yaml:"fingerprint"`
	Card        string    `yaml:"card"`
	Name        string    `yaml:"name"`
	Join        *ChatJoin `yaml:"join"`

	// card is the verified card, set at load.
	card *identity.Card
}

// Pin is the pinned instance's id and key from its verified card; false
// when the entry names no card or was not loaded from a file.
func (p ChatInstancePin) Pin() (identity.Pin, bool) {
	if p.card == nil {
		return identity.Pin{}, false
	}
	return p.card.Pin(), true
}

// ChatJoin is `chat.instances[].join`: the rooms the pinned instance owns
// in which this instance takes part. Agents are this instance's agents that
// may be members, Operators the logins of the pinned instance that count as
// this instance's operator there, MaxRooms bounds the rooms joined
// (default DefaultJoinRooms), and Wake gives those operators a local
// operator's wake.
type ChatJoin struct {
	Agents    []string `yaml:"agents"`
	Operators []string `yaml:"operators"`
	MaxRooms  int      `yaml:"max_rooms"`
	Wake      bool     `yaml:"wake"`
}

// EffectiveMaxRooms is max_rooms, or DefaultJoinRooms when unset.
func (j ChatJoin) EffectiveMaxRooms() int {
	if j.MaxRooms == 0 {
		return DefaultJoinRooms
	}
	return j.MaxRooms
}

// ChatServe is `chat.serve` on a hub: the one address its chat server
// listens on, and the instances it serves, each pinned by its card.
type ChatServe struct {
	Listen    string              `yaml:"listen"`
	Instances []ChatServeInstance `yaml:"instances"`
}

// ChatServeInstance is one `chat.serve.instances` entry: the instance's id,
// its card file and the fingerprint its operator sent by another channel,
// a local label, and its quota (a field left out is the default).
type ChatServeInstance struct {
	Instance    string           `yaml:"instance"`
	Fingerprint string           `yaml:"fingerprint"`
	Card        string           `yaml:"card"`
	Name        string           `yaml:"name"`
	Quota       *ChatServerQuota `yaml:"quota"`

	// card is the verified card, set at load.
	card *identity.Card
}

// Pin is the instance's verified pin; false for an entry that was not
// loaded from a file.
func (s ChatServeInstance) Pin() (identity.Pin, bool) {
	if s.card == nil {
		return identity.Pin{}, false
	}
	return s.card.Pin(), true
}

// ServesChat reports a hub that runs the central chat server (chat.serve).
func (a *App) ServesChat() bool { return a.IsHub() && a.Chat.Serve != nil }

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
// accepts in one directory answer. A join's rooms are bounded by the 64
// live rooms a reader keeps of one owner.
const (
	MaxChatInstances = 64
	MaxHubOperators  = 32
	DefaultHubRooms  = 16
	MaxHubRooms      = 48
	DefaultJoinRooms = 16
	MaxJoinRooms     = 64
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
	chatKeys         = []string{"server", "instances", "hub", "serve"}
	chatServerKeys   = []string{"url", "card", "fingerprint", "admin_socket"}
	chatInstanceKeys = []string{"instance", "fingerprint", "card", "name", "join"}
	chatJoinKeys     = []string{"agents", "operators", "max_rooms", "wake"}
	chatServeKeys    = []string{"listen", "instances"}
	chatServeInstKey = []string{"instance", "fingerprint", "card", "name", "quota"}
	chatQuotaKeys    = []string{"posts", "bytes_mib", "rooms", "store_mib"}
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
func (j *ChatJoin) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.instances[].join", chatJoinKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatJoin
	return n.Decode((*plain)(j))
}

// UnmarshalYAML refuses unknown keys.
func (s *ChatServe) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.serve", chatServeKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatServe
	return n.Decode((*plain)(s))
}

// UnmarshalYAML refuses unknown keys, in the entry and in its quota.
func (s *ChatServeInstance) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.serve.instances[]", chatServeInstKey); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "quota" {
			if err := strictKeys(n.Content[i+1], "chat.serve.instances[].quota", chatQuotaKeys); err != nil {
				return fmt.Errorf("config: %w", err)
			}
		}
	}
	type plain ChatServeInstance
	return n.Decode((*plain)(s))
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
	if a.Chat.Serve != nil {
		if !a.IsHub() {
			return errors.New("config: chat.serve needs hub: (an instance with agents never listens for chat)")
		}
		return a.validateChatServe()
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
	if err := checkPinNames("chat.instances", a.Chat.Instances, func(p ChatInstancePin) string { return p.Name }); err != nil {
		return nil, err
	}
	if err := checkPinDigits("chat.instances", a.Chat.Instances, func(p ChatInstancePin) string { return p.Instance }); err != nil {
		return nil, err
	}
	for _, p := range a.Chat.Instances {
		if err := a.validateJoin(p); err != nil {
			return nil, err
		}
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

// checkPinDigits refuses two pins whose ids start with the same 16 hex
// digits: an unnamed instance is named by them in room names and
// envelopes, and an instance chooses its own id.
func checkPinDigits[T any](key string, entries []T, id func(T) string) error {
	seen := map[string]string{}
	for _, e := range entries {
		d := strings.ToLower(strings.ReplaceAll(id(e), "-", ""))
		if len(d) < 16 {
			continue
		}
		if other, ok := seen[d[:16]]; ok && other != id(e) {
			return fmt.Errorf("config: %s: instances %s and %s share their first 16 hex digits, which name an instance in rooms; pin at most one of them", key, other, id(e))
		}
		seen[d[:16]] = id(e)
	}
	return nil
}

// checkPinNames refuses a local label that is not a name (nameRE), or that
// two entries share.
func checkPinNames[T any](key string, entries []T, name func(T) string) error {
	seen := map[string]bool{}
	for _, e := range entries {
		n := name(e)
		if n == "" {
			continue
		}
		if !nameRE.MatchString(n) {
			return fmt.Errorf("config: %s: name %q must match %s", key, n, nameRE)
		}
		if seen[n] {
			return fmt.Errorf("config: %s: two instances are named %q", key, n)
		}
		seen[n] = true
	}
	return nil
}

// validateJoin checks one pin's join block: this instance's agents, logins
// of the pinned instance, and a room bound.
func (a *App) validateJoin(p ChatInstancePin) error {
	j := p.Join
	if j == nil {
		return nil
	}
	what := "config: chat.instances: instance " + p.Instance + ": join"
	switch {
	case j.MaxRooms < 0 || j.MaxRooms > MaxJoinRooms:
		return fmt.Errorf("%s.max_rooms is %d; it must be 1 to %d, or 0 or unset for %d", what, j.MaxRooms, MaxJoinRooms, DefaultJoinRooms)
	case len(j.Agents) == 0:
		return fmt.Errorf("%s lists no agents; list the agents of this instance that may take part in that instance's rooms", what)
	case len(j.Operators) > MaxHubOperators:
		return fmt.Errorf("%s lists %d operators; at most %d", what, len(j.Operators), MaxHubOperators)
	}
	for i, ag := range j.Agents {
		switch {
		case !a.knownAgent(ag):
			return fmt.Errorf("%s.agents lists %q, which is not a declared worker or the manager (%s)", what, ag, a.Name)
		case slices.Contains(j.Agents[:i], ag):
			return fmt.Errorf("%s.agents lists %q twice", what, ag)
		}
	}
	for i, l := range j.Operators {
		switch {
		case !ids.ValidLogin(l):
			return fmt.Errorf("%s.operators lists %q, which is not a login (lower case, no spaces or '/' ':' ',')", what, l)
		case slices.Contains(j.Operators[:i], l):
			return fmt.Errorf("%s.operators lists %q twice", what, l)
		}
	}
	return nil
}

// validateChatServe checks a hub's chat.serve: one literal address of this
// host, and the served instances (their cards are read at load,
// loadServeCards). A hub that serves sets no chat.server and no
// chat.instances: chat.serve.instances are its pins.
func (a *App) validateChatServe() error {
	s := a.Chat.Serve
	switch {
	case a.Chat.Server != (ChatServer{}):
		return errors.New("config: hub: set one of chat.serve (this hub runs the chat server) and chat.server (it uses another's), not both")
	case len(a.Chat.Instances) > 0:
		return errors.New("config: hub: chat.instances is refused with chat.serve; chat.serve.instances are this hub's pins")
	case a.Chat.Hub != nil:
		return errors.New("config: hub: chat.hub is for an agent instance that joins a hub's rooms; a hub does not set it")
	}
	if err := checkServeListen(s.Listen); err != nil {
		return err
	}
	if len(s.Instances) > MaxChatInstances {
		return fmt.Errorf("config: chat.serve.instances lists %d instances; at most %d", len(s.Instances), MaxChatInstances)
	}
	seen := map[string]bool{}
	for _, in := range s.Instances {
		what := fmt.Sprintf("config: chat.serve.instances: instance %q", in.Instance)
		switch {
		case !ids.ValidInstance(in.Instance):
			return fmt.Errorf("%s is not an instance id (lever identity show on that instance prints it)", what)
		case seen[in.Instance]:
			return fmt.Errorf("config: chat.serve.instances lists instance %s twice", in.Instance)
		case !fingerprintRE.MatchString(in.Fingerprint):
			return fmt.Errorf("%s: the fingerprint must be eight groups of four lower-case hex digits separated by single spaces, as `lever identity show` prints it", what)
		case in.Card == "":
			return fmt.Errorf("%s needs card: the instance's card file (lever identity card on that instance)", what)
		}
		seen[in.Instance] = true
		if q := in.Quota; q != nil {
			for _, v := range []int{q.Posts, q.BytesMiB, q.Rooms, q.StoreMiB} {
				if v < 0 || v > maxQuotaValue {
					return fmt.Errorf("%s: a quota is at most %d (0 or left out: the default)", what, maxQuotaValue)
				}
			}
		}
	}
	if err := checkPinDigits("chat.serve.instances", s.Instances, func(in ChatServeInstance) string { return in.Instance }); err != nil {
		return err
	}
	return checkPinNames("chat.serve.instances", s.Instances, func(in ChatServeInstance) string { return in.Name })
}

// checkServeListen requires one literal IP address of this host and a
// port: never an unspecified address in any form, and never a host name
// (the address a name gives can change after the check).
func checkServeListen(listen string) error {
	bad := fmt.Errorf("config: chat.serve.listen %q: name one address of this host", listen)
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return bad
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
		return bad
	}
	return nil
}

// loadServeCards reads the card of each chat.serve instance (paths were
// resolved at load and checked by checkHubHostPaths): an instance's card,
// verified, with the id of its entry and the pinned fingerprint. No two
// share a key, and none is this hub's chat server's own (startChat checks
// the hub's ids, which config cannot know).
func (a *App) loadServeCards() error {
	if a.Chat.Serve == nil {
		return nil
	}
	pins := make([]identity.Pin, 0, len(a.Chat.Serve.Instances))
	for i := range a.Chat.Serve.Instances {
		in := &a.Chat.Serve.Instances[i]
		what := fmt.Sprintf("config: chat.serve.instances: instance %s: card %q", in.Instance, in.Card)
		b, err := readCardFile(in.Card)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		c, err := identity.ParseCard(b)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		switch {
		case c.Kind != identity.KindInstance:
			return fmt.Errorf("%s is a card of kind %q, not of an instance", what, c.Kind)
		case c.ID != in.Instance:
			return fmt.Errorf("%s is the card of another instance (%s)", what, c.ID)
		case c.Fingerprint() != in.Fingerprint:
			return fmt.Errorf("%s does not match its fingerprint; get the instance's fingerprint from its operator by another channel", what)
		}
		in.card = &c
		pins = append(pins, c.Pin())
	}
	if err := identity.CheckPins(pins); err != nil {
		return fmt.Errorf("config: chat.serve.instances: %w", err)
	}
	return nil
}

// loadPinCards reads the card of each chat.instances entry that names one
// (paths were resolved at load and checked by checkHostPathsOutsideTree or
// checkHubHostPaths), as loadServeCards does for chat.serve: an instance's
// card, verified, with the id of its entry and the pinned fingerprint. No
// two share a key.
func (a *App) loadPinCards() error {
	var pins []identity.Pin
	for i := range a.Chat.Instances {
		p := &a.Chat.Instances[i]
		if p.Card == "" {
			continue
		}
		what := fmt.Sprintf("config: chat.instances: instance %s: card %q", p.Instance, p.Card)
		b, err := readCardFile(p.Card)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		c, err := identity.ParseCard(b)
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		switch {
		case c.Kind != identity.KindInstance:
			return fmt.Errorf("%s is a card of kind %q, not of an instance", what, c.Kind)
		case c.ID != p.Instance:
			return fmt.Errorf("%s is the card of another instance (%s)", what, c.ID)
		case SharedOperatorFingerprint(c.Fingerprint()) != SharedOperatorFingerprint(p.Fingerprint):
			return fmt.Errorf("%s does not match its fingerprint; get the instance's fingerprint from its operator by another channel", what)
		}
		p.card = &c
		pins = append(pins, c.Pin())
	}
	if err := identity.CheckPins(pins); err != nil {
		return fmt.Errorf("config: chat.instances: %w", err)
	}
	return nil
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
		return fmt.Errorf("config: chat.hub.max_rooms is %d; it must be 1 to %d, or 0 or unset for %d", h.MaxRooms, MaxHubRooms, DefaultHubRooms)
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
