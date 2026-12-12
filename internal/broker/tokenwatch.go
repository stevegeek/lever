package broker

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/termsafe"
)

// HubTokenHealer reads whether a running agent's hub token expired and resets
// it. sciontool refreshes the token with a Go timer that stands still while
// the host sleeps, and an expired token cannot refresh itself: the agent then
// gets 401 on every hub call while everything else looks healthy.
type HubTokenHealer interface {
	TokenExpired(ctx context.Context, agent string) (bool, error)
	ResetAuth(ctx context.Context, agent string) error
}

const (
	tokenWatchInterval = 5 * time.Minute
	// tokenHealCooldown: a reset that did not take, or an agent that keeps
	// claiming expiry, costs one hub mint per cooldown, never one per tick.
	tokenHealCooldown = 15 * time.Minute
)

// tokenWatchAgents is who the watch may heal, by the auto_reenrol mode.
func (b *Broker) tokenWatchAgents() []string {
	switch b.autoReenrol {
	case autoReenrolOff:
		return nil
	case autoReenrolManager:
		return []string{b.managerSlug}
	}
	out := []string{b.managerSlug}
	for _, name := range b.workers.names() {
		// Only agents that may be driven: not a spawned agent being
		// spawned or destroyed.
		if _, ok := b.workerSpec(name); ok {
			out = append(out, name)
		}
	}
	return out
}

func (b *Broker) tokenWatchEnabled() bool {
	return b.hubTokens != nil && b.runtime != nil && len(b.tokenWatchAgents()) > 0
}

// runTokenWatch runs one pass at once (a restart often follows the wake that
// caused the lapse), then one per interval.
func (b *Broker) runTokenWatch(ctx context.Context) {
	b.healHubTokens(ctx)
	t := time.NewTicker(b.tokenWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.healHubTokens(ctx)
		}
	}
}

// healHubTokens is one pass. A revoked identity is not healed: `lever revoke`
// stays the kill-switch.
//
// The expiry is read from the agent's own container, so an agent can claim an
// expired token. That buys only a reset of its own token from its stored role
// and scopes: nothing widens, no other agent is touched. Audits use lever's
// words only.
func (b *Broker) healHubTokens(ctx context.Context) {
	agents := b.tokenWatchAgents()
	if b.hubTokens == nil || b.runtime == nil || len(agents) == 0 {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, tokenWatchListTimeout)
	recs, err := b.runtime.List(lctx, b.instanceProject)
	cancel()
	if err != nil {
		return
	}
	for _, slug := range agents {
		a := agentrt.FindAgent(recs, slug)
		if a == nil || agentrt.PhaseLabel(a.Phase) != agentrt.PhaseRunning || !agentrt.ContainerLive(a.ContainerStatus) {
			continue
		}
		cn := slug
		if slug == b.managerSlug {
			cn = b.manager
		}
		if b.isRevoked(cn) {
			continue
		}
		// A per-agent deadline: the read execs into a container the agent
		// controls, and one that hangs must not cost the others their heal.
		actx, cancel := context.WithTimeout(ctx, tokenWatchAgentTimeout)
		expired, err := b.hubTokens.TokenExpired(actx, slug)
		if err == nil && expired {
			b.healOneHubToken(actx, cn, slug)
		}
		cancel()
	}
}

// healOneHubToken is gated like every hub mint for an agent: cooldown, the
// worker's lifecycle lock or lever's lifecycle lock (busy is skipped),
// revocation after the lock wait, and the pre-role record guard. The hub
// mints from the record's stored role, which on an old record can resolve
// to full, so the guard must refuse it as the resume paths do; with no guard
// wired the reset is refused.
func (b *Broker) healOneHubToken(ctx context.Context, cn, slug string) {
	now := b.reenrolNow()
	b.reenrolMu.Lock()
	last, seen := b.tokenHealLast[slug]
	if seen && now.Sub(last) < tokenHealCooldown {
		b.reenrolMu.Unlock()
		return
	}
	b.tokenHealLast[slug] = now
	b.reenrolMu.Unlock()
	if slug == b.managerSlug {
		b.resetManagerToken(ctx, cn)
		return
	}
	if _, isWorker := b.workerSpec(slug); !isWorker {
		return
	}
	lctx, cancel := context.WithTimeout(ctx, cmp.Or(b.reenrolLockWait, reenrolLockWaitDefault))
	unlock, err := b.lockWorker(lctx, slug)
	cancel()
	if err != nil {
		// Not an attempt: the next tick may try again.
		b.forgetTokenHeal(slug)
		return
	}
	defer unlock()
	if b.isRevoked(cn) {
		return
	}
	if b.verifyRole == nil {
		b.audit("hub-token", cn, "deny", "expired agent hub token NOT reset: no pre-role record guard is wired")
		return
	}
	if err := b.verifyRole(ctx, slug); err != nil {
		b.audit("hub-token", cn, "deny", "expired agent hub token NOT reset: "+termsafe.Sanitize(err.Error()))
		return
	}
	if err := b.hubTokens.ResetAuth(ctx, slug); err != nil {
		b.audit("hub-token", cn, "error", "expired agent hub token: scion reset-auth failed: "+termsafe.Sanitize(scion.ErrSummary(err)))
		return
	}
	b.audit("hub-token", cn, "allow", "expired agent hub token reset (scion reset-auth, the agent's own role)")
}

// resetManagerToken resets the manager's token through its lifecycle
// (DispatchConfig.EnsureManager), which holds lever's lifecycle lock: a
// reset under a new conversation, a restore or a stop would act on a record
// lever is changing on purpose. Busy is not an attempt.
func (b *Broker) resetManagerToken(ctx context.Context, cn string) {
	if b.ensureManager == nil {
		b.audit("hub-token", cn, "deny", "expired agent hub token NOT reset: no lifecycle of the manager is wired")
		return
	}
	out, err := b.ensureManager(ctx, ManagerChange{
		Kind: ManagerTokenReset, What: "the broker's hub token reset of the manager",
		UnderLock: func() error {
			if b.isRevoked(cn) {
				return errHealRevoked
			}
			return nil
		},
	})
	switch {
	case errors.Is(err, ErrManagerBusy):
		b.forgetTokenHeal(b.managerSlug)
	case errors.Is(err, errHealRevoked):
	case errors.Is(err, ErrManagerRefused):
		b.audit("hub-token", cn, "deny", "expired agent hub token NOT reset: "+termsafe.Sanitize(err.Error()))
	case err != nil:
		b.audit("hub-token", cn, "error", "expired agent hub token: scion reset-auth failed: "+termsafe.Sanitize(scion.ErrSummary(err)))
	case out.Verb != "":
		b.audit("hub-token", cn, "allow", "expired agent hub token reset (scion reset-auth, the agent's own role)")
	}
}

// forgetTokenHeal takes back a reset skipped for a busy lock: the next tick
// may try again.
func (b *Broker) forgetTokenHeal(slug string) {
	b.reenrolMu.Lock()
	delete(b.tokenHealLast, slug)
	b.reenrolMu.Unlock()
}

const tokenWatchListTimeout = 30 * time.Second

// tokenWatchAgentTimeout is a var so a test can shrink it.
var tokenWatchAgentTimeout = 90 * time.Second
