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
		args  []string
		path  int // how many of args name the command
		reply string
	}{
		{[]string{"chat"}, 1, chatServeReplacement},
		{[]string{"chat", "serve", "--config", "x.yaml"}, 2, chatServeReplacement},
		{[]string{"chat", "serve", "--local", "--state", "/s", "--socket", "/s.sock", "--instance", "x"}, 2, "run the chat server on a hub"},
		{[]string{"chat", "card", "--config", "x.yaml"}, 2, "use lever identity show --server on the hub"},
		{[]string{"chat", "admin", "list"}, 2, chatAdminReplacement},
		{[]string{"chat", "admin", "approve"}, 2, chatAdminReplacement},
		{[]string{"chat", "admin", "room", "create", "ops", "--help"}, 2, chatAdminReplacement},
	} {
		want := "lever " + strings.Join(tc.args[:tc.path], " ") + " was removed: " + tc.reply
		root := newRootWith(defaultFactory)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs(tc.args)
		err := root.Execute()
		var ec *cli.ExitError
		if err == nil || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("%v: %v, want %q", tc.args, err, want)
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
