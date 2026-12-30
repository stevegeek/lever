// Package chathook asks a deployment's own service what to add to chat
// messages (chat.hooks in lever.yaml): links on words of a message, with a
// line of text for each. The service listens on a Unix socket on the host. It
// can add nothing else, and what it answers is checked here before a page
// sees it. docs-site/_guides/chat-hooks.md is the contract.
package chathook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxMessages and MaxRequest bound one call.
	MaxMessages = 50
	MaxRequest  = 512 << 10
	// MaxAnswer bounds the answer's body.
	MaxAnswer = 256 << 10
	// Timeout bounds one call, the connection included.
	Timeout = 2 * time.Second

	MaxNotes = 20  // for one message
	MaxMatch = 100 // characters
	MaxTitle = 200 // characters
	MaxHref  = 2048

	MinTTL     = 10 * time.Second
	MaxTTL     = time.Hour
	DefaultTTL = 5 * time.Minute

	version  = 1
	annotate = "http://lever-hook/v1/annotate"
)

type Room struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Contacts bool   `json:"contacts"`
}

type Message struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	Kind     string `json:"kind"` // agent | user
	Instance string `json:"instance,omitempty"`
	Text     string `json:"text"`
}

// Note is a link on every whole-word occurrence of Match in message ID.
type Note struct {
	ID    string `json:"id"`
	Match string `json:"match"`
	Href  string `json:"href"`
	Title string `json:"title,omitempty"`
}

// Answer is a checked answer. Dropped counts the notes that broke a rule.
type Answer struct {
	Notes   []Note
	TTL     time.Duration
	Dropped int
}

// Client calls one hook's service.
type Client struct {
	Name, Socket string
	// Links are the addresses a note's link must start with (ParseLink).
	Links []*url.URL
}

type request struct {
	V        int       `json:"v"`
	Hook     string    `json:"hook"`
	Room     Room      `json:"room"`
	Messages []Message `json:"messages"`
}

type answer struct {
	V     int    `json:"v"`
	TTL   int64  `json:"ttl"`
	Notes []Note `json:"notes"`
}

// ErrAnswer is an answer that is not the contract's, or none in time.
// ErrSocket is a service that cannot be reached at all.
var (
	ErrAnswer = errors.New("bad answer")
	ErrSocket = errors.New("cannot be reached")
)

// Annotate asks for the notes of msgs. Its errors never quote the service's
// words or a message.
func (c *Client) Annotate(ctx context.Context, room Room, msgs []Message) (Answer, error) {
	body, err := json.Marshal(request{version, c.Name, room, msgs})
	if err != nil {
		return Answer{}, err
	}
	if len(msgs) > MaxMessages || len(body) > MaxRequest {
		return Answer{}, errors.New("too much for one call")
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, annotate, bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client().Do(req)
	if err != nil {
		return Answer{}, callErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Answer{}, fmt.Errorf("%w: HTTP %d", ErrAnswer, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	if err != nil {
		return Answer{}, callErr(err)
	}
	if len(raw) > MaxAnswer {
		return Answer{}, fmt.Errorf("%w: more than %d bytes", ErrAnswer, MaxAnswer)
	}
	var a answer
	if json.Unmarshal(raw, &a) != nil {
		return Answer{}, fmt.Errorf("%w: not the JSON of the contract", ErrAnswer)
	}
	if a.V != version {
		return Answer{}, fmt.Errorf("%w: v is %d, want %d", ErrAnswer, a.V, version)
	}
	return c.check(a, msgs), nil
}

// callErr says what went wrong in fixed words: net/http's own quote what the
// service sent, which may be a message.
func callErr(err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, ErrSocket):
		var ue *url.Error
		if errors.As(err, &ue) {
			return ue.Err
		}
		return err
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: none within %v", ErrAnswer, Timeout)
	}
	return fmt.Errorf("%w: not HTTP, or cut short", ErrAnswer)
}

// Reach reports whether something listens on the socket.
func (c *Client) Reach(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	conn, err := c.dial(ctx, "", "")
	if err != nil {
		return err
	}
	return conn.Close()
}

func (c *Client) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	if err := CheckSocket(c.Socket); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSocket, err)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: %w", ErrSocket, err)
	}
	return conn, err
}

