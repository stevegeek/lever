package guest

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/backend/backendtest"
	"github.com/stevegeek/lever/v2/internal/egress"
	"github.com/stevegeek/lever/v2/internal/proc"
)

func orbGuest(host proc.Runner, machine string) Guest {
	return Guest{
		Host:       host,
		UserPrefix: []string{"orb", "-m", machine},
		RootPrefix: []string{"orb", "-u", "root", "-m", machine},
		Machine:    machine,
	}
}

// noopResolve fails the test if called — used by tests that must skip the
// resolve+rebuild path entirely (I2).
func noopResolve(t *testing.T) func(context.Context) (string, string, error) {
	return func(context.Context) (string, string, error) {
		t.Fatal("resolve must not be called when the closed posture is already active")
		return "", "", nil
	}
}

func TestApplyEgressSkipsRebuildWhenAlreadyClosed(t *testing.T) {
	r := &backendtest.ClosedChainRunner{FakeRunner: proc.NewFakeRunner(), Host: "orb"}
	r.Script("orb -u root -m lever-jail iptables", proc.Result{})
	r.Script("orb -u root -m lever-jail ip6tables", proc.Result{})
	g := orbGuest(r, "lever-jail")

	v4, _, rebuilt, err := g.ApplyEgress(context.Background(), noopResolve(t), nil, []int{8443}, true)
	if err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	}
	// I2: an already-closed chain must NOT be flushed or re-resolved — that would
	// briefly open egress for a running agent.
	if r.Flushed {
		t.Fatal("must not flush LEVER_EGRESS when the closed posture is already active (would open egress)")
	}
	if r.Resolved {
		t.Fatal("must not re-resolve the alias (DNS) when already closed — read it from the chain")
	}
	if v4 != "0.250.250.254" {
		t.Fatalf("alias should be read from the existing chain, got %q", v4)
	}
	// rebuilt=false tells the caller v6 is NOT authoritative here (the skip path
	// parses only the v4 ACCEPT rule from the live chain) — it must not overwrite
	// a previously-resolved v6 alias.
	if rebuilt {
		t.Fatal("rebuilt should be false on the I2 skip path")
	}
}

func scriptFirewall(f *proc.FakeRunner) {
	f.Script("orb -u root -m lever-jail iptables", proc.Result{})
	f.Script("orb -u root -m lever-jail ip6tables", proc.Result{})
	f.Script("orb -u root -m lever-jail iptables -S OUTPUT", proc.Result{Stdout: jumpListing})
	f.Script("orb -u root -m lever-jail ip6tables -S OUTPUT", proc.Result{Stdout: jumpListing})
	f.Script("orb -u root -m lever-jail bash -c exec ip", proc.Result{})
}

func committedV4(t *testing.T, f *proc.FakeRunner) string {
	t.Helper()
	bins, inputs := backendtest.RestoreCommits(f)
	for i, b := range bins {
		if b == "iptables-restore" {
			return inputs[i]
		}
	}
	t.Fatalf("no iptables-restore commit; calls=%+v", f.Calls)
	return ""
}

