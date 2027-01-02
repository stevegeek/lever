package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"gopkg.in/yaml.v3"
)

// Chat is the `chat:` block: where the instance's chat is kept, the keys of
// other instances this instance pins, and on a hub the chat server it runs.
type Chat struct {
	Server ChatServer `yaml:"server"`
	// Instances pins other instances of the central server by id and
	// fingerprint. A message of another instance counts as that instance's
	// only while the server gives the id the key with the pinned fingerprint.
	Instances []ChatInstancePin `yaml:"instances"`
	// Serve makes a hub run the central chat server for the instances it
	// lists (hub: only).
	Serve *ChatServe `yaml:"serve"`
	// Hooks are the operator's own services that add links to messages.
	Hooks []ChatHook `yaml:"hooks"`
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
	// URL, optional, is where that instance's own page is
	// (https://<host>[:<port>]): the chat page links an agent of it to its
	// chat and terminal there (checkPeerURLs).
	URL string `yaml:"url"`
	// Frames, optional, lets the chat page show that instance's watch-only
	// terminal and details in a frame from url. That instance must list this
	// one's page in its remote.hub_origins.
	Frames bool `yaml:"frames"`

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
// may be members (a name, template:<name> for every live agent spawned from
// that template, or JoinAllAgents),
// Operators the logins of the pinned instance that count as
// this instance's operator there, MaxRooms bounds the rooms joined
// (default DefaultJoinRooms), Wake gives those operators a local
// operator's wake, and ReadAll lets those agents read every message of the
// rooms shared with that instance, not only those sent to them.
type ChatJoin struct {
	Agents    []string `yaml:"agents"`
	Operators []string `yaml:"operators"`
	MaxRooms  int      `yaml:"max_rooms"`
	Wake      bool     `yaml:"wake"`
	ReadAll   bool     `yaml:"read_all"`
}

// JoinAllAgents in join.agents is every agent of the instance: the manager,
// the declared workers and every live spawned agent.
const JoinAllAgents = "*"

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
	// URL and Frames are as on ChatInstancePin.
	URL    string `yaml:"url"`
	Frames bool   `yaml:"frames"`
	// Wake, optional, is what the hub runs when a message waits for it.
	Wake *ChatWake `yaml:"wake"`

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

// Bounds of chat.instances and their joins. A join's rooms are bounded by
// the 64 live rooms a reader keeps of one owner.
const (
	MaxChatInstances = 64
	MaxJoinOperators = 32
	DefaultJoinRooms = 16
	MaxJoinRooms     = 64
)

// ChatServerQuota is an instance's quota as chat.serve.instances[].quota
// sets it; 0 is "the default". The connections of an instance are not set
// here: the client opens up to 4 and the server allows 4.
type ChatServerQuota struct {
	Posts    int `yaml:"posts"`
	BytesMiB int `yaml:"bytes_mib"`
	Rooms    int `yaml:"rooms"`
	StoreMiB int `yaml:"store_mib"`
	// The files in the instance's rooms, and the file bytes it puts in an
	// hour.
	FilesStoreMiB int `yaml:"files_store_mib"`
	FilesBytesMiB int `yaml:"files_bytes_mib"`
}

// maxQuotaValue bounds each field of a ChatServerQuota.
const maxQuotaValue = 1 << 20

// ChatServer is `chat.server`: `local` (the default, also when unset), or a
// central server named by its URL, its card file and the fingerprint the
// operator got from the server's operator by another channel. The
// fingerprint is the pin: the card file is read at load and must match it.
type ChatServer struct {
	URL         string `yaml:"url"`
	Card        string `yaml:"card"`
	Fingerprint string `yaml:"fingerprint"`
}

// ChatServerLocal is the scalar form of the default.
const ChatServerLocal = "local"

var (
	chatKeys         = []string{"server", "instances", "serve", "hooks"}
	chatServerKeys   = []string{"url", "card", "fingerprint"}
	chatInstanceKeys = []string{"instance", "fingerprint", "card", "name", "join", "url", "frames"}
	chatJoinKeys     = []string{"agents", "operators", "max_rooms", "wake", "read_all"}
	chatServeKeys    = []string{"listen", "instances"}
	chatServeInstKey = []string{"instance", "fingerprint", "card", "name", "quota", "url", "frames", "wake"}
	chatQuotaKeys    = []string{"posts", "bytes_mib", "rooms", "store_mib", "files_store_mib", "files_bytes_mib"}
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
		if n.Content[i].Value == "wake" {
			if err := strictKeys(n.Content[i+1], "chat.serve.instances[].wake", chatWakeKeys); err != nil {
				return fmt.Errorf("config: %w", err)
			}
		}
	}
	type plain ChatServeInstance
	return n.Decode((*plain)(s))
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
	if err := a.validateChatHooks(); err != nil {
		return err
	}
	if a.Chat.Serve != nil {
		if !a.IsHub() {
			return errors.New("config: chat.serve needs hub: (an instance with agents never listens for chat)")
		}
		return a.validateChatServe()
	}
	if !a.Chat.Central() {
		if len(a.Chat.Instances) > 0 {
			return errors.New("config: chat.instances needs a central chat.server")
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
	return a.validateChatInstances()
}

// validateChatInstances checks chat.instances.
func (a *App) validateChatInstances() error {
	if len(a.Chat.Instances) > MaxChatInstances {
		return fmt.Errorf("config: chat.instances lists %d instances; at most %d", len(a.Chat.Instances), MaxChatInstances)
	}
	pins := map[string]string{}
	for _, p := range a.Chat.Instances {
		fp := PinFingerprint(p.Fingerprint)
		switch {
		case !ids.ValidInstance(p.Instance):
			return fmt.Errorf("config: chat.instances: %q is not an instance id (lever identity show prints it)", p.Instance)
		case fp == "":
			return fmt.Errorf("config: chat.instances: instance %s has no fingerprint (eight groups of four hex digits, from lever identity show on that instance)", p.Instance)
		case pins[p.Instance] != "":
			return fmt.Errorf("config: chat.instances lists instance %s twice", p.Instance)
		}
		pins[p.Instance] = fp
	}
	if err := checkPinNames("chat.instances", a.Chat.Instances, func(p ChatInstancePin) string { return p.Name }); err != nil {
		return err
	}
	if err := checkPinDigits("chat.instances", a.Chat.Instances, func(p ChatInstancePin) string { return p.Instance }); err != nil {
		return err
	}
	for _, p := range a.Chat.Instances {
		if err := a.validateJoin(p); err != nil {
			return err
		}
	}
	return a.checkPeerURLs("chat.instances", a.PinnedInstances())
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

// pinDigitsRE is the form that names an instance with no name: the first 16
// hex digits of its id.
var pinDigitsRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// checkPinNames refuses a local label that is not a name (nameRE), that two
// entries share, or that reads as the digits of an instance id (which may be
// another pin's).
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
		if pinDigitsRE.MatchString(n) {
			return fmt.Errorf("config: %s: name %q is 16 hex digits, the form that names an instance by its id; choose another name", key, n)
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
	case len(j.Operators) > MaxJoinOperators:
		return fmt.Errorf("%s lists %d operators; at most %d", what, len(j.Operators), MaxJoinOperators)
	}
	for i, ag := range j.Agents {
		if slices.Contains(j.Agents[:i], ag) {
			return fmt.Errorf("%s.agents lists %q twice", what, ag)
		}
		if name, ok := templateRef(ag); ok {
			t, found := a.TemplateByName(name)
			switch {
			case !found:
				return fmt.Errorf("%s.agents lists %q, which names no declared template", what, ag)
			case t.IsCommand() || t.Messaging == MessagingNone:
				return fmt.Errorf("%s.agents lists %q, whose instances are in no room (kind: command or messaging: none)", what, ag)
			}
			continue
		}
		if ag != JoinAllAgents && !a.knownAgent(ag) {
			return fmt.Errorf("%s.agents lists %q, which is not a declared worker or the manager (%s); name a template's agents as template:<name>, every agent as \"*\"", what, ag, a.Name)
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
	}
	if err := checkServeListen(s.Listen); err != nil {
		return err
	}
	if s.Listen == a.RemoteListenAddr() {
		return fmt.Errorf("config: chat.serve.listen %s is the hub page's own address (remote.bind, remote.port): give the chat server another port", s.Listen)
	}
	if len(s.Instances) == 0 {
		return fmt.Errorf("config: chat.serve.instances lists no instance: the server serves only the instances listed there; list at least 1 (at most %d), or drop chat.serve", MaxChatInstances)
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
		if in.Wake != nil {
			if err := in.Wake.check(); err != nil {
				return fmt.Errorf("%s: %w", what, err)
			}
		}
		if q := in.Quota; q != nil {
			for _, v := range []int{q.Posts, q.BytesMiB, q.Rooms, q.StoreMiB, q.FilesStoreMiB, q.FilesBytesMiB} {
				if v < 0 || v > maxQuotaValue {
					return fmt.Errorf("%s: a quota is at most %d (0 or left out: the default)", what, maxQuotaValue)
				}
			}
		}
	}
	if err := checkPinDigits("chat.serve.instances", s.Instances, func(in ChatServeInstance) string { return in.Instance }); err != nil {
		return err
	}
	if err := checkPinNames("chat.serve.instances", s.Instances, func(in ChatServeInstance) string { return in.Name }); err != nil {
		return err
	}
	return a.checkPeerURLs("chat.serve.instances", a.PinnedInstances())
}

// PinnedInstance is one instance this one pins (chat.instances, or
// chat.serve.instances on a hub that serves): its id, this instance's label
// for it, and the address of its own page ("" when none is configured).
type PinnedInstance struct {
	Instance, Name, URL string
	// Frames: its watch-only pages may be framed here.
	Frames bool
}

// PinnedInstances lists the pinned instances in config order.
func (a *App) PinnedInstances() []PinnedInstance {
	var out []PinnedInstance
	if a.Chat.Serve != nil {
		for _, in := range a.Chat.Serve.Instances {
			out = append(out, PinnedInstance{Instance: in.Instance, Name: in.Name, URL: in.URL, Frames: in.Frames})
		}
		return out
	}
	for _, p := range a.Chat.Instances {
		out = append(out, PinnedInstance{Instance: p.Instance, Name: p.Name, URL: p.URL, Frames: p.Frames})
	}
	return out
}

// checkPeerURLs checks the url of each pinned instance: an https origin
// (a host name of letters, digits, '-' and '.', an optional port; no IP v6
// literal, path, query, fragment or user), written exactly so, used by one
// entry only, not this instance's own remote.base_url, and only with
// remote.enabled (the chat page is where it shows).
func (a *App) checkPeerURLs(key string, pins []PinnedInstance) error {
	seen := map[string]string{}
	own := ""
	if u, err := url.Parse(a.Remote.BaseURL); err == nil && u.Host != "" {
		own = strings.ToLower(u.Scheme + "://" + u.Host)
	}
	frames := 0
	for _, p := range pins {
		if p.Frames {
			if frames++; frames > MaxFramedInstances {
				return fmt.Errorf("config: %s: more than %d instances have frames: true", key, MaxFramedInstances)
			}
		}
		if p.URL == "" {
			if p.Frames {
				return fmt.Errorf("config: %s: instance %s: frames needs url, the address of that instance's page", key, p.Instance)
			}
			continue
		}
		what := fmt.Sprintf("config: %s: instance %s: url %q", key, p.Instance, p.URL)
		if !a.Remote.Enabled {
			return fmt.Errorf("%s needs remote.enabled: the address is shown on the chat page only", what)
		}
		if !PeerOrigin(p.URL) {
			return fmt.Errorf("%s must be https://<host>[:<port>] exactly: a host name (no IP v6 literal), no path (not even a final /), query, fragment or user", what)
		}
		low := strings.ToLower(p.URL)
		if low == own {
			return fmt.Errorf("%s is this instance's own remote.base_url; give the address of that instance's page", what)
		}
		if other, dup := seen[low]; dup {
			return fmt.Errorf("%s is also the url of instance %s; each instance has its own page", what, other)
		}
		seen[low] = p.Instance
	}
	return nil
}

// MaxFramedInstances bounds the pins with frames, and MaxHubOrigins
// remote.hub_origins and remote.chat_origins: each is written into a page's policy.
const (
	MaxFramedInstances = 16
	MaxHubOrigins      = 4
)

// checkHubOrigins checks remote.hub_origins and remote.chat_origins: each
// an https origin as a pin's url is, once, and not this instance's own page.
func (a *App) checkHubOrigins() error {
	if a.Remote.HubTyping && len(a.Remote.HubOrigins) == 0 {
		return fmt.Errorf("config: remote.hub_typing needs remote.hub_origins: the pages that may type in this instance's terminals")
	}
	if a.Remote.ChatWriting && len(a.Remote.ChatOrigins) == 0 {
		return fmt.Errorf("config: remote.chat_writing needs remote.chat_origins: the pages the chat may be written in from")
	}
	if err := a.checkFramingOrigins("remote.hub_origins", a.Remote.HubOrigins); err != nil {
		return err
	}
	return a.checkFramingOrigins("remote.chat_origins", a.Remote.ChatOrigins)
}

func (a *App) checkFramingOrigins(key string, origins []string) error {
	if n := len(origins); n > MaxHubOrigins {
		return fmt.Errorf("config: %s lists %d origins; at most %d", key, n, MaxHubOrigins)
	}
	own := ""
	if u, err := url.Parse(a.Remote.BaseURL); err == nil {
		own = strings.ToLower(u.Scheme + "://" + u.Host)
	}
	seen := map[string]bool{}
	for _, o := range origins {
		low := strings.ToLower(o)
		switch {
		case !PeerOrigin(o):
			return fmt.Errorf("config: %s: %q must be https://<host>[:<port>] exactly: a host name (no wildcard, no IP v6 literal), no path (not even a final /)", key, o)
		case low == own:
			return fmt.Errorf("config: %s: %q is this instance's own remote.base_url; list the other page's", key, o)
		case seen[low]:
			return fmt.Errorf("config: %s lists %q twice", key, o)
		}
		seen[low] = true
	}
	return nil
}

// PeerOrigin reports whether s is an https origin as a pinned instance's
// url must be: "https://" and a host of letters, digits, '-' and '.', with
// an optional port of 1 to 65535, and nothing else.
func PeerOrigin(s string) bool {
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok || rest == "" || len(rest) > 255 {
		return false
	}
	host, port, hasPort := strings.Cut(rest, ":")
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, c := range []byte(host) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.':
		default:
			return false
		}
	}
	if !hasPort {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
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
		case PinFingerprint(c.Fingerprint()) != PinFingerprint(p.Fingerprint):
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
