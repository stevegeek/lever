package host

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
)

func TestCheckChatHooks(t *testing.T) {
	if r := checkChatHooks(context.Background(), &config.App{}); r.name != "" {
		t.Fatalf("no hook: %+v", r)
	}
	dir, err := os.MkdirTemp("/tmp", "hook")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	app := &config.App{}
	app.Chat.Hooks = []config.ChatHook{{Name: "tickets", Socket: sock, Rooms: []string{"core", "ops"}, Contacts: true}}
	if r := checkChatHooks(context.Background(), app); r.ok || !strings.Contains(r.detail, "cannot be reached") || r.fix == "" {
		t.Fatalf("not running: %+v", r)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if r := checkChatHooks(context.Background(), app); !r.ok || r.detail != "tickets reads core, ops (with contacts too); its service listens" {
		t.Fatalf("running: %+v", r)
	}

	app.Chat.Hooks[0].AllRooms, app.Chat.Hooks[0].Rooms = true, nil
	if r := checkChatHooks(context.Background(), app); !strings.HasPrefix(r.detail, "tickets reads every room (with") {
		t.Fatalf("all rooms: %+v", r)
	}

	var log bytes.Buffer
	hooks := remoteHooks(app, &log)
	if len(hooks) != 1 || !hooks[0].Contacts || !hooks[0].AllRooms || hooks[0].Book.Client.Socket != sock {
		t.Fatalf("%+v", hooks)
	}
	hooks[0].Book.Report(errors.New("bad answer"), 0)
	hooks[0].Book.Report(nil, 2)
	hooks[0].Book.Report(nil, 0)
	if s := log.String(); strings.Count(s, "chat hook tickets: ") != 3 || !strings.Contains(s, "answers again") {
		t.Fatalf("%q", s)
	}
}