func (c *Client) client() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                  nil, // the socket, never a proxy from the environment
			DialContext:            c.dial,
			MaxResponseHeaderBytes: 16 << 10,
			DisableKeepAlives:      true, // a kept one could be dead after a restart
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// check keeps the notes that hold to the contract.
func (c *Client) check(a answer, msgs []Message) Answer {
	out := Answer{TTL: DefaultTTL}
	if a.TTL != 0 {
		out.TTL = time.Duration(min(max(a.TTL, int64(MinTTL/time.Second)), int64(MaxTTL/time.Second))) * time.Second
	}
	text := make(map[string]string, len(msgs))
	for _, m := range msgs {
		text[m.ID] = m.Text
	}
	n := map[string]int{}
	seen := map[[2]string]bool{}
	for _, note := range a.Notes {
		href, ok := c.link(note.Href)
		t, asked := text[note.ID]
		k := [2]string{note.ID, note.Match}
		if !ok || !asked || seen[k] || n[note.ID] >= MaxNotes || !plain(note.Match, 1, MaxMatch) || !plain(note.Title, 0, MaxTitle) ||
			strings.TrimSpace(note.Match) != note.Match || !strings.Contains(t, note.Match) {
			out.Dropped++
			continue
		}
		seen[k] = true
		n[note.ID]++
		note.Href = href
		out.Notes = append(out.Notes, note)
	}
	return out
}

// plain reports text of low to high characters, all of them visible or a
// space: no line break, control or format character (such as one that turns
// the direction of the text).
func plain(s string, low, high int) bool {
	n := utf8.RuneCountInString(s)
	if n < low || n > high || !utf8.ValidString(s) {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r != ' ' && !unicode.IsGraphic(r) || r != ' ' && unicode.IsSpace(r) })
}

// ParseLink reads an entry of links: an http or https address with a path
// that ends in "/", and nothing after it.
func ParseLink(s string) (*url.URL, error) {
	u, err := parseURL(s)
	switch {
	case err != nil:
		return nil, err
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(s, "#"):
		return nil, errors.New("must have no query and no fragment")
	case !strings.HasSuffix(u.Path, "/"):
		return nil, errors.New(`must end in "/"`)
	}
	return u, nil
}

// parseURL reads an http or https address that every reader takes the same
// way: printable ASCII, with no user, backslash, dot segment, or escaped
// slash, backslash or dot in its path.
func parseURL(s string) (*url.URL, error) {
	if len(s) > MaxHref || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune("\\\"'<>`", r) }) {
		return nil, errors.New("must be plain ASCII with no space, quote or backslash")
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, errors.New("is not an address")
	}
	if u.Scheme != "https" && u.Scheme != "http" || u.Opaque != "" || u.Hostname() == "" {
		return nil, errors.New("must be an http or https address")
	}
	if u.User != nil {
		return nil, errors.New("must carry no user name")
	}
	esc := strings.ToLower(u.EscapedPath())
	for _, bad := range []string{"%2f", "%5c", "%2e", "%25", "//"} {
		if strings.Contains(esc, bad) {
			return nil, fmt.Errorf("must have no %q in its path", bad)
		}
	}
	for _, seg := range strings.Split(u.Path, "/") {
		// Some servers read "..;x" as "..".
		if seg, _, _ = strings.Cut(seg, ";"); seg == "." || seg == ".." {
			return nil, errors.New("must have no dot segment in its path")
		}
	}
	return u, nil
}

// link is s when it starts with one of the hook's Links.
func (c *Client) link(s string) (string, bool) {
	u, err := parseURL(s)
	if err != nil {
		return "", false
	}
	for _, l := range c.Links {
		if u.Scheme == l.Scheme && strings.EqualFold(u.Host, l.Host) && strings.HasPrefix(u.EscapedPath(), l.EscapedPath()) {
			return u.String(), true
		}
	}
	return "", false
}

// CheckSocket refuses a socket another user could have put there: it and its
// directory belong to this user or to root, and nobody else can write to the
// directory. A socket root made is how a service of another user is reached
// (systemd's socket units).
func CheckSocket(p string) error {
	dir := filepath.Dir(p)
	di, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("the socket's directory: %w", err)
	}
	if !di.IsDir() || di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the socket's directory %s can be written by others (mode %v)", dir, di.Mode())
	}
	if !trusted(di) {
		return fmt.Errorf("the socket's directory %s belongs to neither this user nor root", dir)
	}
	si, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("the socket: %w", err)
	}
	if si.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s is not a socket", p)
	}
	if !trusted(si) {
		return fmt.Errorf("the socket %s belongs to neither this user nor root", p)
	}
	return nil
}
