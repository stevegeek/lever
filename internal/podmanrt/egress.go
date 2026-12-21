package podmanrt

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/internal/egress"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/proc"
)

// A closed agent (Record.Egress) reaches its own loopback and the broker's
// jail port on the host alias, and nothing else. The rules are the filter
// table of the container's network namespace (egress.ContainerListing),
// written from the guest by `podman unshare nsenter`. Changing them takes
// CAP_NET_ADMIN over that namespace, which no process of a closed agent has
// or can gain: its container runs as an ordinary user with every capability
// dropped, from the bounding set too (runArgv), so a setuid or file
// capability gives none. Whether the container's own user namespace owns
// the network namespace is podman's choice, and nothing here relies on it.
//
// Each start makes a new network namespace, so launch seals every one, after
// podman init has made it and before podman start runs anything of the
// image. One case is seen only afterwards: when the waiting first process
// dies between the last check and podman start, podman initializes the
// container again, in a namespace with no rules, and runs the image in it
// until the check after the start removes it.

// EgressClosed is the one value of Record.Egress besides "" (as the jail
// is). A record is closed or not; nothing here opens a closed one.
const EgressClosed = "closed"

// ErrEgressNotSealed is a start of a closed agent whose rules could not be
// installed, or did not read back as installed. The container was removed.
var ErrEgressNotSealed = errors.New("podmanrt: the closed agent's network rules are not in place; it was not left running")

// iptablesDir is where Debian and Ubuntu install the iptables family, which
// provisioning requires. The jail runner's PATH has no sbin directory.
const iptablesDir = "/usr/sbin/"

// rulesOutputLimit caps a read-back; the ruleset is a few hundred bytes.
const rulesOutputLimit = 64 << 10

// checkEgress refuses a closed start that could not be sealed, before
// anything is made for it.
func (r *Runtime) checkEgress(rec Record) error {
	if rec.Egress != EgressClosed || rec.Kind == KindCommand {
		return nil
	}
	if _, err := egress.ContainerListing(r.c.Broker, egress.IPv4); err != nil {
		return fmt.Errorf("%w: %q: %w", ErrEgressNotSealed, rec.Name, err)
	}
	return nil
}

// sealEgress installs the closed rules in the network namespace of the
// initialized container id, reads them back and returns the pid of the
// container's first process, whose namespace holds them.
func (r *Runtime) sealEgress(ctx context.Context, agent, id string) (int, error) {
	fail := func(what string, err error) (int, error) {
		return 0, fmt.Errorf("%w: %s: %w", ErrEgressNotSealed, what, err)
	}
	ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, rulesOutputLimit), runTimeout)
	defer cancel()
	pid, err := jail.ContainerPID(ctx, r.c.Runner, id)
	if err != nil {
		return fail("reading the container's pid", err)
	}
	for _, f := range containerFamilies {
		in, err := egress.ContainerRestoreInput(r.c.Broker, f)
		if err != nil {
			return fail("building the rules", err)
		}
		if _, err := r.inNetns(ctx, agent, pid, in, f.RestoreBinary()); err != nil {
			return fail(f.RestoreBinary(), err)
		}
	}
	if err := r.readRules(ctx, agent, id, pid); err != nil {
		return 0, err
	}
	return pid, nil
}

var containerFamilies = []egress.Family{egress.IPv4, egress.IPv6}

// inNetns runs an iptables program in the network namespace of pid.
func (r *Runtime) inNetns(ctx context.Context, agent string, pid int, stdin, bin string, args ...string) (proc.Result, error) {
	argv := append([]string{"unshare", "nsenter", "-t", strconv.Itoa(pid), "-n", "--", iptablesDir + bin}, args...)
	res, err := jail.RunGuestBoundedStdin(ctx, r.c.Runner, strings.NewReader(stdin), "podman", argv...)
	if err != nil {
		err = &PodmanError{Verb: "unshare", Agent: agent, Code: res.Code, Tail: jail.PodmanErrTail(res.Stderr, res.Stdout), Err: err}
	}
	return res, err
}