// The chain is replaced in one commit per family AFTER the resolve, never
// flushed: a flush would leave OUTPUT's default ACCEPT in force until the
// rules were back.
func TestApplyEgressCommitsAtomicallyAfterResolving(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")

	resolve := func(context.Context) (string, string, error) {
		f.Run(context.Background(), nil, "orb", "-m", "lever-jail", "getent", "ahosts", "host.orb.internal")
		return "0.250.250.254", "fd07::fe", nil
	}
	if _, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, true); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	} else if !rebuilt {
		t.Fatal("rebuilt should be true when the chain is not already closed")
	}
	backendtest.AssertAtomicCommit(t, f, "host.orb.internal")
	// The chain and the jump are ensured without touching live rules; the
	// fake's OUTPUT already has the jump first, so it is left alone.
	for _, bin := range []string{"iptables", "ip6tables"} {
		if !f.Called(proc.ArgvContains(bin+" -N LEVER_EGRESS")) || !f.Called(proc.ArgvContains(bin+" -S OUTPUT")) {
			t.Fatalf("%s: ApplyEgress must ensure the chain and read OUTPUT", bin)
		}
	}
	if bins, _ := backendtest.JumpCommits(f); len(bins) != 0 {
		t.Fatalf("an OUTPUT already right was rewritten: %v", bins)
	}
	// The whole v4 ruleset, in order, is in the one commit.
	want := egress.RestoreInput(egress.BuildRules("0.250.250.254", "fd07::fe", []int{8443}, true), egress.IPv4)
	if got := committedV4(t, f); got != want {
		t.Fatalf("committed v4 ruleset:\n%s\nwant:\n%s", got, want)
	}
}

// A failed commit leaves the previous chain in force: nothing flushes it
// first, and the error says so.
func TestApplyEgressFailedCommitKeepsTheOldChain(t *testing.T) {
	f := &listingRunner{FakeRunner: proc.NewFakeRunner(), Out4: jumpListing, Out6: jumpListing}
	f.Script("orb -u root -m lever-jail iptables", proc.Result{})
	f.Script("orb -u root -m lever-jail ip6tables", proc.Result{})
	// No script for the restore: the commit fails. (The jump is already
	// first, so the chain commit is the only restore.)
	g := orbGuest(f, "lever-jail")
	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "", nil }
	_, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, false)
	if err == nil || !strings.Contains(err.Error(), "previous chain stays in force") {
		t.Fatalf("want the commit failure, got %v", err)
	}
	if rebuilt {
		t.Fatal("rebuilt must be false when nothing was committed")
	}
	for _, c := range f.Calls {
		argv := c.Argv()
		if strings.Contains(argv, "-F LEVER_EGRESS") || strings.Contains(argv, "-X LEVER_EGRESS") || strings.Contains(argv, "-D OUTPUT") {
			t.Fatalf("the live chain was touched before the commit: %s", argv)
		}
	}
}

// When the resolve cannot run under the live chain (a closed chain's DROP
// blocks DNS, e.g. switching closed -> open), the alias is read back from
// the live chain instead of flushing it to let DNS through.
func TestApplyEgressFallsBackToTheLiveChainAlias(t *testing.T) {
	r := &backendtest.ClosedChainRunner{FakeRunner: proc.NewFakeRunner(), Host: "orb"}
	scriptFirewall(r.FakeRunner)
	g := orbGuest(r, "lever-jail")
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns blocked") }
	v4, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, false)
	if err != nil || !rebuilt {
		t.Fatalf("ApplyEgress: rebuilt=%v err=%v", rebuilt, err)
	}
	if v4 != backendtest.HostAliasV4 {
		t.Fatalf("alias = %q, want the one the live chain names", v4)
	}
	if r.Flushed {
		t.Fatal("must not flush the live chain to get DNS back")
	}
	if !strings.Contains(committedV4(t, r.FakeRunner), "-d "+backendtest.HostAliasV4+" -j DROP") {
		t.Fatal("the committed ruleset must use the live chain's alias")
	}
}

// With neither a resolve nor a live alias, ApplyEgress fails and leaves the
// chain alone rather than reopening egress to find out.
func TestApplyEgressFailsClosedWithoutAnyAlias(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns blocked") }
	if _, _, _, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, false); err == nil || !strings.Contains(err.Error(), "left as they are") {
		t.Fatalf("want a fail-closed error, got %v", err)
	}
	if bins, _ := backendtest.RestoreCommits(f); len(bins) != 0 {
		t.Fatalf("nothing may be committed without an alias, got %v", bins)
	}
}

