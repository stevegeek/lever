package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
)

// Doctor rows of the chat hub (T2083): the hub rooms an agent instance
// joined or ignored, and on a hub, its room-making through the chat
// server's admin socket.

// hubDetail is the "chat" row's words on chat.hub: the hub rooms joined, the
// rooms of the directory not joined by why, and whether the directory gives
// the hub its pinned key. "" with no chat.hub.
func hubDetail(h *broker.ChatHubStatus) string {
	if h == nil {
		return ""
	}
	s := fmt.Sprintf("; hub rooms: %d joined", h.Joined)
	if len(h.Ignored) > 0 {
		var parts []string
		for _, why := range slices.Sorted(maps.Keys(h.Ignored)) {
			if len(parts) == 10 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s %d", termsafe.Sanitize(boundedField(why)), h.Ignored[why]))
		}
		s += ", not joined: " + strings.Join(parts, ", ")
	}
	switch h.HubKey {
	case broker.HubKeyMatch:
		s += "; the hub's key matches its pin"
	case broker.HubKeyMismatch:
		s += "; the hub's key does not match its pin"
	default:
		s += "; the hub is in no room of this instance"
	}
	return s
}

// roomsAdminDetail is the "chat" row's words on the hub's room-making, as
// the broker last saw it; "" when the broker does not say.
func roomsAdminDetail(r *broker.ChatRoomsAdminStatus) string {
	switch {
	case r == nil:
		return ""
	case r.On:
		return "; rooms with other instances: on"
	}
	return "; rooms with other instances: off (" + termsafe.Sanitize(boundedField(r.Error)) + ")"
}

// adminStater reads the chat server's state over its admin socket.
type adminStater func(ctx context.Context) (chatserver.AdminState, error)

// roomsAdminState is the production adminStater: the narrow rooms client the
// broker uses, never the full admin client.
func roomsAdminState(socket string) adminStater {
	return chatserver.NewRoomsAdminClient(socket).State
}

// leakedListMax bounds the leaked room ids one row names.
const leakedListMax = 5

// checkRoomsAdmin is the hub's row (chat.server.admin_socket): the socket's
// directory is private and the caller's, the socket answers as the pinned
// server, and no room of the server that this instance made is missing
// from its room book (a leak the broker's reconcile does not know of).
func checkRoomsAdmin(app *config.App, st state.State, stateOf adminStater) checkResult {
	const name = "room admin"
	sock := app.Chat.Server.AdminSocket
	if sock == "" {
		return checkResult{name, true, "this instance makes no rooms on the chat server (chat.server.admin_socket is not set)", ""}
	}
	card, ok := app.ChatServerCard()
	if !ok {
		return checkResult{name, false, "chat.server.admin_socket is set, but no central chat server card is loaded", "check chat.server in lever.yaml"}
	}
	dir := filepath.Dir(sock)
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return checkResult{name, false, "the admin socket's directory " + dir + " does not exist", "start `lever chat serve` on this host, or fix chat.server.admin_socket"}
	case err != nil:
		return checkResult{name, false, "the admin socket's directory cannot be read: " + termsafe.Sanitize(err.Error()), "check " + dir}
	case !fi.IsDir():
		return checkResult{name, false, "the admin socket's directory " + dir + " is not a directory (a symlink?)", "name the socket in the chat server's own state directory"}
	case fi.Mode().Perm()&0o077 != 0:
		return checkResult{name, false, fmt.Sprintf("the admin socket's directory %s is %v: another user may reach the server's admin socket", dir, fi.Mode().Perm()), "chmod 700 " + dir}
	}
	if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
		return checkResult{name, false, fmt.Sprintf("the admin socket's directory %s belongs to uid %d, not to you (uid %d)", dir, owner, os.Getuid()),
			"run the chat server as the user that runs this instance"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	as, err := stateOf(ctx)
	if err != nil {
		return checkResult{name, false, "the chat server's admin socket does not answer: " + termsafe.Sanitize(boundedField(err.Error())) + "; no room can be made with other instances",
			"start `lever chat serve` on this host with the state directory chat.server.admin_socket lies in"}
	}
	if as.Server != card.ID {
		return checkResult{name, false, "the admin socket belongs to another chat server than the pinned chat.server: the broker makes no room through it",
			"name the admin socket of the pinned server in chat.server.admin_socket"}
	}
	self, err := st.ReadInstanceID()
	if err != nil {
		return warnResult(name, "the admin socket answers as the pinned server; this instance's id cannot be read, so its rooms there are not compared with its room book", "")
	}
	var made []string
	for _, r := range as.Rooms {
		if r.Hub == self {
			made = append(made, r.ID)
		}
	}
	if brokerctl.StateInsideTree(app, st) {
		return checkResult{name, true, fmt.Sprintf("the admin socket answers as the pinned server; %d %s made by this instance", len(made), plural(len(made), "room", "rooms")), ""}
	}
	book, err := broker.ReadRoomBookSharedIDs(st.RoomBook())
	if err != nil {
		return warnResult(name, "the admin socket answers as the pinned server; the room book cannot be read, so its rooms there are not compared: "+termsafe.Sanitize(err.Error()), "")
	}
	var leaked []string
	for _, id := range made {
		if !slices.Contains(book, id) {
			leaked = append(leaked, id)
		}
	}
	if len(leaked) > 0 {
		shown := leaked[:min(len(leaked), leakedListMax)]
		more := ""
		if len(leaked) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(leaked)-len(shown))
		}
		return warnResult(name, fmt.Sprintf("the chat server holds %d %s this instance made that its room book does not (%s%s): no page shows them, and each uses one of the server's rooms",
			len(leaked), plural(len(leaked), "room", "rooms"), termsafe.Sanitize(strings.Join(shown, ", ")), more),
			"delete each on the server's host: `lever chat admin room delete ROOM`")
	}
	return checkResult{name, true, fmt.Sprintf("the admin socket answers as the pinned server; %d %s made by this instance, all in its room book", len(made), plural(len(made), "room", "rooms")), ""}
}

// checkOperatorSeen reports the record of messages delivered as an
// operator's from another instance (the replay record): private and the
// caller's, or the broker counts no message as an operator's.
func checkOperatorSeen(app *config.App, st state.State) checkResult {
	const name = "operator record"
	if !app.Chat.Central() || brokerctl.StateInsideTree(app, st) {
		return checkResult{name, true, "none: chat is not on a central server", ""}
	}
	p := brokerctl.OperatorSeenPath(st)
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return checkResult{name, true, "no operator message from another instance delivered yet", ""}
	case err != nil:
		return checkResult{name, false, "cannot read " + stateRel(st, p) + ": " + termsafe.Sanitize(err.Error()) + "; no message counts as an operator's", "check " + p}
	case !fi.Mode().IsRegular():
		return checkResult{name, false, stateRel(st, p) + " is not a regular file (a symlink?); no message counts as an operator's", "move " + p + " aside; the broker writes a new one"}
	case fi.Mode().Perm()&0o077 != 0:
		return checkResult{name, false, fmt.Sprintf("%s is %v: another user may read or change it", stateRel(st, p), fi.Mode().Perm()), "chmod 600 " + p}
	}
	if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
		return checkResult{name, false, fmt.Sprintf("%s belongs to uid %d, not to you (uid %d)", stateRel(st, p), owner, os.Getuid()), "check " + p}
	}
	return checkResult{name, true, stateRel(st, p) + " (0600)", ""}
}
