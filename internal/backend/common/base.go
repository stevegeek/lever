// Package common holds the machinery shared by every backend that reaches the
// guest via a host-side argv prefix (orbstack, lima). Embed Base and set its
// Hooks in the constructor; the embedder supplies only what differs (version
// preflight, machine lifecycle, and the hooks).
package common

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/backend/guest"
	"github.com/stevegeek/lever/v2/internal/egress"
	"github.com/stevegeek/lever/v2/internal/jail"
	"github.com/stevegeek/lever/v2/internal/proc"
	"github.com/stevegeek/lever/v2/internal/progress"
)

const (
	// MountDest is the path inside the jail where the project tree is
	// bind-mounted. No host home is visible.
	MountDest = "/lever"
	// DefaultRunUID is the fallback run-user UID before EnsureUp has resolved
	// the real one. It matches an OrbStack guest user (501) but NOT a Lima one
	// (1000): every command that reaches into the jail must call EnsureUp or
	// ResolveRunUser first, or its XDG_RUNTIME_DIR is wrong on Lima.
	DefaultRunUID = "501"
)

// Hooks inject the per-backend variance. They are set once at construction and
// must capture no mutable state, so Base stays the sole owner of the run
// user/uid and resolved aliases.
type Hooks struct {
	// JailPrefix returns the in-jail transport argv prefix.
	JailPrefix func(machine, runUser string) []string
	// Guest returns the guest provisioner scoped to (r, machine).
	Guest func(r proc.Runner, machine string) guest.Guest
	// ResolveHostAlias resolves the host tool alias's (v4, v6) as seen from
	// inside the jail.
	ResolveHostAlias func(ctx context.Context) (v4, v6 string, err error)
	// DNSForward returns the guest resolver's DNAT targets on the host alias,
	// ACCEPTed in the open posture so DNS survives the alias DROP. nil when
	// the backend's resolver path is not routed through the alias.
	DNSForward func(ctx context.Context, aliasV4 string) ([]egress.DNSForward, error)
	// DNSProbe computes DNSForward's answer from the warm-path probe. nil with
	// a DNSForward set means the open posture always takes the full egress
	// path.
	DNSProbe *guest.DNSProbe
}

// Options is the caller-supplied part of a backend's construction. It holds
// nothing now; it stays so a backend option needs no constructor change.
type Options struct{}

// Config is what a Base needs from its embedder, set once at construction.
type Config struct {
	Runner    proc.Runner // host runner (the prefix binary runs on the host)
	Machine   string      // jail identifier
	HostAlias string      // DNS name an agent uses to reach allowlisted host tools
	Hooks     Hooks
	Options   Options
}

// Base carries the shared jail state and implements the shared Backend
// methods. The resolved run user/uid and aliases are unexported so only
// ReadRunUser, Provision and ApplyEgress can change them.
type Base struct {
	r         proc.Runner
	machine   string
	hostAlias string
	hooks     Hooks
	opts      Options

	user    string // resolved in-jail run user
	uid     string // resolved in-jail run-user uid
	aliasV4 string // resolved IPv4 of hostAlias as seen from the jail

	// warm is the probe of the last Provision when its warm path held; nil
	// otherwise. See WarmSnapshot.
	warm *guest.Snapshot
}

// NewBase builds the shared half of a prefix-reached backend.
func NewBase(cfg Config) Base {
	return Base{r: cfg.Runner, machine: cfg.Machine, hostAlias: cfg.HostAlias, hooks: cfg.Hooks, opts: cfg.Options}
}

// Runner returns the host runner the backend was built with.
func (b *Base) Runner() proc.Runner { return b.r }

// Machine returns the jail machine name this backend targets.
func (b *Base) Machine() string { return b.machine }

// Guest returns the shared guest provisioner scoped to this machine.
func (b *Base) Guest() guest.Guest { return b.hooks.Guest(b.r, b.machine) }

func (b *Base) jailPrefix() []string { return b.hooks.JailPrefix(b.machine, b.user) }

// HostToolAlias is how an agent reaches allowlisted host tools.
func (b *Base) HostToolAlias() string { return b.hostAlias }

