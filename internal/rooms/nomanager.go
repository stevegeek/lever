package rooms

import "errors"

// checkNoManager is New's check of a hub's config (Config.NoManager): no
// manager, no agents, no configured rooms, no contacts and no chat.hub. Only
// a hub may leave the manager empty.
func checkNoManager(c Config) error {
	switch {
	case c.Manager != "":
		return errors.New("rooms: a table with no manager (a hub) names one")
	case len(c.Workers) > 0, len(c.Contacts) > 0, len(c.RoomContacts) > 0, len(c.Named) > 0, c.Hub != nil:
		return errors.New("rooms: a table with no manager (a hub) has no workers, contacts, configured rooms or chat.hub")
	}
	return nil
}
