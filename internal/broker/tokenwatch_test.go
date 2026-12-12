package broker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
)

// fakeHubTokens is a HubTokenHealer: expired names the agents whose token
// reads expired; resets records every reset in order.
type fakeHubTokens struct {
	expired  map[string]bool
	readErr  error
	resetErr error
	reads    []string
	resets   []string
}

func (f *fakeHubTokens) TokenExpired(_ context.Context, agent string) (bool, error) {
	f.reads = append(f.reads, agent)
	return f.expired[agent], f.readErr
}

func (f *fakeHubTokens) ResetAuth(_ context.Context, agent string) error {
	f.resets = append(f.resets, agent)
	return f.resetErr
}

// tokenWatchBroker is a reenrol fixture (manager slug "appname", worker
// "scratch") with a hub-token healer and a captured audit log.
func tokenWatchBroker(t *testing.T, mode string, agents []agentrt.Agent, h *fakeHubTokens) (*Broker, *bytes.Buffer) {
	t.Helper()
	rt := &fakeRuntime{staticPhases: true, agents: map[string][]agentrt.Agent{testInstanceProject: agents}}
	b, _, _ := reenrolBroker(t, rt, mode)
	b.hubTokens = h
	b.verifyRole = func(context.Context, string) error { return nil }
	b.ensureManager = (&fakeLifecycle{rt: rt, reset: managerReset(b, h)}).ensure
	var buf bytes.Buffer
	b.log = slog.New(slog.NewTextHandler(&buf, nil))
	return b, &buf
}

// managerReset is the manager's token reset as its lifecycle makes it: the
// pre-role guard (refusing without one), then reset-auth, on h.
func managerReset(b *Broker, h HubTokenHealer) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if b.verifyRole == nil {
			return fmt.Errorf("%w: no pre-role record guard is wired", ErrManagerRefused)
		}
		if err := b.verifyRole(ctx, "appname"); err != nil {
			return fmt.Errorf("%w: %v", ErrManagerRefused, err)
		}
		return h.ResetAuth(ctx, "appname")
	}
}

var liveFleet = []agentrt.Agent{
	{Slug: "appname", Phase: "running", ContainerStatus: "Up 9 hours"},
	{Slug: "scratch", Phase: "running", ContainerStatus: "Up 2 hours"},
}

// The manager's expired token is reset, by its slug, and audited under its
// identity. A worker runs on podman and holds no hub token: it is never read,
// even when its container claims an expired one.
func TestHealHubTokensResetsExpired(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true, "scratch": true}}
	b, log := tokenWatchBroker(t, "all", liveFleet, h)
	b.healHubTokens(context.Background())
	if strings.Join(h.reads, ",") != "appname" {
		t.Fatalf("reads = %v, want only the manager", h.reads)
	}
	if strings.Join(h.resets, ",") != "appname" {
		t.Fatalf("resets = %v, want [appname]", h.resets)
	}
	if !strings.Contains(log.String(), "op=hub-token caller=test-manager decision=allow") {
		t.Fatalf("audit = %q", log.String())
	}
}

// Only a running record over a live container is read at all.
func TestHealHubTokensSkipsAgentsNotRunning(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true, "scratch": true}}
	b, _ := tokenWatchBroker(t, "all", []agentrt.Agent{
		{Slug: "appname", Phase: "suspended", ContainerStatus: "stopped"},
		{Slug: "scratch", Phase: "running", ContainerStatus: "Exited (1) 3 minutes ago"},
	}, h)
	b.healHubTokens(context.Background())
	if len(h.reads)+len(h.resets) != 0 {
		t.Fatalf("reads %v resets %v, want none", h.reads, h.resets)
	}
}

// The auto_reenrol mode governs the watch like the certificate healer, and a
// revoked identity is never healed.
func TestHealHubTokensModeAndRevocation(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true, "scratch": true}}
	b, _ := tokenWatchBroker(t, "manager", liveFleet, h)
	b.healHubTokens(context.Background())
	if strings.Join(h.resets, ",") != "appname" {
		t.Fatalf("mode=manager resets = %v, want [appname]", h.resets)
	}

	h = &fakeHubTokens{expired: map[string]bool{"appname": true, "scratch": true}}
	b, _ = tokenWatchBroker(t, "off", liveFleet, h)
	b.healHubTokens(context.Background())
	if len(h.reads) != 0 {
		t.Fatalf("mode=off read %v", h.reads)
	}

	h = &fakeHubTokens{expired: map[string]bool{"appname": true, "scratch": true}}
	b, _ = tokenWatchBroker(t, "all", liveFleet, h)
	b.Revoke("scratch")
	b.Revoke("test-manager")
	b.healHubTokens(context.Background())
	if len(h.resets) != 0 {
		t.Fatalf("revoked identities reset: %v", h.resets)
	}
}

// One reset per agent per cooldown, whatever the token file keeps claiming;
// after the cooldown the next pass may try again.
func TestHealHubTokensCooldown(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true}, resetErr: errors.New("scion reset-auth appname: hub said no")}
	b, log := tokenWatchBroker(t, "all", liveFleet, h)
	now := time.Date(2026, 10, 6, 20, 0, 0, 0, time.UTC)
	b.reenrolNow = func() time.Time { return now }
	b.healHubTokens(context.Background())
	b.healHubTokens(context.Background())
	if len(h.resets) != 1 {
		t.Fatalf("resets inside the cooldown = %v, want one", h.resets)
	}
	if !strings.Contains(log.String(), "decision=error") || !strings.Contains(log.String(), "reset-auth failed") {
		t.Fatalf("a failed reset must be audited: %q", log.String())
	}
	now = now.Add(tokenHealCooldown)
	b.healHubTokens(context.Background())
	if len(h.resets) != 2 {
		t.Fatalf("resets after the cooldown = %v, want two", h.resets)
	}
}

