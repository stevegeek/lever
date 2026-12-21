package brokerctl

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/daemon"
	"github.com/stevegeek/lever/internal/logging"
	"github.com/stevegeek/lever/internal/state"
)

// A hub's broker (config hub:, lever hub serve). ServeHub runs it in the
// process that runs the hub's page: the chat identity and the central chat
// server (startChat), the room book, the rooms table of the hub's operators
// and the operator socket with the hub's routes only. There is no CA, no
// broker key, no backend, no jail or admin listener, no /llm proxy, no tool
// supervisor and no usage meter.

// ErrNotHub is ServeHub's answer for a config that is not a hub.
var ErrNotHub = errors.New(`this lever.yaml is not a hub (no "hub: {}"); an instance with agents runs with lever up`)

// hubLeftovers are the state an instance with agents leaves and a hub never
// writes: a CA or broker key, agent records, a directive socket. A state
// directory that holds one was an agent instance's and is cleaned first
// (its identity may stay, so the pins of the instances stay valid).
func hubLeftovers(st state.State) []string {
	return []string{st.CAKey(), st.BrokerKey(), st.RuntimeAgents(), st.DirectiveSock()}
}

// CheckHubState refuses a hub's state directory that is a symbolic link,
// is open to another user, or holds what an agent instance leaves
// (hubLeftovers). A missing directory passes: ServeHub makes it 0700.
func CheckHubState(st state.State) error {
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
	for _, p := range hubLeftovers(st) {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("hub: %s is left from an instance with agents; a hub keeps none. Remove it (keep identity/ and instance-id.json to keep this hub's identity)", p)
		}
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
	if err := CheckHubState(st); err != nil {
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
	chat.cfg.RoomBookDir = st.RoomBook()
	b, err := broker.NewHub(broker.HubConfig{
		Chat:       chat.cfg,
		Rooms:      RoomsConfig(app),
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
	if err := daemon.WritePIDFile(st.PID()); err != nil {
		daemon.CloseListeners(ln)
		return err
	}
	defer daemon.RemovePIDFile(st.PID())
	defer os.Remove(st.OperatorSock())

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