func TestApplyEgressResolvesAliasAndAppliesRules(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")

	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "fd07::fe", nil }
	if _, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{3305}, false); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	} else if !rebuilt {
		t.Fatal("rebuilt should be true on a normal (open-posture) apply")
	}
	v4 := committedV4(t, f)
	if !strings.Contains(v4, "--dport 3305 -j ACCEPT") || !strings.Contains(v4, "-d 0.250.250.254 -j DROP") {
		t.Fatalf("committed ruleset:\n%s", v4)
	}
}

// Resolver DNAT targets are ACCEPTed in the open posture only.

func TestApplyEgressAcceptsResolverForwardTargetsBeforeAliasDrop(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")

	resolve := func(context.Context) (string, string, error) { return "192.168.5.2", "", nil }
	var askedFor string
	dns := func(_ context.Context, alias string) ([]egress.DNSForward, error) {
		askedFor = alias
		return []egress.DNSForward{{Proto: "udp", Port: 41234}, {Proto: "tcp", Port: 41235}}, nil
	}
	if _, _, _, err := g.ApplyEgress(context.Background(), resolve, dns, []int{8443}, false); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	}
	// The hook is asked for the RESOLVED alias, so it can filter DNAT targets
	// to the alias host.
	if askedFor != "192.168.5.2" {
		t.Fatalf("dns hook must receive the resolved v4 alias, got %q", askedFor)
	}
	v4 := committedV4(t, f)
	udp := strings.Index(v4, "-A LEVER_EGRESS -d 192.168.5.2 -p udp --dport 41234 -j ACCEPT")
	tcp := strings.Index(v4, "-A LEVER_EGRESS -d 192.168.5.2 -p tcp --dport 41235 -j ACCEPT")
	drop := strings.Index(v4, "-A LEVER_EGRESS -d 192.168.5.2 -j DROP")
	if udp < 0 || tcp < 0 || drop < 0 {
		t.Fatalf("expected udp/tcp forward ACCEPTs and the alias DROP: udp=%d tcp=%d drop=%d", udp, tcp, drop)
	}
	if udp > drop || tcp > drop {
		t.Fatalf("forward ACCEPTs (udp=%d tcp=%d) must precede the alias DROP (%d)", udp, tcp, drop)
	}
}

func TestApplyEgressNeverAsksResolverForwardWhenClosed(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")

	resolve := func(context.Context) (string, string, error) { return "192.168.5.2", "", nil }
	dns := func(context.Context, string) ([]egress.DNSForward, error) {
		t.Fatal("the closed posture keeps DNS dropped by design: the forward hook must not run")
		return nil, nil
	}
	if _, _, _, err := g.ApplyEgress(context.Background(), resolve, dns, []int{8443}, true); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	}
	if strings.Contains(committedV4(t, f), "--dport 41234") {
		t.Fatal("closed posture must not ACCEPT a resolver forward port")
	}
}

func TestApplyEgressResolverForwardErrorFails(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptFirewall(f)
	g := orbGuest(f, "lever-jail")

	resolve := func(context.Context) (string, string, error) { return "192.168.5.2", "", nil }
	dns := func(context.Context, string) ([]egress.DNSForward, error) { return nil, errors.New("boom") }
	if _, _, _, err := g.ApplyEgress(context.Background(), resolve, dns, []int{8443}, false); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected the hook error to surface, got %v", err)
	}
}

const jumpListing = "-P OUTPUT ACCEPT\n-A OUTPUT -j LEVER_EGRESS\n"

// listingRunner answers `iptables -S LEVER_EGRESS` and `ip6tables -S
// LEVER_EGRESS` with fixed listings ("" = no chain), and `-S OUTPUT` with
// Out4/Out6 ("" = fall through), and fails the ip6tables-restore CHAIN
// commit while FailV6 is set; everything else falls through to the embedded
// FakeRunner (scripted by scriptFirewall).
type listingRunner struct {
	*proc.FakeRunner
	V4, V6     string
	Out4, Out6 string
	FailV6     bool
	NoJumpFix  bool // a jump commit "succeeds" but leaves OUTPUT as it was
}

