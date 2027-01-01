package config

import (
	"fmt"
	"net/url"
	"slices"

	"github.com/stevegeek/lever/v2/internal/chathook"
	"github.com/stevegeek/lever/v2/internal/voice"
	"gopkg.in/yaml.v3"
)

// ChatHook is one `chat.hooks` entry: a service of the operator's, on this
// host, that reads the messages of the named rooms and may put links on
// words in them (internal/chathook).
type ChatHook struct {
	Name string `yaml:"name"`
	// Socket is the Unix socket the service listens on, outside the tree.
	Socket string `yaml:"socket"`
	// Rooms are the rooms it reads: the name of a room of this instance, or
	// a room id.
	Rooms []string `yaml:"rooms"`
	// AllRooms, instead of Rooms, is every room of the chat page.
	AllRooms bool `yaml:"all_rooms"`
	// Links are the addresses its links must start with.
	Links []string `yaml:"links"`
	// Contacts lets it read a named room while the room holds a contact.
	Contacts bool `yaml:"contacts"`
}

const (
	maxChatHooks     = 4
	maxHookRooms     = 64
	maxHookLinks     = 16
	maxHookRoomChars = 200
)

var chatHookKeys = []string{"name", "socket", "rooms", "all_rooms", "links", "contacts"}

// UnmarshalYAML refuses unknown keys.
func (h *ChatHook) UnmarshalYAML(n *yaml.Node) error {
	if err := strictKeys(n, "chat.hooks[]", chatHookKeys); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	type plain ChatHook
	return n.Decode((*plain)(h))
}

func (a *App) resolveHookSockets() {
	for i := range a.Chat.Hooks {
		a.Chat.Hooks[i].Socket = resolvePath(a.Chat.Hooks[i].Socket, a.dir)
	}
}

func (a *App) validateChatHooks() error {
	hooks := a.Chat.Hooks
	if len(hooks) == 0 {
		return nil
	}
	if !a.RemoteEnabled() {
		return fmt.Errorf("config: chat.hooks needs remote.enabled: true (a hook adds to what the chat page shows)")
	}
	if len(hooks) > maxChatHooks {
		return fmt.Errorf("config: chat.hooks has %d entries; at most %d", len(hooks), maxChatHooks)
	}
	names := map[string]bool{}
	for _, h := range hooks {
		if !nameRE.MatchString(h.Name) {
			return fmt.Errorf("config: chat.hooks: name %q must match %s", h.Name, nameRE)
		}
		if names[h.Name] {
			return fmt.Errorf("config: chat.hooks: two entries are named %q", h.Name)
		}
		names[h.Name] = true
		key := "chat.hooks[" + h.Name + "]"
		if err := voice.CheckSocketPath(h.Socket); err != nil {
			return fmt.Errorf("config: %s: %w", key, err)
		}
		if h.AllRooms && len(h.Rooms) > 0 {
			return fmt.Errorf("config: %s has all_rooms: true, so leave out rooms", key)
		}
		if len(h.Rooms) == 0 && !h.AllRooms || len(h.Rooms) > maxHookRooms {
			return fmt.Errorf("config: %s.rooms must name 1 to %d rooms it may read, each by its name or its id (or set all_rooms: true)", key, maxHookRooms)
		}
		for i, r := range h.Rooms {
			if r == "" || len(r) > maxHookRoomChars || slices.Contains(h.Rooms[:i], r) {
				return fmt.Errorf("config: %s.rooms: %q is empty, too long or there twice", key, r)
			}
		}
		if len(h.Links) == 0 || len(h.Links) > maxHookLinks {
			return fmt.Errorf("config: %s.links must hold 1 to %d addresses its links may start with", key, maxHookLinks)
		}
		for _, l := range h.Links {
			if _, err := chathook.ParseLink(l); err != nil {
				return fmt.Errorf("config: %s.links: %q %w", key, l, err)
			}
		}
	}
	return nil
}

// LinkURLs is Links, read (validated at load).
func (h ChatHook) LinkURLs() []*url.URL {
	var out []*url.URL
	for _, l := range h.Links {
		if u, err := chathook.ParseLink(l); err == nil {
			out = append(out, u)
		}
	}
	return out
}