// readRules requires the closed rules, read back now, in the network
// namespace of container id's first process pid.
func (r *Runtime) readRules(ctx context.Context, agent, id string, pid int) error {
	for _, f := range containerFamilies {
		res, err := r.inNetns(ctx, agent, pid, "", f.Binary(), "-S")
		if err != nil {
			return fmt.Errorf("%w: reading the rules back with %s: %w", ErrEgressNotSealed, f.Binary(), err)
		}
		if !egress.ContainerListingMatches(r.c.Broker, f, res.Stdout) {
			return fmt.Errorf("%w: %s: the rules read back are not the ones installed", ErrEgressNotSealed, f.Binary())
		}
	}
	// A pid reused between the two reads would be another process's
	// namespace.
	return r.checkSealed(ctx, id, pid)
}

// keepSealed decides about the running container id of a closed record: true
// when its rules are proven in place. A container without that proof (a
// failed start whose removal failed, or one started before its record was
// closed) is removed by force, for the caller to start again; one that
// cannot be removed is an error.
func (r *Runtime) keepSealed(ctx context.Context, rec Record, id string) (bool, error) {
	if err := r.checkEgress(rec); err != nil {
		return false, err
	}
	err := func() error {
		ctx, cancel := context.WithTimeout(proc.WithOutputLimit(ctx, rulesOutputLimit), runTimeout)
		defer cancel()
		pid, err := jail.ContainerPID(ctx, r.c.Runner, id)
		if err != nil {
			return err
		}
		return r.readRules(ctx, rec.Name, id, pid)
	}()
	if err == nil {
		return true, r.recordSealed(rec.Name, id)
	}
	if ctx.Err() != nil {
		return false, fmt.Errorf("%w: the running container of %q was not checked: %w", ErrEgressNotSealed, rec.Name, ctx.Err())
	}
	_, rmErr := r.podman(cleanupCtx(ctx), forceRmTimeout, rec.Name, "rm", "--force", "--time", "10", id)
	row, psErr := r.containerByName(cleanupCtx(ctx), rec.Name)
	if psErr != nil || r.ours(row) {
		return false, fmt.Errorf("%w: the running container of %q has no proof of its rules and could not be removed: %w",
			ErrEgressNotSealed, rec.Name, errors.Join(err, rmErr, psErr))
	}
	return false, nil
}

// recordSealed records container id as the one proven to hold the rules.
func (r *Runtime) recordSealed(agent, id string) error {
	_, err := r.c.Store.Change(agent, func(rec *Record) error {
		rec.SealedID = id
		return nil
	})
	return err
}

// checkSealed requires container id's first process to still be pid, the one
// whose namespace was sealed. podman start initializes a container whose
// first process died meanwhile again, in a new namespace with no rules, so
// it is also asked after the start.
func (r *Runtime) checkSealed(ctx context.Context, id string, pid int) error {
	ctx, cancel := context.WithTimeout(ctx, psTimeout)
	defer cancel()
	now, err := jail.ContainerPID(ctx, r.c.Runner, id)
	if err != nil {
		return fmt.Errorf("%w: reading the container's pid again: %w", ErrEgressNotSealed, err)
	}
	if now != pid {
		return fmt.Errorf("%w: the container's first process changed", ErrEgressNotSealed)
	}
	return nil
}

// CloseEgress makes agent's record closed. A running container keeps the
// network it has until the next resume, which starts it again sealed
// (keepSealed). It is the only change there is: no verb opens a closed
// record. The manager's record, and one on a subscription token (which must
// reach Anthropic itself), are refused.
func (r *Runtime) CloseEgress(agent string) error {
	closed, _, err := r.EgressState(agent, "")
	if err != nil || closed {
		return err
	}
	_, err = r.c.Store.Change(agent, func(rec *Record) error {
		rec.Egress = EgressClosed
		return nil
	})
	return err
}

// RecordModel is the model agent's record was created with: "" when the
// record names none (one from before the host named a default, or a command
// run) or there is none.
func (r *Runtime) RecordModel(agent string) (string, error) {
	rec, _, err := r.Record(agent)
	return rec.Model, err
}

// EgressState reports whether agent's record is closed, and whether
// containerID, its running container as List gives it, was proven to hold
// the closed rules.
func (r *Runtime) EgressState(agent, containerID string) (closed, sealed bool, err error) {
	rec, ok, err := r.Record(agent)
	if err != nil {
		return false, false, err
	}
	if !ok {
		return false, false, fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	closed = rec.Egress == EgressClosed
	return closed, closed && containerID != "" && rec.SealedID == containerID, nil
}
