package brokerctl

import (
	"errors"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
)

// CentralChatClient is a chat client of app's central server
// (chat.server.url) made with the instance key id, as the broker makes it:
// lever identity records reads this instance's records with it. The
// caller closes it.
func CentralChatClient(app *config.App, id *identity.Identity) (*chatclient.Client, error) {
	if !app.Chat.Central() {
		return nil, errors.New("no chat.server.url")
	}
	card, ok := app.ChatServerCard()
	if !ok {
		return nil, errors.New("the pinned chat server card is not loaded")
	}
	c, _, err := centralClient(app.Chat.Server.URL, card, id)
	return c, err
}
