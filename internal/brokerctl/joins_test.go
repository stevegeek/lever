package brokerctl

import (
	"reflect"
	"testing"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
)

// Every key of chat.instances[].join reaches the broker; a pin with no join
// has no policy.
func TestChatJoinsCarriesEveryKey(t *testing.T) {
	app := &config.App{}
	app.Chat.Instances = []config.ChatInstancePin{
		{Instance: "a", Join: &config.ChatJoin{Agents: []string{"w"}, Operators: []string{"op@x"}, MaxRooms: 3, Wake: true, ReadAll: true}},
		{Instance: "b", Join: &config.ChatJoin{Agents: []string{"w"}}},
		{Instance: "c"},
	}
	want := map[string]broker.JoinPolicy{
		"a": {Agents: []string{"w"}, Operators: []string{"op@x"}, MaxRooms: 3, Wake: true, ReadAll: true},
		"b": {Agents: []string{"w"}, MaxRooms: config.DefaultJoinRooms},
	}
	if got := ChatJoins(app); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}