func (r *listingRunner) RunIn(ctx context.Context, dir string, env map[string]string, name string, args ...string) (proc.Result, error) {
	argv := strings.Join(args, " ")
	for _, c := range []struct{ probe, out string }{{"ip6tables -S OUTPUT", r.Out6}, {"iptables -S OUTPUT", r.Out4}} {
		if strings.Contains(argv, c.probe) && c.out != "" {
			r.Calls = append(r.Calls, proc.Call{Name: name, Args: args})
			return proc.Result{Stdout: c.out}, nil
		}
	}
	for _, c := range []struct{ probe, out string }{{"ip6tables -S LEVER_EGRESS", r.V6}, {"iptables -S LEVER_EGRESS", r.V4}} {
		if strings.Contains(argv, c.probe) {
			r.Calls = append(r.Calls, proc.Call{Name: name, Args: args})
			if c.out == "" {
				return proc.Result{Code: 1}, errors.New("no chain")
			}
			return proc.Result{Stdout: c.out}, nil
		}
	}
	return r.FakeRunner.RunIn(ctx, dir, env, name, args...)
}

func (r *listingRunner) Run(ctx context.Context, env map[string]string, name string, args ...string) (proc.Result, error) {
	return r.RunIn(ctx, "", env, name, args...)
}

func (r *listingRunner) RunStdin(ctx context.Context, stdin io.Reader, env map[string]string, name string, args ...string) (proc.Result, error) {
	in, _ := io.ReadAll(stdin)
	// A jump commit leaves that family's OUTPUT with the jump first, as
	// the real one does (unless NoJumpFix keeps it as it was).
	if argv := strings.Join(args, " "); strings.Contains(string(in), "-I OUTPUT 1 ") && !r.NoJumpFix {
		if strings.Contains(argv, "exec ip6tables-restore") {
			r.Out6 = jumpListing
		} else if strings.Contains(argv, "exec iptables-restore") {
			r.Out4 = jumpListing
		}
	}
	if r.FailV6 && strings.Contains(strings.Join(args, " "), "exec ip6tables-restore") && strings.Contains(string(in), ":LEVER_EGRESS ") {
		r.Calls = append(r.Calls, proc.Call{Name: name, Args: args, Stdin: string(in)})
		return proc.Result{Code: 1}, errors.New("ip6tables-restore: boom")
	}
	return r.FakeRunner.RunStdin(ctx, strings.NewReader(string(in)), env, name, args...)
}

func newListingRunner(v4, v6 string) *listingRunner {
	r := &listingRunner{FakeRunner: proc.NewFakeRunner(), V4: v4, V6: v6}
	scriptFirewall(r.FakeRunner)
	return r
}

// A closed posture that reached only ONE family (v4 closed, v6 open or
// absent) is not "already closed": the next closed apply must rebuild both,
// not take the I2 skip and leave v6 open forever.
func TestApplyEgressDoesNotSkipAHalfClosedPosture(t *testing.T) {
	for name, v6 := range map[string]string{"v6 chain open": "-N LEVER_EGRESS\n-A LEVER_EGRESS -d fd07::fe/128 -j DROP\n", "v6 chain absent": ""} {
		t.Run(name, func(t *testing.T) {
			r := newListingRunner(backendtest.ClosedChain, v6)
			g := orbGuest(r, "lever-jail")
			resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "fd07::fe", nil }
			_, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, true)
			if err != nil || !rebuilt {
				t.Fatalf("rebuilt=%v err=%v; a half-closed posture must be rebuilt", rebuilt, err)
			}
			if bins, _ := backendtest.RestoreCommits(r.FakeRunner); len(bins) != 2 {
				t.Fatalf("want both families committed, got %v", bins)
			}
		})
	}
}

