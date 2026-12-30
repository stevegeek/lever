package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/daemon"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/state"
)

// A hub's broker (config hub:, lever hub serve). ServeHub runs it in the
// process that runs the hub's page: the chat identity and the central chat
// server (startChat), the room records, the rooms table of the hub's operators
// and the operator socket with the hub's routes only. There is no CA, no
// broker key, no backend, no jail or admin listener, no /llm proxy, no tool
// supervisor and no usage meter.

// ErrNotHub is ServeHub's answer for a config that is not a hub.
var ErrNotHub = errors.New(`this lever.yaml is not a hub (no "hub: {}"); an instance with agents runs with lever up`)

// hubStateEntries are the names a hub writes in its state directory, and
// the only ones CheckHubState lets it hold: its identity (identity/,
// instance-id.json, the chat server key in identity/server/), grants,
// audit, logs, pid files, operator socket, lifecycle lock, chat records
// and, with chat.serve only (servesChat), the chat server's directory,
// socket and socket lock, and with remote.push only (pushOn), the push key
// and subscriptions (push/). Anything else (a CA or broker key,
// agent records, an old instance's ledgers or chat store, a file
// a later version writes) is refused until it is removed, or listed here. An
// allowlist, as the config's keys are.
func hubStateEntries(st state.State, servesChat, pushOn bool) []string {
	entries := []string{
		identity.DirName, st.InstanceIDFile(), st.RemoteGrantsFile(), st.RemoteAudit(),
		st.Log(), st.PID(), st.RemotePID(), st.OperatorSock(), st.ConversationLock(),
		OperatorSeenPath(st), ChatServerUsedPath(st),
	}
	if pushOn {
		entries = append(entries, st.PushDir())
	}
	if servesChat {
		// The chat server's directory (its store, status and log), socket
		// and socket lock, and the records of the rooms made on the hub's
		// page.
		return append(entries, st.ChatDir(), st.ChatSock(), st.ChatSock()+".lock", st.ChatRecords())
	}
	// A hub on another's server keeps the records of the rooms made on its
	// page; it has no chat server of its own.
	return append(entries, st.ChatRecords())
}

// CheckHubState refuses a hub's state directory that is a symbolic link,
// is not uid's, is open to another user, or holds an entry the hub does not
// write (hubStateEntries; servesChat is config.App.ServesChat, pushOn
// config.App.PushOn) or a symbolic link. A missing directory passes: ServeHub makes it 0700.
func CheckHubState(st state.State, servesChat, pushOn bool, uid int) error {
	fi, err := os.Lstat(st.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("hub: the state directory %s is a symbolic link; name the directory itself", st.Dir)
	case !fi.IsDir():
		return fmt.Errorf("hub: the state directory %s is not a directory", st.Dir)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("hub: the state directory %s is open to other users (%#o); chmod 700 it", st.Dir, fi.Mode().Perm())
	}
	if sys, ok := fi.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != uid {
		return fmt.Errorf("hub: the state directory %s does not belong to the hub's user (uid %d); run the hub as the user that owns it", st.Dir, uid)
	}
	allow := map[string]bool{}
	for _, p := range hubStateEntries(st, servesChat, pushOn) {
		allow[filepath.Base(p)] = true
	}
	entries, err := os.ReadDir(st.Dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p := filepath.Join(st.Dir, e.Name())
		if !allow[e.Name()] && p == st.RoomBook() {
			return fmt.Errorf("hub: %s is the room book of an earlier 2.0 pre-release, which this version does not read (rooms made on the page are room records now): "+
				"move it out of the state directory, which holds nothing else on a hub, and run again", p)
		}
		if !allow[e.Name()] {
			return fmt.Errorf("hub: %s is not something a hub keeps (an instance's state, or a stray file); a hub's state directory holds only %s. "+
				"Remove it (keep identity/ and instance-id.json to keep this hub's identity)", p, strings.Join(slices.Sorted(maps.Keys(allow)), ", "))
		}
		if e.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("hub: %s is a symbolic link; a hub writes none", p)
		}
	}
	return nil
}

// checkHubSocket is CheckHubState with the operator socket bound: the
// directory is still private and the hub's, and the socket is 0600.
func checkHubSocket(st state.State, servesChat, pushOn bool) error {
	if err := CheckHubState(st, servesChat, pushOn, os.Geteuid()); err != nil {
		return err
	}
	fi, err := os.Lstat(st.OperatorSock())
	if err != nil {
		return fmt.Errorf("hub: operator socket: %w", err)
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		return fmt.Errorf("hub: the operator socket %s is %v, not a 0600 socket", st.OperatorSock(), fi.Mode())
	}
	return nil
}

// ServeHub runs a hub's broker until ctx ends or proxy returns, and proxy
// (the hub's page, on its loopback listener) beside it once the operator
// socket is bound. Either ending first ends the other; the first error is
// returned. Chat off is an error naming why: a hub serves nothing without
// it. The caller holds the lifecycle lock for the whole run, so no second
// hub unlinks this one's socket.
func ServeHub(ctx context.Context, app *config.App, st state.State, version string, proxy func(context.Context) error) error {
	if !app.IsHub() {
		return ErrNotHub
	}
	if err := CheckHubState(st, app.ServesChat(), app.PushOn(), os.Geteuid()); err != nil {
		return err
	}
	if err := CheckChatState(app, st); err != nil {
		return err
	}
	instanceID, err := st.EnsureInstanceID()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(st.Log(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	chat := startChat(ctx, app, st, ServeEnv{})
	defer chat.stop()
	if chat.off != "" {
		return fmt.Errorf("hub: chat is off: %s; a hub serves nothing without it", chat.off)
	}
	b, err := broker.NewHub(broker.HubConfig{
		Chat:       chat.cfg,
		Rooms:      RoomsConfig(app),
		Files:      stagedFiles(app, st),
		Log:        logging.New(logf, "broker"),
		Version:    version,
		InstanceID: instanceID,
	})
	if err != nil {
		return err
	}
	ln, err := bindSocket(st.OperatorSock())
	if err != nil {
		return fmt.Errorf("hub: operator socket: %w", err)
	}
	// What keeps another user off the socket between its bind and its
	// chmod, and after, is the private state directory: check both again
	// now that the socket is there. (broker.ServeHub also checks each
	// peer's user.)
	if err := checkHubSocket(st, app.ServesChat(), app.PushOn()); err != nil {
		daemon.CloseListeners(ln)
		return err
	}
	if err := daemon.WritePIDFile(st.PID()); err != nil {
		daemon.CloseListeners(ln)
		return err
	}
	defer daemon.RemovePIDFile(st.PID())
	defer os.Remove(st.OperatorSock())

	if chat.child != nil {
		if w := newWaker(app, st, chat.child.client.Status, logging.New(logf, "broker")); w != nil {
			wctx, stopWaker := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); w.run(wctx) }()
			defer func() { stopWaker(); <-done }()
		}
	}
	brokerDone, proxyDone := make(chan error, 1), make(chan error, 1)
	go func() { brokerDone <- b.ServeHub(ctx, ln) }()
	go func() { proxyDone <- proxy(ctx) }()
	var first error
	select {
	case first = <-brokerDone:
		if first == nil && ctx.Err() == nil {
			first = errors.New("hub: the broker stopped")
		}
		cancel()
		_ = <-proxyDone
	case first = <-proxyDone:
		if first == nil && ctx.Err() == nil {
			first = errors.New("hub: the page's listener stopped")
		}
		cancel()
		_ = <-brokerDone
	}
	return first
}
