package host

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/cli"
)

// The standalone chat server's commands are refused, each in one line that
// names the command and what replaces it, whatever the arguments.
func TestChatCommandsRemoved(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"chat"}, "lever chat was removed: " + chatServeReplacement},
		{[]string{"chat", "serve", "--config", "chat-server.yaml"}, "lever chat serve was removed: " + chatServeReplacement},
		{[]string{"chat", "serve", "--local", "--state", "/s", "--socket", "/s.sock", "--instance", "x"}, "lever chat serve was removed: run the chat server on a hub"},
		{[]string{"chat", "card", "--config", "chat-server.yaml"}, "lever chat card was removed: use lever identity show --server on the hub"},
		{[]string{"chat", "admin", "list"}, "lever chat admin list was removed: " + chatAdminReplacement},
		{[]string{"chat", "admin", "approve"}, "lever chat admin approve was removed: " + chatAdminReplacement},
		{[]string{"chat", "admin", "room", "create", "ops", "--help"}, "lever chat admin room create was removed: " + chatAdminReplacement},
	} {
		root := newRootWith(defaultFactory)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(tc.args)
		err := root.Execute()
		var ec *cli.ExitError
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		} else if !errors.As(err, &ec) || ec.Code != 2 {
			t.Errorf("%v: exit code of %v", tc.args, err)
		}
	}
	for _, c := range newRootWith(defaultFactory).Commands() {
		if c.Name() == "chat" && !c.Hidden {
			t.Fatal("lever chat is listed in the help")
		}
	}
}