// The IPv6 commit fails. Nothing is committed (v6 goes first), the error
// says so, and a re-apply rebuilds.
func TestApplyEgressV6CommitFailureThenReapplyRebuilds(t *testing.T) {
	r := newListingRunner("", "")
	r.FailV6 = true
	g := orbGuest(r, "lever-jail")
	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "fd07::fe", nil }
	_, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, true)
	if err == nil || rebuilt || !strings.Contains(err.Error(), "nothing was committed") {
		t.Fatalf("rebuilt=%v err=%v; want a failure that says nothing was committed", rebuilt, err)
	}
	if bins, _ := backendtest.RestoreCommits(r.FakeRunner); len(bins) != 1 || bins[0] != "ip6tables-restore" {
		t.Fatalf("only the (failed) IPv6 commit may have been attempted — the IPv4 closed marker must not land; attempts %v", bins)
	}
	// Even had v4 landed, v6 is not closed, so the re-apply is not skipped.
	r.V4, r.FailV6, r.Calls = backendtest.ClosedChain, false, nil
	if _, _, rebuilt, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, true); err != nil || !rebuilt {
		t.Fatalf("re-apply: rebuilt=%v err=%v; want a rebuild", rebuilt, err)
	}
	backendtest.AssertAtomicCommitOrder(t, r.FakeRunner)
}

// Under an OPEN (or absent) chain nothing lever wrote blocks DNS, so a
// failed resolve is a real fault: no fallback to the chain's old alias.
func TestApplyEgressNoAliasFallbackUnderAnOpenChain(t *testing.T) {
	open4 := "-N LEVER_EGRESS\n-A LEVER_EGRESS -d 0.250.250.254/32 -p tcp -m tcp --dport 8443 -j ACCEPT\n-A LEVER_EGRESS -d 0.250.250.254/32 -j DROP\n"
	r := newListingRunner(open4, "")
	g := orbGuest(r, "lever-jail")
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns broken") }
	if _, _, _, err := g.ApplyEgress(context.Background(), resolve, nil, []int{8443}, false); err == nil || !strings.Contains(err.Error(), "dns broken") {
		t.Fatalf("want the resolve failure, got %v", err)
	}
	if bins, _ := backendtest.RestoreCommits(r.FakeRunner); len(bins) != 0 {
		t.Fatalf("nothing may be committed, got %v", bins)
	}
}

// The fallback reads each family's alias from ITS OWN chain, and only an
// address of that family.
func TestLiveAliasFallbackPerFamily(t *testing.T) {
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns blocked") }
	commits := func(r *listingRunner) (v4, v6 string) {
		bins, inputs := backendtest.RestoreCommits(r.FakeRunner)
		for i, b := range bins {
			if b == "iptables-restore" {
				v4 = inputs[i]
			} else {
				v6 = inputs[i]
			}
		}
		return v4, v6
	}

	// Both chains closed, each naming its own alias: the v6 commit carries
	// the v6 alias from ip6tables (not dropped, not read from iptables).
	r := newListingRunner(backendtest.ClosedChain, backendtest.ClosedChain6)
	if _, v6, _, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	} else if v6 != "fd07::fe" {
		t.Fatalf("returned v6 alias %q, want fd07::fe from the ip6tables chain", v6)
	}
	v4in, v6in := commits(r)
	if !strings.Contains(v6in, "-d fd07::fe -j DROP") || strings.Contains(v6in, "0.250.250.254") {
		t.Fatalf("v6 commit must use the ip6tables alias:\n%s", v6in)
	}
	if !strings.Contains(v4in, "-d 0.250.250.254 -j DROP") {
		t.Fatalf("v4 commit must use the iptables alias:\n%s", v4in)
	}

	// An ip6tables chain naming an IPv4 address (a corrupt or foreign chain)
	// yields no v6 alias: a v4 address must never reach the v6 ruleset.
	bad6 := "-N LEVER_EGRESS\n-A LEVER_EGRESS -d 10.9.9.9/32 -p tcp -m tcp --dport 8443 -j ACCEPT\n-A LEVER_EGRESS -j DROP\n"
	r = newListingRunner(backendtest.ClosedChain, bad6)
	if _, v6, _, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false); err != nil {
		t.Fatalf("ApplyEgress: %v", err)
	} else if v6 != "" {
		t.Fatalf("v6 alias %q read from an ip6tables chain naming an IPv4 address", v6)
	}
	if _, v6in := commits(r); strings.Contains(v6in, "10.9.9.9") {
		t.Fatalf("a v4 address reached the v6 ruleset:\n%s", v6in)
	}
}

