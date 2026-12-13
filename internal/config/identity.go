package config

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"gopkg.in/yaml.v3"
)

// Chat is the `chat:` block: where the instance's chat is kept.
type Chat struct {
	Server ChatServer `yaml:"server"`
}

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
	chatKeys       = []string{"server"}
	chatServerKeys = []string{"url", "card", "fingerprint"}
	fingerprintRE  = regexp.MustCompile(`^[0-9a-f]{4}( [0-9a-f]{4}){7}$`)
)

// UnmarshalYAML refuses unknown keys.
func (c *Chat) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat", chatKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain Chat
	return n.Decode((*plain)(c))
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
	if err := checkCardText("description", a.Description, identity.MaxDescription); err != nil {
		return err
	}
	if !a.Chat.Central() {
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
	return nil
}

// checkCardText: the description goes into the identity card, which refuses
// a control or hidden character.
func checkCardText(key, s string, max int) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("config: %s is not valid UTF-8", key)
	}
	for _, r := range s {
		if unicode.IsControl(r) || ids.Hidden(r) {
			return fmt.Errorf("config: %s holds a control or hidden character (newlines included); write it on one line", key)
		}
	}
	if n := utf8.RuneCountInString(s); n > max {
		return fmt.Errorf("config: %s is %d characters, over %d", key, n, max)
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
// a regular file of at most identity.MaxCardBytes.
func readCardFile(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|hostledger.ONoFollow, 0)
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
