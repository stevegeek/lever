package broker

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/rooms"
)

// A read event names the reader whose mark moved, and a delivery event of
// a person's post names its sender: the proxy passes each to that login
// only.
func TestChatEventsNameTheLoginTheyConcern(t *testing.T) {
	f := chatBroker(t)
	f.b.sweepJob.Wait()
	events, cancel := f.b.chatEvents.subscribe()
	defer cancel()
	room := rooms.DirectKey("scratch", opLogin)
	sent := decodeSend(t, f.post(t, opLogin, room, "hello", "k1"))
	settle(f.b)
	next := func(kind string) ChatEvent {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case e := <-events:
				if e.Kind == kind {
					return e
				}
			case <-deadline:
				t.Fatalf("no %s event", kind)
			}
		}
	}
	if e := next("delivery"); e.Login != opLogin || e.ID != sent.Message.ID {
		t.Fatalf("delivery event %+v, want login %s", e, opLogin)
	}
	raw, _ := json.Marshal(ChatReadRequest{Login: opLogin, Room: f.id(room), ID: sent.Message.ID})
	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorChatRead, string(raw)); rec.Code != http.StatusNoContent {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	if e := next("read"); e.Login != opLogin || e.FromKind != "user" {
		t.Fatalf("read event %+v, want login %s", e, opLogin)
	}
}