// The fallback keys on the IPv4 chain being closed (the guest resolves over
// IPv4). v4 closed + v6 open heals from the live aliases; v6 closed + v4
// open (a closed apply whose IPv4 commit failed) blocks no IPv4 DNS, so a
// failed lookup there is a real fault and nothing is committed.
func TestAliasFallbackHalfClosedStates(t *testing.T) {
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns blocked") }
	open4 := "-N LEVER_EGRESS\n-A LEVER_EGRESS -d 0.250.250.254/32 -p tcp -m tcp --dport 8443 -j ACCEPT\n-A LEVER_EGRESS -d 0.250.250.254/32 -j DROP\n"
	open6 := "-N LEVER_EGRESS\n-A LEVER_EGRESS -d fd07::fe/128 -p tcp -m tcp --dport 8443 -j ACCEPT\n-A LEVER_EGRESS -d fd07::fe/128 -j DROP\n"

	r := newListingRunner(backendtest.ClosedChain, open6)
	v4, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false)
	if err != nil || !rebuilt || v4 != "0.250.250.254" {
		t.Fatalf("v4 closed + v6 open: v4=%q rebuilt=%v err=%v; want a rebuild from the live alias", v4, rebuilt, err)
	}
	backendtest.AssertAtomicCommitOrder(t, r.FakeRunner)

	r = newListingRunner(open4, backendtest.ClosedChain6)
	if _, _, _, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, true); err == nil || !strings.Contains(err.Error(), "dns blocked") {
		t.Fatalf("v6 closed + v4 open: want the resolve failure, got %v", err)
	}
	if bins, _ := backendtest.RestoreCommits(r.FakeRunner); len(bins) != 0 {
		t.Fatalf("v6 closed + v4 open: nothing may be committed, got %v", bins)
	}
}

