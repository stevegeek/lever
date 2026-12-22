package brokerctl

import (
	"slices"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/rooms"
)

// RoomsConfig is the host config the broker's rooms table is built from:
// the manager (by its slug, the app name), the config workers, the
// configured rooms, the central server's id, the pins of chat.instances and
// chat.hub, and the logins of remote.allowed_users with their handles, and
// remote.room_contacts. The logins count only while remote
// access is on: with it off no person signs in, so no person is in a room,
// and a configured room's people are left out.
//
// It is plain data and goes into ConfigHash, so a change to a room, a
// worker, the user list, a handle or room_contacts restarts the broker. A
// template's rooms are not here: the broker reads them from its
// TemplateSpecs at every check.
func RoomsConfig(app *config.App) rooms.Config {
	if app.IsHub() {
		return hubRoomsConfig(app)
	}
	c := rooms.Config{Manager: app.Name}
	for _, w := range app.Workers {
		c.Workers = append(c.Workers, w.Name)
	}
	remote := app.RemoteEnabled()
	for _, r := range app.Rooms {
		n := rooms.Named{Name: r.Name, Members: slices.Clone(r.Members)}
		if r.Shared != nil {
			n.Shared = &rooms.Shared{ID: r.Shared.ID}
			for _, o := range r.Shared.Operators {
				n.Shared.Operators = append(n.Shared.Operators, rooms.SharedOperator{Instance: o.Instance, Login: o.Login, Fingerprint: config.SharedOperatorFingerprint(o.Fingerprint)})
			}
		}
		if remote {
			n.People = slices.Clone(r.People)
		}
		c.Named = append(c.Named, n)
	}
	chatPins(app, &c)
	if !remote {
		return c
	}
	c.RoomContacts = slices.Clone(app.Remote.RoomContacts)
	if h, _ := app.Handles(); len(h) > 0 {
		c.Handles = h
	}
	for _, u := range app.Remote.AllowedUsers {
		switch u.EffectiveTier() {
		case config.TierOperator:
			c.Operators = append(c.Operators, u.Login)
		case config.TierContact:
			if c.Contacts == nil {
				c.Contacts = map[string][]string{}
			}
			c.Contacts[u.Login] = slices.Clone(u.Agents)
		}
	}
	return c
}

// chatPins fills the central server's id, the pins of chat.instances and
// chat.hub. The server's id is the verified card's; with no card (local
// chat, or an App not loaded from a file) there is no shared server, and no
// hub either, since a hub room is a room of that server.
func chatPins(app *config.App, c *rooms.Config) {
	card, ok := app.ChatServerCard()
	if !ok {
		return
	}
	c.SharedServer = card.ID
	for _, p := range app.Chat.Instances {
		if c.Pins == nil {
			c.Pins = map[string]string{}
		}
		c.Pins[p.Instance] = config.SharedOperatorFingerprint(p.Fingerprint)
	}
	if h := app.Chat.Hub; h != nil {
		c.Hub = &rooms.HubPin{Instance: h.Instance, Operators: slices.Clone(h.Operators), Agents: slices.Clone(h.Agents), MaxRooms: h.EffectiveMaxRooms()}
	}
}

// checkRooms builds the table once with no spawned agents, so a config
// the table refuses stops the broker at start instead of leaving it with
// no table, which would refuse every message. Where the standing rooms
// are kept on records (an instance on its local chat server: a manager,
// no hub, no central server), it builds the standing set as well, which
// refuses more (a configured room past rooms.MaxRoomParties members), for
// the same reason (t2098-w7a-review.md, S4).
func checkRooms(c rooms.Config) error {
	if _, err := rooms.New(c, nil, nil, nil); err != nil {
		return err
	}
	if c.NoManager || c.Hub != nil || c.SharedServer != "" {
		return nil
	}
	sc := rooms.StandingConfig{Self: checkRoomsSelf, Manager: c.Manager, Workers: c.Workers, Operators: c.Operators,
		Contacts: c.Contacts, RoomContacts: c.RoomContacts}
	for _, n := range c.Named {
		if n.Shared != nil {
			return nil // a shared room needs a central server: the table's
		}
		sc.Named = append(sc.Named, rooms.StandingNamed{Name: n.Name, Members: n.Members, People: n.People})
	}
	_, err := rooms.Standing(sc, nil)
	return err
}

// checkRoomsSelf stands in for this instance's id in checkRooms: the
// standing set's checks of config do not depend on it.
const checkRoomsSelf = "00000000-0000-4000-8000-000000000000"
