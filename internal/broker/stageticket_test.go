package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// The manager's heal stages its ticket in the guest, in the start directory
// of its record (the slug), under its certificate CN: never in the tree,
// which every agent that mounts it could read.
func TestManagerTicketGoesToTheGuest(t *testing.T) {
	tree := t.TempDir()
	rt := &fakeRuntime{}
	b := New(testConfig(t, withManager("test-manager", "appname"), withRuntime(rt),
		func(c *Config) { c.Dispatch.Tree = tree }))
	if err := b.stageManagerTicket(context.Background(), "test-manager"); err != nil {
		t.Fatal(err)
	}
	if bs := rt.lastStaged(t, "appname"); bs.AgentCN != "test-manager" || bs.Ticket == "" {
		t.Fatalf("staged %+v, want a ticket for test-manager", bs)
	}
	if len(rt.staged) != 1 {
		t.Fatalf("staged for %d agents, want only the manager's record", len(rt.staged))
	}
	if ents, _ := os.ReadDir(tree); len(ents) != 0 {
		t.Fatalf("the tree gained %d entries", len(ents))
	}
}

// With no ticket channel the manager's heal stages nothing (fail closed).
func TestManagerTicketWithoutAChannelFails(t *testing.T) {
	b := New(testConfig(t, withManager("test-manager", "appname")))
	if err := b.stageManagerTicket(context.Background(), "test-manager"); err == nil {
		t.Fatal("a manager ticket was staged with no ticket channel")
	}
}

// The /bootstrap mint leaves its ticket the only manager ticket that
// redeems: one a heal staged earlier in this broker's life no longer does.
func TestBootstrapMintDropsOlderManagerTickets(t *testing.T) {
	b := New(testConfig(t, withManager("test-manager", "appname")))
	healed, err := b.bootstrapFor("test-manager", nil)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	b.AdminHandler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, wire.PathBootstrap, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var got wire.BootstrapResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := b.tickets.Redeem(healed.Ticket, "test-manager", time.Now()); err == nil {
		t.Fatal("the heal's older manager ticket still redeems")
	}
	if err := b.tickets.Redeem(got.Ticket, "test-manager", time.Now()); err != nil {
		t.Fatalf("the minted ticket does not redeem: %v", err)
	}
}
