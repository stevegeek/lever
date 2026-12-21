package chatclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/ids"
)

// directoryOf is a directory of rooms rooms, each with members members of
// agents agents.
func directoryOf(t *testing.T, rooms, members, agents int) string {
	t.Helper()
	d := chatserver.SharedDirectory{Rooms: []chatserver.SharedRoomView{}}
	for r := range rooms {
		v := chatserver.SharedRoomView{ID: ids.Room(inst, fmt.Sprintf("shared:%032x", r)), Name: "r", Members: []chatserver.SharedMemberView{}}
		for m := range members {
			mv := chatserver.SharedMemberView{Instance: fmt.Sprintf("00000000-0000-4000-8000-%012x", m+1), Key: make([]byte, 32), Agents: []string{}}
			for a := range agents {
				mv.Agents = append(mv.Agents, fmt.Sprintf("a%d", a))
			}
			v.Members = append(v.Members, mv)
		}
		d.Rooms = append(d.Rooms, v)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A directory with more member entries or agent names in all than a
// server's book holds is a breach; one at the budget is not.
func TestDirectoryTotalsBreach(t *testing.T) {
	cases := []struct {
		name                   string
		rooms, members, agents int
		breach                 bool
	}{
		{"at the budget", chatserver.MaxBookMembers / chatserver.MaxRoomMembers, chatserver.MaxRoomMembers,
			chatserver.MaxBookAgents / chatserver.MaxBookMembers, false},
		{"one member past", chatserver.MaxBookMembers/chatserver.MaxRoomMembers + 1, chatserver.MaxRoomMembers, 0, true},
		{"agents past", chatserver.MaxBookAgents/chatserver.MaxMemberAgents + 1, 1, chatserver.MaxMemberAgents, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.answer(`{"protocol":2,"caller":"` + inst + `"}`)
			c := NewLocal(f.sock)
			t.Cleanup(c.Close)
			if _, err := c.Hello(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.answer(directoryOf(t, tc.rooms, tc.members, tc.agents))
			_, err := c.Directory(context.Background())
			if tc.breach != errors.Is(err, ErrBreach) || !tc.breach && err != nil {
				t.Fatalf("Directory = %v, breach wanted: %v", err, tc.breach)
			}
		})
	}
}
