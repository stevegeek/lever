package brokerctl

import (
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/rooms"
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
