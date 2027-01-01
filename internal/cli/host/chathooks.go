package host

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/stevegeek/lever/v2/internal/chathook"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
)

func hookClient(h config.ChatHook) *chathook.Client {
	return &chathook.Client{Name: h.Name, Socket: h.Socket, Links: h.LinkURLs()}
}

// remoteHooks is chat.hooks for the proxy. What goes wrong with one is a
// line in the proxy's log.
func remoteHooks(app *config.App, log io.Writer) []remoteproxy.ChatHook {
	var mu sync.Mutex
	var out []remoteproxy.ChatHook
	for _, h := range app.Chat.Hooks {
		out = append(out, remoteproxy.ChatHook{Rooms: h.Rooms, AllRooms: h.AllRooms, Contacts: h.Contacts, Book: &chathook.Book{
			Client: hookClient(h),
			Report: func(err error, dropped int) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case err != nil:
					fmt.Fprintf(log, "chat hook %s: %v: its links are not shown until it answers\n", h.Name, err)
				case dropped > 0:
					fmt.Fprintf(log, "chat hook %s: %d links left out: each broke a rule of the contract\n", h.Name, dropped)
				default:
					fmt.Fprintf(log, "chat hook %s: answers again\n", h.Name)
				}
			},
		}})
	}
	return out
}

// checkChatHooks: each hook of chat.hooks, whether its service listens, and
// the rooms it reads. No hook, no row.
func checkChatHooks(ctx context.Context, app *config.App) checkResult {
	const name = "chat hooks"
	if len(app.Chat.Hooks) == 0 {
		return checkResult{}
	}
	ok := true
	var parts []string
	for _, h := range app.Chat.Hooks {
		reads := strings.Join(h.Rooms, ", ")
		if h.AllRooms {
			reads = "every room"
		}
		s := fmt.Sprintf("%s reads %s", h.Name, reads)
		if h.Contacts {
			s += " (with contacts too)"
		}
		if err := hookClient(h).Reach(ctx); err != nil {
			ok = false
			s += fmt.Sprintf("; its service cannot be reached: %v", err)
		} else {
			s += "; its service listens"
		}
		parts = append(parts, s)
	}
	fix := ""
	if !ok {
		fix = "start the service, and see that its socket is where chat.hooks says and belongs to this user or to root"
	}
	return checkResult{name, ok, strings.Join(parts, "; "), fix}
}
