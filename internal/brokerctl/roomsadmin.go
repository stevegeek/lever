package brokerctl

import (
	"context"
	"errors"
	"fmt"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatserver"
)

// The hub's room-making (chat.server.admin_socket): the broker's
// broker.RoomsAdmin over the server's narrow admin client. Any process that
// reaches the socket is the server's full admin, and the socket's path is
// only a file name: before every call the adapter asks the socket's state
// and refuses unless the server there is the pinned chat.server. A room made
// on another server would be hidden by the rooms table (its id's owner is
// not the pinned server) and leak.
//
// The socket would let the hub act on any room of the server, so the
// adapter narrows each call to what this hub made and pins:
//   - Member, Leave and Delete act only on a room the server's state lists
//     with Hub set to this instance (the hub member Open names). Another
//     room, one made by another hub or with lever chat admin among them,
//     is not found, so a damaged or copied room book cannot reach it.
//   - On a hub (pins non-nil), Open and Member put in a room only this
//     instance and the instances chat.instances pins: the operator's config
//     is the list of instances the hub's page can reach. Leave may take any
//     member out of the hub's own room.
//
// Otherwise the hub's user is the server's admin (approve, revoke, delete)
// by the socket's permissions alone; only this adapter is linked to it.

// roomsAdminClient is the part of chatserver.RoomsAdminClient the adapter
// calls; a test gives a fake.
type roomsAdminClient interface {
	Open(ctx context.Context, name, hub string, members []chatserver.SharedMember) (chatserver.SharedRoom, error)
	Member(ctx context.Context, room, instance string, agents []string) error
	Leave(ctx context.Context, room, instance string) error
	Delete(ctx context.Context, room string) error
	State(ctx context.Context) (chatserver.AdminState, error)
}

// roomsAdmin is broker.RoomsAdmin for the server whose id is server, as
// instance self (the hub member of every room it opens).
type roomsAdmin struct {
	c      roomsAdminClient
	server string
	self   string
	// pins, when not nil, are the only instances but self a room may hold.
	pins map[string]bool
}

// errOtherServer is the refusal when the admin socket answers as a server
// other than the pinned one.
var errOtherServer = errors.New("the admin socket belongs to another chat server than the pinned chat.server")

// errNotPinned is the refusal of a member that chat.instances does not pin.
var errNotPinned = errors.New("the instance is not pinned in chat.instances, so this hub does not put it in a room")

// newRoomsAdmin is the adapter over the admin socket at socket, for the
// pinned server's id and this instance's id; pins (nil for an instance
// that is not a hub) are the only other instances a room may hold.
func newRoomsAdmin(socket, server, self string, pins map[string]bool) *roomsAdmin {
	return &roomsAdmin{c: chatserver.NewRoomsAdminClient(socket), server: server, self: self, pins: pins}
}

// member refuses an instance a hub does not pin.
func (a *roomsAdmin) member(instance string) error {
	if a.pins != nil && instance != a.self && !a.pins[instance] {
		return fmt.Errorf("%w: %s", errNotPinned, instance)
	}
	return nil
}

// ownRoom asks the pinned server's state and refuses a room it does not
// list as this instance's (Hub).
func (a *roomsAdmin) ownRoom(ctx context.Context, room string) error {
	st, err := a.pinned(ctx)
	if err != nil {
		return err
	}
	for _, r := range st.Rooms {
		if r.ID == room {
			if r.Hub != a.self || a.self == "" {
				break
			}
			return nil
		}
	}
	return fmt.Errorf("%w: room %s is not one this instance made on the server", broker.ErrRoomsAdminNotFound, room)
}

// pinned asks the socket's state and refuses a server that is not the pinned
// one, or an empty pin.
func (a *roomsAdmin) pinned(ctx context.Context) (chatserver.AdminState, error) {
	if a.server == "" {
		return chatserver.AdminState{}, errOtherServer
	}
	st, err := a.c.State(ctx)
	if err != nil {
		return chatserver.AdminState{}, err
	}
	if st.Server != a.server {
		return chatserver.AdminState{}, errOtherServer
	}
	return st, nil
}

// notFound maps the server's 404 to the broker's word for it.
func notFound(err error) error {
	if errors.Is(err, chatserver.ErrAdminNotFound) {
		return fmt.Errorf("%w: %v", broker.ErrRoomsAdminNotFound, err)
	}
	return err
}

func (a *roomsAdmin) Open(ctx context.Context, name string, members []broker.RoomsAdminMember) (string, error) {
	if _, err := a.pinned(ctx); err != nil {
		return "", err
	}
	ms := make([]chatserver.SharedMember, 0, len(members))
	for _, m := range members {
		if err := a.member(m.Instance); err != nil {
			return "", err
		}
		agents := append([]string{}, m.Agents...)
		ms = append(ms, chatserver.SharedMember{Instance: m.Instance, Agents: agents})
	}
	room, err := a.c.Open(ctx, name, a.self, ms)
	if err != nil {
		return "", notFound(err)
	}
	return room.ID, nil
}

func (a *roomsAdmin) Member(ctx context.Context, room string, m broker.RoomsAdminMember) error {
	if err := a.member(m.Instance); err != nil {
		return err
	}
	if err := a.ownRoom(ctx, room); err != nil {
		return err
	}
	return notFound(a.c.Member(ctx, room, m.Instance, append([]string{}, m.Agents...)))
}

func (a *roomsAdmin) Leave(ctx context.Context, room, instance string) error {
	if err := a.ownRoom(ctx, room); err != nil {
		return err
	}
	return notFound(a.c.Leave(ctx, room, instance))
}

func (a *roomsAdmin) Delete(ctx context.Context, room string) error {
	if err := a.ownRoom(ctx, room); err != nil {
		return err
	}
	return notFound(a.c.Delete(ctx, room))
}

// Instances is the instances the pinned server serves, from its state.
func (a *roomsAdmin) Instances(ctx context.Context) ([]broker.RoomsAdminInstance, error) {
	st, err := a.pinned(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]broker.RoomsAdminInstance, 0, len(st.Members))
	for _, m := range st.Members {
		out = append(out, broker.RoomsAdminInstance{ID: m.ID, Name: m.Name, Fingerprint: m.Fingerprint})
	}
	return out, nil
}