// HostAliasV4 is valid after EnsureUp; empty if not yet resolved.
func (b *Base) HostAliasV4() string { return b.aliasV4 }

func (b *Base) MountDest() string { return MountDest }

// RunUser is valid after EnsureUp.
func (b *Base) RunUser() string { return b.user }

// RunUID falls back to DefaultRunUID before EnsureUp.
func (b *Base) RunUID() string {
	if b.uid == "" {
		return DefaultRunUID
	}
	return b.uid
}

// ReadRunUser caches the in-jail run user and UID. Call it after the machine
// exists and before guest provisioning.
func (b *Base) ReadRunUser(ctx context.Context) error {
	g := b.Guest()
	res, err := g.UserRun(ctx, "whoami")
	if err != nil {
		return fmt.Errorf("resolve run user: %w", err)
	}
	user := strings.TrimSpace(res.Stdout)
	res, err = g.UserRun(ctx, "id", "-u")
	if err != nil {
		return fmt.Errorf("resolve run uid: %w", err)
	}
	uid := strings.TrimSpace(res.Stdout)
	if err := guest.ValidRunUser(user, uid); err != nil {
		return fmt.Errorf("resolve run user: %w", err)
	}
	b.user, b.uid = user, uid
	return nil
}

// Provision is the shared tail of every embedder's EnsureUp, run once the
// machine exists: resolve the run user, install the guest runtimes, then
// apply egress.
//
// It starts with the warm-path probe (guest.Probe). When the provisioning
// stamp matches, the runtimes are left alone and the egress chains are
// VERIFIED against the exact ruleset and left alone only when they match.
// When the stamp does not match (a new guest, a reboot, changed provisioning
// scripts) or the probe fails, every step takes its full path, and a
// successful provisioning writes the stamp.
func (b *Base) Provision(ctx context.Context, cfg backend.Config) error {
	rep := progress.From(ctx)
	g := b.Guest()
	b.warm = nil
	s := rep.Start("guest state")
	snap, perr := g.Probe(ctx, b.probeSpec(cfg))
	if perr != nil {
		snap = nil
		s.Note("unread; provisioning in full")
	}
	s.Done(nil)

	s = rep.Start("packages and runtimes")
	var err error
	if user, uid, ok := snap.RunUser(); ok {
		b.user, b.uid = user, uid
	} else {
		snap = nil
		err = b.ReadRunUser(ctx)
	}
	if err == nil {
		key := guest.ProvisionStampKey(b.RunUser())
		if snap != nil && snap.Provisioned(key) {
			s.Note("already provisioned")
		} else {
			// Something may change below the probe now: nothing else of
			// it is used.
			snap = nil
			err = g.EnsureRuntimes(ctx, b.RunUser())
			if err == nil {
				// Best-effort: a missing stamp costs the next bring-up a
				// full provisioning, nothing more.
				_ = g.WriteProvisionStamp(ctx, key)
			}
		}
	}
	s.Done(err)
	if err != nil {
		return err
	}
	s = rep.Start("egress firewall")
	if v4, ok := snap.VerifyEgress(cfg.AllowedPorts, cfg.ClosedInternet, b.hooks.DNSForward != nil, b.hooks.DNSProbe); ok {
		b.aliasV4 = v4
		if !snap.EgressStamped() {
			err = g.WriteEgressStamp(ctx)
		}
		s.Note("verified, unchanged")
	} else {
		err = b.ApplyEgress(ctx, cfg.AllowedPorts, cfg.ClosedInternet)
	}
	s.Done(err)
	if err != nil {
		return err
	}
	b.warm = snap
	return nil
}

// probeSpec looks up the alias in the open posture only: the closed chain
// blocks DNS, and its alias is read from the chain instead.
func (b *Base) probeSpec(cfg backend.Config) guest.ProbeSpec {
	var spec guest.ProbeSpec
	if !cfg.ClosedInternet {
		spec.HostAlias = b.hostAlias
		if p := b.hooks.DNSProbe; p != nil && b.hooks.DNSForward != nil {
			spec.DNSChain, spec.ResolvConf = p.NATChain, p.ResolvConf
		}
	}
	return spec
}

