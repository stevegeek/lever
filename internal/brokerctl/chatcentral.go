package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/state"
)

// A central chat server (plan 1.6): started by its operator, on another
// host, never by the broker. The broker holds one TLS client of it, which
// presents the instance's certificate and accepts only the server key
// pinned in lever.yaml. Chat is up while the server answers hello naming
// this instance as the caller and carrying the pinned card; the broker asks
// again every chatRemoteEvery, and every chat call fails closed while it is
// down. There is no fallback to a local server, ever.

// centralClient is the TLS client of the central server at url whose card
// lever.yaml pins. A pin that is not unique, or that carries this
// instance's own UUID or key, is refused: chat is then off.
func centralClient(url string, card identity.Card, id *identity.Identity) (*chatclient.Client, identity.Pin, error) {
	pin := card.Pin()
	if card.Kind != identity.KindServer {
		return nil, identity.Pin{}, errors.New("the pinned chat server card is not a server's card")
	}
	if err := identity.CheckPins([]identity.Pin{pin}); err != nil {
		return nil, identity.Pin{}, err
	}
	if err := id.CheckNotSelf(pin); err != nil {
		return nil, identity.Pin{}, err
	}
	c, err := chatclient.NewCentral(url, pin, id)
	if err != nil {
		return nil, identity.Pin{}, err
	}
	return c, pin, nil
}

// chatRemote watches one central chat server.
type chatRemote struct {
	client   *chatclient.Client
	instance string
	server   identity.Pin
	logPath  string
	// card is this instance's own identity card, sent to a server that does
	// not serve it yet (nil: never).
	card []byte

	first, most time.Duration // backoff while down
	every       time.Duration // how often hello is asked while up
	onUp        func()        // run once, at the first proof (nil: none)

	up   atomic.Bool
	why  atomic.Pointer[string] // why the server is not up: the last failure
	done chan struct{}
}

const chatRemoteEvery = 30 * time.Second

// Ready reports the server up and proved.
func (c *chatRemote) Ready() bool { return c.up.Load() }

// Why is the last reason the server was not proved, "" while it is up.
func (c *chatRemote) Why() string {
	if c.up.Load() {
		return ""
	}
	if w := c.why.Load(); w != nil {
		return *w
	}
	return ""
}

// run proves the server, again every c.every while it answers and with
// backoff while it does not, until ctx ends.
func (c *chatRemote) run(ctx context.Context) {
	defer close(c.done)
	defer c.client.Close()
	wait := c.first
	was := ""
	for ctx.Err() == nil {
		err := c.prove(ctx)
		if ctx.Err() != nil {
			return
		}
		next := c.every
		if err == nil {
			c.up.Store(true)
			c.why.Store(nil)
			if c.onUp != nil {
				c.onUp()
				c.onUp = nil
			}
			if was != "up" {
				c.log("the central chat server is up")
			}
			was, wait = "up", c.first
		} else {
			c.up.Store(false)
			why := boundedReason(err)
			c.why.Store(&why)
			if was != why {
				c.log("the central chat server is down; chat and agent messages are off until it answers: " + why)
			}
			was, next = why, wait
			wait = min(wait*2, c.most)
		}
		select {
		case <-ctx.Done():
		case <-time.After(next):
		}
	}
	c.up.Store(false)
}

// prove asks hello once: the server must name this instance as the caller
// and carry the pinned card (the TLS handshake already proved its key).
func (c *chatRemote) prove(ctx context.Context) error {
	hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	h, err := c.client.Hello(hctx)
	switch {
	case err != nil:
		return err
	case h.State == "pending" || h.State == "refused" || h.State == "revoked":
		return c.notServed(hctx, h)
	case h.Caller != c.instance:
		return errors.New("the chat server authenticated this instance as another one (is its card pinned there?)")
	case h.Card == nil || h.Card.Kind != identity.KindServer || !h.Card.Pin().Equal(c.server):
		return errors.New("the chat server's hello does not carry the pinned card")
	}
	return nil
}

// notServed is a server that does not serve this instance (yet): it sends
// its card, once for each look, so the operator sees the request, and says
// what the operator has to do. The server's own card is checked first, so a
// card is never sent to a server that is not the pinned one.
func (c *chatRemote) notServed(ctx context.Context, h chatclient.Hello) error {
	if h.Card == nil || h.Card.Kind != identity.KindServer || !h.Card.Pin().Equal(c.server) {
		return errors.New("the chat server's hello does not carry the pinned card")
	}
	switch h.State {
	case "refused":
		return errors.New("the chat server's operator refused this instance; ask them to forget it, then restart the broker")
	case "revoked":
		return errors.New("the chat server's operator revoked this instance; ask them to approve it again")
	}
	if c.card == nil {
		return errors.New("the chat server does not serve this instance yet")
	}
	ans, err := c.client.Connect(ctx, c.card)
	if err != nil {
		return err
	}
	return fmt.Errorf("waiting for the chat server's operator to approve this instance (fingerprint to compare: %s)", ans.Fingerprint)
}

