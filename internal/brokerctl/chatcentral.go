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

	first, most time.Duration // backoff while down
	every       time.Duration // how often hello is asked while up
	onUp        func()        // run once, at the first proof (nil: none)

	up   atomic.Bool
	done chan struct{}
}

const chatRemoteEvery = 30 * time.Second

// Ready reports the server up and proved.
func (c *chatRemote) Ready() bool { return c.up.Load() }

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
	case h.Caller != c.instance:
		return errors.New("the chat server authenticated this instance as another one (is its card pinned there?)")
	case h.Card == nil || h.Card.Kind != identity.KindServer || !h.Card.Pin().Equal(c.server):
		return errors.New("the chat server's hello does not carry the pinned card")
	}
	return nil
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
// 5.3): "local", or the central server's URL and fingerprint.
const chatServerUsedFile = "chat-server-used"

// ChatServerUsedPath is the record of the chat server last used.
func ChatServerUsedPath(st state.State) string { return filepath.Join(st.Dir, chatServerUsedFile) }

// ChatServerName is how the record names app's chat server.
func ChatServerName(app *config.App) string {
	if !app.Chat.Central() {
		return config.ChatServerLocal
	}
	return app.Chat.Server.URL + " " + app.Chat.Server.Fingerprint
}

// ChatServerChange is the line to print when the configured chat server is
// not the one last used: history stays on the server that holds it, and
// the rooms start empty on the new one. "" when nothing changed or no
// server was used yet.
func ChatServerChange(app *config.App, st state.State) string {
	f, err := os.Open(ChatServerUsedPath(st))
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 1<<10))
	if err != nil {
		return ""
	}
	last := strings.TrimSpace(string(b))
	now := ChatServerName(app)
	if last == "" || last == now {
		return ""
	}
	return fmt.Sprintf("the chat server changed (was %s, now %s): history stays on the old server, and the rooms start empty on this one",
		describeChatServer(last), describeChatServer(now))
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
// is not the one last used.
func recordChatServer(app *config.App, st state.State, logPath string) {
	if line := ChatServerChange(app, st); line != "" && logPath != "" {
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			logging.New(f, "broker").Warn(line)
			f.Close()
		}
	}
	_ = fsutil.WriteFileAtomic(ChatServerUsedPath(st), []byte(ChatServerName(app)+"\n"), 0o600)
}