// The re-apply skip for a live closed posture holds only for a chain that is
// exactly the closed ruleset: a rule added or removed by hand, or a port the
// config now allows, is rebuilt, with the alias read back from the live
// chain when the closed chain blocks the lookup.
func TestApplyEgressRebuildsAClosedChainThatDiffers(t *testing.T) {
	resolve := func(context.Context) (string, string, error) { return "", "", errors.New("dns blocked") }
	cases := map[string]struct {
		v4    string
		ports []int
	}{
		"accept added":   {strings.Replace(backendtest.ClosedChain, "-A LEVER_EGRESS -d 127.0.0.0/8 -o lo -j ACCEPT\n", "-A LEVER_EGRESS -d 127.0.0.0/8 -o lo -j ACCEPT\n-A LEVER_EGRESS -d 1.2.3.4/32 -j ACCEPT\n", 1), []int{8443}},
		"drop removed":   {strings.Replace(backendtest.ClosedChain, "-A LEVER_EGRESS -d 10.0.0.0/8 -j DROP\n", "", 1), []int{8443}},
		"port added":     {backendtest.ClosedChain, []int{8443, 9000}},
		"port withdrawn": {backendtest.ClosedChain, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newListingRunner(c.v4, backendtest.ClosedChain6)
			v4, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, c.ports, true)
			if err != nil || !rebuilt || v4 != backendtest.HostAliasV4 {
				t.Fatalf("v4=%q rebuilt=%v err=%v; want a rebuild from the live alias", v4, rebuilt, err)
			}
			backendtest.AssertAtomicCommitOrder(t, r.FakeRunner)
			if got, want := committedV4(t, r.FakeRunner), egress.RestoreInput(egress.BuildRules(backendtest.HostAliasV4, backendtest.HostAliasV6, c.ports, true), egress.IPv4); got != want {
				t.Fatalf("committed:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// The chain and the OUTPUT jump are ensured before the skip, so a closed
// chain that OUTPUT no longer jumps to is never left that way.
func TestApplyEgressEnsuresTheJumpBeforeTheClosedSkip(t *testing.T) {
	r := newListingRunner(backendtest.ClosedChain, backendtest.ClosedChain6)
	if _, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), noopResolve(t), nil, []int{8443}, true); err != nil || rebuilt {
		t.Fatalf("rebuilt=%v err=%v; want the skip", rebuilt, err)
	}
	for _, bin := range []string{"iptables", "ip6tables"} {
		if !r.Called(proc.ArgvContains(bin + " -S OUTPUT")) {
			t.Errorf("%s: the OUTPUT jump was not checked on the skip path", bin)
		}
	}
}

// A rule ahead of the jump (here an ACCEPT, which would let every packet
// past the lever chain) is fixed on the skip path too: every copy of the
// jump is deleted and one inserted first, in ONE commit per family, and
// the other OUTPUT rules are left alone. An OUTPUT already right is not
// touched.
func TestApplyEgressMakesTheJumpFirst(t *testing.T) {
	bypassed := "-P OUTPUT ACCEPT\n-A OUTPUT -j ACCEPT\n-A OUTPUT -j LEVER_EGRESS\n-A OUTPUT -o eth0 -j LEVER_EGRESS\n-A OUTPUT -j LEVER_EGRESS\n"
	r := newListingRunner(backendtest.ClosedChain, backendtest.ClosedChain6)
	r.Out4, r.Out6 = bypassed, jumpListing
	if _, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), noopResolve(t), nil, []int{8443}, true); err != nil || rebuilt {
		t.Fatalf("rebuilt=%v err=%v; want the chain skip", rebuilt, err)
	}
	bins, inputs := backendtest.JumpCommits(r.FakeRunner)
	if len(bins) != 1 || bins[0] != "iptables-restore" {
		t.Fatalf("want one IPv4 jump commit and none for the IPv6 OUTPUT already right, got %v", bins)
	}
	want := "*filter\n-D OUTPUT -j LEVER_EGRESS\n-D OUTPUT -j LEVER_EGRESS\n-I OUTPUT 1 -j LEVER_EGRESS\nCOMMIT\n"
	if inputs[0] != want {
		t.Fatalf("jump commit:\n%s\nwant:\n%s", inputs[0], want)
	}
	for _, c := range r.Calls {
		if a := c.Argv(); strings.Contains(a, "-D OUTPUT") || strings.Contains(a, "-I OUTPUT") || strings.Contains(a, "-A OUTPUT") {
			t.Fatalf("OUTPUT changed outside the one commit: %s", a)
		}
	}
	// The repair is read back.
	n := 0
	for _, c := range r.Calls {
		if strings.Contains(c.Argv(), "lever-jail iptables -S OUTPUT") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("IPv4 OUTPUT read %d times, want 2 (before and after the repair)", n)
	}
}