// WarmSnapshot is the probe of the last Provision when its warm path held,
// for an embedder's own later steps; nil when Provision took the full path,
// in which case those steps must take it too.
func (b *Base) WarmSnapshot() *guest.Snapshot { return b.warm }

const egressRestampTimeout = 20 * time.Second

// ApplyEgress applies the LEVER_EGRESS ruleset through the guest, stamps the
// guest's boot with it (without the stamp no agent starts) and records the
// resolved host alias, preserving the I2 no-reopen property. Only the IPv4
// alias is kept: the I2 skip path parses only v4 from the live chain.
func (b *Base) ApplyEgress(ctx context.Context, allowedPorts []int, closedInternet bool) error {
	v4, _, _, err := b.Guest().ApplyEgress(ctx, b.hooks.ResolveHostAlias, b.hooks.DNSForward, allowedPorts, closedInternet)
	if err != nil {
		// The old rules may stay in force, or none may: the stamp follows
		// what is there, so a guest without rules starts no agent.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), egressRestampTimeout)
		defer cancel()
		_ = b.Guest().WriteEgressStamp(sctx)
		return err
	}
	b.aliasV4 = v4
	return b.Guest().WriteEgressStamp(ctx)
}

// JailRunner returns the command transport into the jail; see
// backend.Backend for its use before EnsureUp. A command run without a cap
// of its own gets guest.OutputLimit: the guest and the agents in it shape
// what podman and the probes print, and the host holds all of it in memory.
func (b *Base) JailRunner() proc.Runner {
	return b.jail()
}

func (b *Base) jail() *jail.Runner {
	return jail.New(jail.Config{
		Host:        b.r,
		Prefix:      b.jailPrefix(),
		UID:         b.RunUID(),
		OutputLimit: guest.OutputLimit,
	})
}

func (b *Base) AttachArgv(inner []string) []string {
	return b.jail().AttachArgv(inner)
}

func (b *Base) LoadImage(ctx context.Context, imageRef string) error {
	return jail.LoadImage(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef)
}

// ImageLoaded is fail-open; see backend.Backend.
func (b *Base) ImageLoaded(ctx context.Context, imageRef string) bool {
	return jail.ImageLoaded(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef)
}

func (b *Base) LoadImageTar(ctx context.Context, imageRef, tarPath string, allowTag func(ref string) error) error {
	return jail.LoadImageTar(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef, tarPath, allowTag)
}

// BuildImage builds a template's recipe in the jail (jail.BuildImage).
func (b *Base) BuildImage(ctx context.Context, spec jail.BuildSpec) (string, error) {
	return jail.BuildImage(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), spec)
}

// ImageHeld reports whether the jail holds imageRef.
func (b *Base) ImageHeld(ctx context.Context, imageRef string) bool {
	return jail.ImageHeld(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef)
}

// ListBuiltImages lists the images of one built repository.
func (b *Base) ListBuiltImages(ctx context.Context, repo string) ([]string, error) {
	return jail.ListBuiltImages(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), repo)
}

// RemoveBuiltImage removes one built image.
func (b *Base) RemoveBuiltImage(ctx context.Context, ref string) error {
	return jail.RemoveBuiltImage(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), ref)
}

// ImageLoadedTar is fail-open like ImageLoaded.
func (b *Base) ImageLoadedTar(ctx context.Context, imageRef, tarPath string) bool {
	return jail.ImageLoadedTar(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef, tarPath)
}

func (b *Base) PruneJailImages(ctx context.Context) error {
	return jail.PruneImages(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID())
}

func (b *Base) WarmJailImage(ctx context.Context, imageRef string) error {
	return jail.WarmImage(guest.LimitOutput(ctx), b.r, b.jailPrefix(), b.RunUID(), imageRef)
}

func (b *Base) InstallGuestBinary(ctx context.Context, localPath, destPath string) error {
	return b.Guest().InstallRootBinary(ctx, localPath, destPath)
}