// A token that cannot be read, or a listing that fails, resets nothing.
func TestHealHubTokensReadAndListFailures(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true}, readErr: errors.New("exit status 1")}
	b, _ := tokenWatchBroker(t, "all", liveFleet, h)
	b.healHubTokens(context.Background())
	if len(h.resets) != 0 {
		t.Fatalf("an unreadable token was reset: %v", h.resets)
	}
	rt := &fakeRuntime{listErr: errors.New("hub down")}
	b2, _, _ := reenrolBroker(t, rt, "all")
	h2 := &fakeHubTokens{expired: map[string]bool{"appname": true}}
	b2.hubTokens = h2
	b2.healHubTokens(context.Background())
	if len(h2.reads) != 0 {
		t.Fatalf("a failed listing still read tokens: %v", h2.reads)
	}
}

// The manager's reset takes lever's manager lock: while a new conversation,
// a restore, up or stop holds it the reset is skipped without counting as an
// attempt, and the reset holds it while it runs.
func TestHealHubTokensSkipsTheManagerWhileLeverChangesIt(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true}}
	b, _ := tokenWatchBroker(t, "all", liveFleet, h)
	held, during := true, false
	var whats []string
	b.ensureManager = (&fakeLifecycle{reset: managerReset(b, h), lock: func(what string) (func(), error) {
		whats = append(whats, what)
		if held || during {
			return nil, errors.New("locked")
		}
		during = true
		return func() { during = false }, nil
	}}).ensure
	b.verifyRole = func(context.Context, string) error {
		if !during {
			t.Error("the manager's reset ran without the lock")
		}
		return nil
	}
	b.healHubTokens(context.Background())
	if len(h.resets) != 0 {
		t.Fatalf("the manager was reset under lever's lock: %v", h.resets)
	}
	held = false
	b.healHubTokens(context.Background())
	if strings.Join(h.resets, ",") != "appname" || during {
		t.Fatalf("after release: resets %v, lock still held %v", h.resets, during)
	}
	if len(whats) != 2 || !strings.Contains(whats[0], "hub token reset of the manager") {
		t.Fatalf("lock holder names = %q", whats)
	}
}

// Serve starts the watch only with a healer, a runtime, and a mode that
// covers an agent.
func TestTokenWatchEnabled(t *testing.T) {
	h := &fakeHubTokens{}
	b, _ := tokenWatchBroker(t, "all", liveFleet, h)
	if !b.tokenWatchEnabled() {
		t.Fatal("healer + runtime + mode all must enable the watch")
	}
	b.hubTokens = nil
	if b.tokenWatchEnabled() {
		t.Fatal("no healer, no watch")
	}
	b, _ = tokenWatchBroker(t, "all", liveFleet, h)
	b.runtime = nil
	if b.tokenWatchEnabled() {
		t.Fatal("no runtime, no watch")
	}
	b, _ = tokenWatchBroker(t, "off", liveFleet, h)
	if b.tokenWatchEnabled() {
		t.Fatal("auto_reenrol off, no watch")
	}
	b, _ = tokenWatchBroker(t, "manager", liveFleet, h)
	if !b.tokenWatchEnabled() {
		t.Fatal("auto_reenrol manager still watches the manager")
	}
}

// runTokenWatch makes one pass at once, then one per tick, and returns when
// its context ends.
func TestRunTokenWatchPassesAndStops(t *testing.T) {
	h := &countingHubTokens{passes: make(chan struct{}, 16)}
	rt := &fakeRuntime{staticPhases: true, agents: map[string][]agentrt.Agent{testInstanceProject: {liveFleet[0]}}}
	b, _, _ := reenrolBroker(t, rt, "manager")
	b.hubTokens = h
	b.tokenWatchEvery = time.Hour // only the immediate pass can run in time
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.runTokenWatch(ctx); close(done) }()
	select {
	case <-h.passes:
	case <-time.After(5 * time.Second):
		t.Fatal("no pass at start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watch did not stop with its context")
	}

	b.tokenWatchEvery = 5 * time.Millisecond
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	go b.runTokenWatch(ctx)
	for i := 0; i < 3; i++ {
		select {
		case <-h.passes:
		case <-time.After(5 * time.Second):
			t.Fatalf("pass %d did not come on the ticker", i+1)
		}
	}
}

// countingHubTokens signals every token read (one per pass with one agent).
type countingHubTokens struct{ passes chan struct{} }

func (c *countingHubTokens) TokenExpired(context.Context, string) (bool, error) {
	select {
	case c.passes <- struct{}{}:
	default:
	}
	return false, nil
}
func (c *countingHubTokens) ResetAuth(context.Context, string) error { return nil }

// With no pre-role guard wired the watch refuses every reset: a guard that
// cannot run is not a pass.
func TestHealHubTokensRefusesWithoutAGuard(t *testing.T) {
	h := &fakeHubTokens{expired: map[string]bool{"appname": true}}
	b, log := tokenWatchBroker(t, "all", liveFleet, h)
	b.verifyRole = nil
	b.healHubTokens(context.Background())
	if len(h.resets) != 0 || !strings.Contains(log.String(), "no pre-role record guard") {
		t.Fatalf("resets %v audit %q", h.resets, log.String())
	}
}
