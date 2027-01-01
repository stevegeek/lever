package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/identity"
)

const hookRemote = "remote:\n  enabled: true\n  base_url: \"https://demo.example.com\"\n  allowed_users: [op@example.com]\n"

const goodHook = "{name: tickets, socket: run/hook.sock, rooms: [core], links: [\"https://work.example/t/\"]}"

func TestChatHooks(t *testing.T) {
	c := serverCard(t, identity.KindServer)
	load := func(remote string, hooks ...string) (*App, error) {
		return LoadNoHostChecks(hubConfig(t, c, "", "  hooks:\n    - "+strings.Join(hooks, "\n    - ")+"\n", remote))
	}
	app, err := load(hookRemote, goodHook)
	if err != nil {
		t.Fatal(err)
	}
	h := app.Chat.Hooks[0]
	if h.Socket != filepath.Join(app.InstanceDir(), "run/hook.sock") || h.Contacts || fmt.Sprint(h.LinkURLs()) != "[https://work.example/t/]" {
		t.Fatalf("%+v", h)
	}
	app, err = load(hookRemote, strings.Replace(goodHook, "rooms: [core]", "all_rooms: true", 1))
	if err != nil || !app.Chat.Hooks[0].AllRooms {
		t.Errorf("all_rooms: %v", err)
	}
	with := func(old, now string) string { return strings.Replace(goodHook, old, now, 1) }
	for name, c := range map[string]struct{ hook, want string }{
		"an unknown key":       {with("name:", "nam:"), "nam"},
		"no name":              {with("tickets", `""`), "name"},
		"in the tree":          {with("run/hook.sock", "ws/hook.sock"), "inside the mounted tree"},
		"no socket":            {with("run/hook.sock", `""`), "socket"},
		"no room":              {with("[core]", "[]"), "rooms must name"},
		"not all, and none":    {with("rooms: [core]", "all_rooms: false"), "rooms must name"},
		"all and some":         {with("rooms: [core]", "rooms: [core], all_rooms: true"), "leave out rooms"},
		"a room twice":         {with("[core]", "[core, core]"), "twice"},
		"no link":              {with(`["https://work.example/t/"]`, "[]"), "links must hold"},
		"a link to a script":   {with("https://work.example/t/", "javascript:alert(1)//"), "links"},
		"a link with no slash": {with("https://work.example/t/", "https://work.example"), "must end in"},
		"two of a name":        {goodHook + "\n    - " + goodHook, "two entries"},
		"too many":             {strings.Repeat(goodHook+"\n    - ", maxChatHooks) + goodHook, "at most"},
	} {
		if _, err := load(hookRemote, c.hook); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
	if _, err := load("", goodHook); err == nil || !strings.Contains(err.Error(), "remote.enabled") {
		t.Errorf("without the page: %v", err)
	}
}

func TestChatHooksOnAHub(t *testing.T) {
	app, err := LoadHubAware(writeHub(t, "hub: {}\n", "", "  hooks:\n    - "+goodHook+"\n"+hubRemote))
	if err != nil || len(app.Chat.Hooks) != 1 || !filepath.IsAbs(app.Chat.Hooks[0].Socket) {
		t.Fatalf("%v", err)
	}
}