func (c *chatRemote) log(msg string) {
	if c.logPath == "" {
		return
	}
	f, err := os.OpenFile(c.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	logging.New(f, "broker").Info(msg)
}

// chatServerUsedFile records which chat server the broker last used (plan
// 5.3), one line each: its name ("local", or the central server's URL and
// fingerprint), then the server used before it and when it changed
// (RFC 3339), when it ever changed.
const chatServerUsedFile = "chat-server-used"

// ChatServerUsedPath is the record of the chat server last used.
func ChatServerUsedPath(st state.State) string { return filepath.Join(st.Dir, chatServerUsedFile) }

// operatorSeenFile records the ids of messages delivered as an operator's
// from another instance, against a replay after a restart (the broker's
// OperatorSeenPath). It lies in the state directory, which startChat
// requires outside the tree and so outside every jail mount.
const operatorSeenFile = "chat-operator-seen.json"

// OperatorSeenPath is the record of operator messages delivered.
func OperatorSeenPath(st state.State) string { return filepath.Join(st.Dir, operatorSeenFile) }

// ChatServerName is how the record names app's chat server.
func ChatServerName(app *config.App) string {
	if !app.Chat.Central() {
		return config.ChatServerLocal
	}
	return app.Chat.Server.URL + " " + app.Chat.Server.Fingerprint
}

// chatServerRecord is the record read back.
type chatServerRecord struct {
	current, previous string
	changed           time.Time
}

func readChatServerRecord(st state.State) chatServerRecord {
	f, err := os.Open(ChatServerUsedPath(st))
	if err != nil {
		return chatServerRecord{}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2<<10))
	if err != nil {
		return chatServerRecord{}
	}
	lines := strings.Split(string(b), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	r := chatServerRecord{current: strings.TrimSpace(lines[0]), previous: strings.TrimSpace(lines[1])}
	if r.previous != "" {
		if r.changed, err = time.Parse(time.RFC3339, strings.TrimSpace(lines[2])); err != nil {
			r.previous = ""
		}
	}
	return r
}

// chatServerChangeShown is how long doctor shows a change of chat server.
const chatServerChangeShown = 7 * 24 * time.Hour

// ChatServerChange is the line to print when the configured chat server is
// not the one last used: history stays on the server that holds it, and
// the rooms start empty on the new one. "" when nothing changed or no
// server was used yet.
func ChatServerChange(app *config.App, st state.State) string {
	last := readChatServerRecord(st).current
	now := ChatServerName(app)
	if last == "" || last == now {
		return ""
	}
	return fmt.Sprintf("the chat server changed (was %s, now %s): history stays on the old server, and the rooms start empty on this one",
		describeChatServer(last), describeChatServer(now))
}

// ChatServerRecentChange is the line doctor shows for chatServerChangeShown
// after the broker moved to the configured chat server from another; ""
// when it did not, or longer ago.
func ChatServerRecentChange(app *config.App, st state.State, now time.Time) string {
	r := readChatServerRecord(st)
	if r.previous == "" || r.current != ChatServerName(app) || now.Sub(r.changed) >= chatServerChangeShown || r.changed.After(now) {
		return ""
	}
	return fmt.Sprintf("the chat server changed on %s (was %s, now %s): history stays on the old server",
		r.changed.UTC().Format("2006-01-02 15:04 UTC"), describeChatServer(r.previous), describeChatServer(r.current))
}

// describeChatServer is a record's name in words: the local server, or the
// central server's URL (its fingerprint is in lever.yaml).
func describeChatServer(name string) string {
	if name == config.ChatServerLocal {
		return "the local chat server"
	}
	url, _, _ := strings.Cut(name, " ")
	if len(url) > 200 {
		url = url[:200] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, url)
}

// recordChatServer writes the record, and logs the change when the server
// is not the one last used. A server used again leaves the record as it
// is, so the change it holds keeps its time.
func recordChatServer(app *config.App, st state.State, logPath string) {
	r := readChatServerRecord(st)
	name := ChatServerName(app)
	if r.current == name {
		return
	}
	if line := ChatServerChange(app, st); line != "" && logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			logging.New(f, "broker").Warn(line)
			f.Close()
		}
	}
	body := name + "\n"
	if r.current != "" {
		body += r.current + "\n" + time.Now().UTC().Format(time.RFC3339) + "\n"
	}
	_ = fsutil.WriteFileAtomic(ChatServerUsedPath(st), []byte(body), 0o600)
}
