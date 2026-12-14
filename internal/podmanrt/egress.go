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
// written from the guest by `podman unshare nsenter`: the namespace belongs
// to the run user's rootless user namespace, not to the container's, so no
// process of the agent's can read or change them, root in the container
// included.
//
// Each start makes a new network namespace, so launch seals every one, after
// podman init has made it and before podman start runs anything of the image.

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
	if rec.Egress != EgressClosed {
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
	inNetns := func(stdin, bin string, args ...string) (proc.Result, error) {
		argv := append([]string{"unshare", "nsenter", "-t", strconv.Itoa(pid), "-n", "--", iptablesDir + bin}, args...)
		res, err := jail.RunGuestBoundedStdin(ctx, r.c.Runner, strings.NewReader(stdin), "podman", argv...)
		if err != nil {
			err = &PodmanError{Verb: "unshare", Agent: agent, Code: res.Code, Tail: jail.PodmanErrTail(res.Stderr, res.Stdout), Err: err}
		}
		return res, err
	}
	families := []egress.Family{egress.IPv4, egress.IPv6}
	for _, f := range families {
		in, err := egress.ContainerRestoreInput(r.c.Broker, f)
		if err != nil {
			return fail("building the rules", err)
		}
		if _, err := inNetns(in, f.RestoreBinary()); err != nil {
			return fail(f.RestoreBinary(), err)
		}
	}
	for _, f := range families {
		res, err := inNetns("", f.Binary(), "-S")
		if err != nil {
			return fail("reading the rules back with "+f.Binary(), err)
		}
		if !egress.ContainerListingMatches(r.c.Broker, f, res.Stdout) {
			return fail(f.Binary(), errors.New("the rules read back are not the ones installed"))
		}
	}
	// A pid reused between the two reads would be another process's
	// namespace.
	if err := r.checkSealed(ctx, id, pid); err != nil {
		return 0, err
	}
	return pid, nil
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

// CloseEgress makes agent's record closed, for its next start on; a running
// container keeps the network it has. It is the only change there is: no
// verb opens a closed record. The manager's record, and one on a
// subscription token (which must reach Anthropic itself), are refused.
func (r *Runtime) CloseEgress(agent string) error {
	closed, err := r.EgressClosed(agent)
	if err != nil || closed {
		return err
	}
	_, err = r.c.Store.Change(agent, func(rec *Record) error {
		rec.Egress = EgressClosed
		return nil
	})
	return err
}

// EgressClosed reports whether agent's record is closed.
func (r *Runtime) EgressClosed(agent string) (bool, error) {
	rec, ok, err := r.Record(agent)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("%w for agent %q", ErrNoRecord, agent)
	}
	return rec.Egress == EgressClosed, nil
}