// A fresh guest: OUTPUT has no jump; one is inserted first in each family,
// before either chain commit.
func TestApplyEgressInsertsTheJumpOnAFreshGuest(t *testing.T) {
	r := newListingRunner("", "")
	r.Out4, r.Out6 = "-P OUTPUT ACCEPT\n", "-P OUTPUT ACCEPT\n"
	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "fd07::fe", nil }
	if _, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false); err != nil || !rebuilt {
		t.Fatalf("rebuilt=%v err=%v", rebuilt, err)
	}
	bins, inputs := backendtest.JumpCommits(r.FakeRunner)
	if len(bins) != 2 || bins[0] != "iptables-restore" || bins[1] != "ip6tables-restore" {
		t.Fatalf("want one jump commit per family, got %v", bins)
	}
	for _, in := range inputs {
		if in != "*filter\n-I OUTPUT 1 -j LEVER_EGRESS\nCOMMIT\n" {
			t.Fatalf("jump commit:\n%s", in)
		}
	}
	first := r.CallIndex(func(c proc.Call) bool { return strings.Contains(c.Stdin, ":LEVER_EGRESS ") })
	last := -1
	for i, c := range r.Calls {
		if strings.Contains(c.Stdin, "-I OUTPUT 1 ") {
			last = i
		}
	}
	if first < 0 || last > first {
		t.Fatalf("the jumps (last at %d) must be placed before the first chain commit (%d)", last, first)
	}
}

// A jump commit that succeeds without leaving the jump first fails the
// apply, naming what OUTPUT holds, before any chain commit.
func TestApplyEgressFailsWhenTheJumpRepairDidNotTake(t *testing.T) {
	r := newListingRunner("", "")
	r.Out4, r.Out6, r.NoJumpFix = "-P OUTPUT ACCEPT\n-A OUTPUT -j ACCEPT\n", jumpListing, true
	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "", nil }
	_, _, rebuilt, err := orbGuest(r, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false)
	if err == nil || rebuilt || !strings.Contains(err.Error(), "still not OUTPUT's first") || !strings.Contains(err.Error(), "-A OUTPUT -j ACCEPT") {
		t.Fatalf("rebuilt=%v err=%v", rebuilt, err)
	}
	if bins, _ := backendtest.RestoreCommits(r.FakeRunner); len(bins) != 0 {
		t.Fatalf("a chain commit followed a failed repair: %v", bins)
	}
}

// A failed jump commit fails the apply before anything else: the chain
// stays as it was, and OUTPUT too (the commit is all or nothing).
func TestApplyEgressFailedJumpCommitFails(t *testing.T) {
	f := &listingRunner{FakeRunner: proc.NewFakeRunner()}
	f.Script("orb -u root -m lever-jail iptables", proc.Result{})
	f.Script("orb -u root -m lever-jail ip6tables", proc.Result{})
	resolve := func(context.Context) (string, string, error) { return "0.250.250.254", "", nil }
	_, _, rebuilt, err := orbGuest(f, "lever-jail").ApplyEgress(context.Background(), resolve, nil, []int{8443}, false)
	if err == nil || rebuilt || !strings.Contains(err.Error(), "first rule") {
		t.Fatalf("rebuilt=%v err=%v; want the jump commit failure", rebuilt, err)
	}
	if bins, _ := backendtest.RestoreCommits(f.FakeRunner); len(bins) != 0 {
		t.Fatalf("no chain commit may follow a failed jump commit, got %v", bins)
	}
}

func TestSafeListingIsBoundedAndInert(t *testing.T) {
	out := "-P OUTPUT ACCEPT\n\x1b]0;owned\x07" + strings.Repeat("r", 1<<16) + "\n" + strings.Repeat("-A OUTPUT -j ACCEPT\n", 1000)
	got := safeListing(out)
	lines := strings.Split(got, "\n")
	if len(lines) != reportLinesMax+1 || !strings.HasPrefix(lines[len(lines)-1], "and 986 more") || len(got) > 64<<10 || strings.ContainsAny(got, "\x1b\x07") {
		t.Fatalf("%d lines, %d bytes, last %q", len(lines), len(got), lines[len(lines)-1])
	}
	if got := safeListing("-P OUTPUT ACCEPT\n-A OUTPUT -j LEVER_EGRESS\n"); got != "-P OUTPUT ACCEPT\n-A OUTPUT -j LEVER_EGRESS" {
		t.Fatalf("short listing = %q", got)
	}
}
