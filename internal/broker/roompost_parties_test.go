package broker

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// A whole-room post whose addressees would pass msgstore.MaxParties is
// refused whole, not cut.
func TestSharedWholeRoomPostRefusesTooManyAddressees(t *testing.T) {
	x := startSharedWith(t, func(n *rooms.Named, _ *identity.Identity) { n.People = []string{opLogin} })
	var agents []string
	for i := range msgstore.MaxParties + 1 {
		agents = append(agents, fmt.Sprintf("a%d", i))
	}
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: agents})
	before := len(x.chat.all(t, x.roomID))
	_, ref := x.b.postRoom(context.Background(), rooms.User(opLogin), "room:ops", "to everyone", "k1", postOpts{wholeRoom: true})
	settle(x.b)
	if ref == nil || ref.word != refuseLimit || !strings.Contains(ref.note, "name the agents") {
		t.Fatalf("refusal %+v", ref)
	}
	if after := len(x.chat.all(t, x.roomID)); after != before {
		t.Fatal("a refused post was stored")
	}
	// Exactly at the bound (the two local agents' states count too) it
	// goes, to every one of them.
	fit := msgstore.MaxParties - 2
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: agents[:fit]})
	res, ref := x.b.postRoom(context.Background(), rooms.User(opLogin), "room:ops", "to everyone", "k2", postOpts{wholeRoom: true})
	settle(x.b)
	if ref != nil {
		t.Fatalf("at the bound: %+v", ref)
	}
	found := false
	for _, m := range x.chat.all(t, x.roomID) {
		if m.ID == res.Msg.ID {
			found = true
			if len(m.To) != fit || len(m.States) != msgstore.MaxParties {
				t.Fatalf("to %d, states %d", len(m.To), len(m.States))
			}
		}
	}
	if !found {
		t.Fatal("not stored")
	}
}
