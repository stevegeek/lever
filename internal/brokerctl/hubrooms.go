package brokerctl

import (
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/rooms"
)

// hubRoomsConfig is RoomsConfig for a hub (config hub:): no manager, no
// workers, no configured rooms, no contacts; the operators of
// remote.allowed_users with their handles, the central server's id and the
// pins of chat.instances.
func hubRoomsConfig(app *config.App) rooms.Config {
	c := rooms.Config{NoManager: true}
	chatPins(app, &c)
	if h, _ := app.Handles(); len(h) > 0 {
		c.Handles = h
	}
	c.Operators = app.Remote.LoginsWithTier(config.TierOperator)
	return c
}

// hubPins are the instances chat.instances pins, on a hub: the only ones
// its rooms-admin adapter puts in a room. nil for an instance that is not
// a hub (no such limit).
func hubPins(app *config.App) map[string]bool {
	if !app.IsHub() {
		return nil
	}
	pins := map[string]bool{}
	for _, p := range app.Chat.Instances {
		pins[p.Instance] = true
	}
	return pins
}
