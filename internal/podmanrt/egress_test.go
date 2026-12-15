package podmanrt

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/egress"
)

var testBrokerAddr = netip.MustParseAddrPort("192.168.5.2:8443")

// sealSteps is the sealing between init and start, and the check after.
var sealSteps = []string{"inspect", "seal4", "seal6", "readback4", "readback6", "inspect"}

func closedRuntime(t *testing.T) (*Runtime, *fakeGuest, *mountStub) {
	t.Helper()
	r, g, m := verbRuntime(t)
	r.c.Broker = testBrokerAddr
	return r, g, m
}

func startClosed(r *Runtime, name string) error {
	return r.StartShaped(context.Background(), startOpts(name), KindSpawned, Shape{EgressClosed: true})
}

func TestClosedStartSealsBetweenInitAndStart(t *testing.T) {
	r, g, _ := closedRuntime(t)
	if err := startClosed(r, "s-aaaaaa"); err != nil {
		t.Fatal(err)
	}
	want := slices.Concat([]string{"ps", "resolve", "ensure-home", "stage-start", "create", "init"}, sealSteps, []string{"start", "inspect"})
	if got := g.steps(); !slices.Equal(got, want) {
		t.Fatalf("steps = %q\nwant    %q", got, want)
	}
	if rec := mustRecord(t, r, "s-aaaaaa"); rec.Egress != EgressClosed {
		t.Fatalf("record = %+v", rec)
	}
	for step, fam := range map[string]egress.Family{"seal4": egress.IPv4, "seal6": egress.IPv6} {
		in, err := egress.ContainerRestoreInput(testBrokerAddr, fam)
		if err != nil {
			t.Fatal(err)
		}
		c := g.callsOf(step)[0]
		argv := []string{"podman", "unshare", "nsenter", "-t", "4242", "-n", "--", "/usr/sbin/" + fam.RestoreBinary()}
		if c.stdin != in || !slices.Equal(c.argv, argv) {
			t.Errorf("%s = %q stdin %q", step, c.argv, c.stdin)
		}
	}
}

// Every failure of the sealing, a read-back that differs included, removes
// the container before podman start.
func TestClosedStartFailurePoints(t *testing.T) {
	for name, tc := range map[string]struct {
		break_  func(r *Runtime, g *fakeGuest)
		started bool
	}{
		"no pid":          {break_: func(_ *Runtime, g *fakeGuest) { g.fail["inspect"] = 1 }},
		"not initialized": {break_: func(_ *Runtime, g *fakeGuest) { g.pids = []string{"0"} }},
		"v4 install":      {break_: func(_ *Runtime, g *fakeGuest) { g.fail["seal4"] = 1 }},
		"v6 install":      {break_: func(_ *Runtime, g *fakeGuest) { g.fail["seal6"] = 1 }},
		"v4 read":         {break_: func(_ *Runtime, g *fakeGuest) { g.fail["readback4"] = 1 }},
		"v6 read":         {break_: func(_ *Runtime, g *fakeGuest) { g.fail["readback6"] = 1 }},
		"v4 not applied": {break_: func(_ *Runtime, g *fakeGuest) {
			g.rules4 = "-P INPUT ACCEPT\n-P FORWARD ACCEPT\n-P OUTPUT ACCEPT\n"
		}},
		"v6 not applied": {break_: func(_ *Runtime, g *fakeGuest) {
			g.rules6 = "-P INPUT ACCEPT\n-P FORWARD ACCEPT\n-P OUTPUT ACCEPT\n"
		}},
		"pid changed before start": {break_: func(_ *Runtime, g *fakeGuest) { g.pids = []string{"4242", "4243"} }},
		// podman start runs an init that died again, in a new namespace.
		"pid changed by start": {break_: func(_ *Runtime, g *fakeGuest) { g.pids = []string{"4242", "4242", "4243"} }, started: true},
		"gone after start":     {break_: func(_ *Runtime, g *fakeGuest) { g.pids = []string{"4242", "4242", "0"} }, started: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, g, _ := closedRuntime(t)
			tc.break_(r, g)
			if err := startClosed(r, "s-aaaaaa"); !errors.Is(err, ErrEgressNotSealed) {
				t.Fatalf("start = %v", err)
			}
			if got := slices.Contains(g.steps(), "start"); got != tc.started {
				t.Fatalf("podman start ran = %v: %q", got, g.steps())
			}
			if len(g.containers) != 0 {
				t.Fatalf("a container was left: %+v", g.containers)
			}
			noRecord(t, r, "s-aaaaaa")
		})
	}
}

// With no broker address, with a subscription token or for the manager there
// is no closed start, and the guest is not touched.
func TestClosedStartRefusals(t *testing.T) {
	r, g, _ := closedRuntime(t)
	r.c.Broker = netip.AddrPort{}
	if err := startClosed(r, "s-aaaaaa"); !errors.Is(err, ErrEgressNotSealed) {
		t.Fatalf("no broker address: %v", err)
	}
	r.c.Broker = testBrokerAddr
	o := startOpts("s-aaaaaa")
	o.APIKey = false
	if err := r.StartShaped(context.Background(), o, KindSpawned, Shape{EgressClosed: true}); err == nil || !strings.Contains(err.Error(), "api-key") {
		t.Fatalf("subscription: %v", err)
	}
	if len(g.calls) != 0 {
		t.Fatalf("guest calls: %q", g.steps())
	}
	noRecord(t, r, "s-aaaaaa")
	for _, mut := range []func(*Record){
		func(rec *Record) { rec.Egress = "open" },
		func(rec *Record) {
			rec.Egress, rec.Kind, rec.Workspace = EgressClosed, KindManager, managerWorkspace
		},
	} {
		rec := testRecord("worker")
		mut(&rec)
		if err := rec.check(); err == nil {
			t.Errorf("accepted %+v", rec)
		}
	}
}

// Each start makes a new network namespace: a resume after a suspend, a
// stop or a crash seals it again.
func TestClosedResumeSealsAgain(t *testing.T) {
	r, g, _ := closedRuntime(t)
	ctx := context.Background()
	if err := startClosed(r, "s-aaaaaa"); err != nil {
		t.Fatal(err)
	}
	for name, halt := range map[string]func() error{
		"suspend": func() error { return r.Suspend(ctx, "s-aaaaaa", "") },
		"stop":    func() error { return r.Stop(ctx, "s-aaaaaa", "") },
		"crash":   func() error { g.containers["proj--s-aaaaaa"].state = "exited"; return nil },
	} {
		if err := halt(); err != nil {
			t.Fatal(err)
		}
		g.reset()
		if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		steps := g.steps()
		i := slices.Index(steps, "init")
		if i < 0 || !slices.Equal(steps[i+1:], slices.Concat(sealSteps, []string{"start", "inspect"})) {
			t.Errorf("%s: steps %q", name, steps)
		}
	}
	// A resume whose rules fail leaves the record and no container.
	if err := r.Suspend(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	g.fail["seal6"] = 1
	if err := r.Resume(ctx, "s-aaaaaa", ""); !errors.Is(err, ErrEgressNotSealed) {
		t.Fatalf("resume = %v", err)
	}
	if rec := mustRecord(t, r, "s-aaaaaa"); rec.Desired != DesiredSuspended || rec.Egress != EgressClosed || len(g.containers) != 0 {
		t.Fatalf("record %+v, containers %v", rec, g.containers)
	}
}

// A record written before the field loads and starts as it did; CloseEgress
// tightens it for its next start, and nothing opens it again.
func TestCloseEgress(t *testing.T) {
	r, g, _ := closedRuntime(t)
	ctx := context.Background()
	if err := writeRaw(r.c.Store, `{"version":1,"migration":"done","agents":[{"name":"s-aaaaaa","id":"0123456789abcdef0123456789abcdef","kind":"spawned","image":"i:1","workspace":"s/s-aaaaaa","mounts":[],"env":{},"llm_auth":"api-key","desired":"suspended","next_start":"continue","created_at":"2026-12-12T10:00:00Z"}]}`); err != nil {
		t.Fatal(err)
	}
	if closed, _, err := r.EgressState("s-aaaaaa", ""); err != nil || closed {
		t.Fatalf("old record closed = %v, %v", closed, err)
	}
	if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(g.steps(), "seal4") {
		t.Fatal("an old record was sealed")
	}
	if err := r.CloseEgress("s-aaaaaa"); err != nil {
		t.Fatal(err)
	}
	// The running container is still the open one: never called sealed.
	if closed, sealed, err := r.EgressState("s-aaaaaa", g.containers["proj--s-aaaaaa"].id); err != nil || !closed || sealed {
		t.Fatalf("closed = %v, sealed = %v, %v", closed, sealed, err)
	}
	if err := r.Suspend(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(g.steps(), "seal4") {
		t.Fatal("not sealed at the next start")
	}
	if err := r.CloseEgress("nobody"); !errors.Is(err, ErrNoRecord) {
		t.Fatalf("no record: %v", err)
	}
	// An agent on a subscription token could not work closed: refused, so
	// its resume is refused, rather than started open.
	o := startOpts("sub")
	o.APIKey = false
	if err := r.Start(ctx, o); err != nil {
		t.Fatal(err)
	}
	if err := r.CloseEgress("sub"); err == nil || mustRecord(t, r, "sub").Egress != "" {
		t.Fatalf("subscription: %v", err)
	}
}

// A running container of a closed record is accepted only with its rules
// read back there and then. One without them is force-removed and started
// again, sealed.
func TestResumeProvesARunningClosedContainer(t *testing.T) {
	ctx := context.Background()
	proof := []string{"inspect", "readback4", "readback6", "inspect"}
	t.Run("sealed", func(t *testing.T) {
		r, g, _ := closedRuntime(t)
		if err := startClosed(r, "s-aaaaaa"); err != nil {
			t.Fatal(err)
		}
		id := g.containers["proj--s-aaaaaa"].id
		if _, sealed, err := r.EgressState("s-aaaaaa", id); err != nil || !sealed {
			t.Fatalf("after its start: sealed = %v, %v", sealed, err)
		}
		g.reset()
		if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
			t.Fatal(err)
		}
		if got := g.steps(); !slices.Equal(got, append([]string{"ps"}, proof...)) {
			t.Fatalf("steps %q", got)
		}
	})
	t.Run("the rules are gone", func(t *testing.T) {
		r, g, _ := closedRuntime(t)
		if err := startClosed(r, "s-aaaaaa"); err != nil {
			t.Fatal(err)
		}
		old := g.containers["proj--s-aaaaaa"].id
		g.installed = map[string]string{}
		g.reset()
		if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
			t.Fatal(err)
		}
		if now := g.containers["proj--s-aaaaaa"]; now == nil || now.id == old || len(g.callsOf("rm-force")) != 1 || len(g.callsOf("seal6")) != 1 {
			t.Fatalf("not started again: %+v, %q", now, g.steps())
		}
		if _, sealed, _ := r.EgressState("s-aaaaaa", old); sealed {
			t.Fatal("the removed container still counts as sealed")
		}
	})
	t.Run("running open when its record was closed", func(t *testing.T) {
		r, g, _ := closedRuntime(t)
		if err := r.StartShaped(ctx, startOpts("s-aaaaaa"), KindSpawned, Shape{}); err != nil {
			t.Fatal(err)
		}
		if err := r.CloseEgress("s-aaaaaa"); err != nil {
			t.Fatal(err)
		}
		if err := r.Resume(ctx, "s-aaaaaa", ""); err != nil {
			t.Fatal(err)
		}
		if _, sealed, err := r.EgressState("s-aaaaaa", g.containers["proj--s-aaaaaa"].id); err != nil || !sealed {
			t.Fatalf("sealed = %v, %v: %q", sealed, err, g.steps())
		}
	})
	// The scenario of a start whose last check found a new first process
	// and whose removal failed: the container lives on, unsealed.
	for name, stuck := range map[string]func(*fakeGuest){
		"rm fails":    func(g *fakeGuest) { g.fail["rm-force"] = 1 },
		"rm did none": func(g *fakeGuest) { g.keepAfterRm = true },
	} {
		t.Run("it cannot be removed: "+name, func(t *testing.T) {
			r, g, _ := closedRuntime(t)
			g.pids = []string{"4242", "4242", "4243"}
			stuck(g)
			if err := startClosed(r, "s-aaaaaa"); !errors.Is(err, ErrEgressNotSealed) {
				t.Fatalf("start = %v", err)
			}
			c := g.containers["proj--s-aaaaaa"]
			if c == nil {
				t.Fatal("the scenario needs a container left behind")
			}
			g.installed = map[string]string{}
			if err := r.Resume(ctx, "s-aaaaaa", ""); !errors.Is(err, ErrEgressNotSealed) {
				t.Fatalf("resume = %v", err)
			}
			if closed, sealed, err := r.EgressState("s-aaaaaa", c.id); err != nil || !closed || sealed {
				t.Fatalf("closed = %v, sealed = %v, %v", closed, sealed, err)
			}
		})
	}
	// Nothing is removed when there is no broker address to compare with.
	t.Run("no broker address", func(t *testing.T) {
		r, g, _ := closedRuntime(t)
		if err := startClosed(r, "s-aaaaaa"); err != nil {
			t.Fatal(err)
		}
		r.c.Broker = netip.AddrPort{}
		if err := r.Resume(ctx, "s-aaaaaa", ""); !errors.Is(err, ErrEgressNotSealed) || len(g.containers) != 1 {
			t.Fatalf("%v, containers %v", err, g.containers)
		}
	})
}

// A closed agent's container has no capability, not even to give a process
// that becomes root; an open one keeps podman's defaults.
func TestClosedContainerDropsEveryCapability(t *testing.T) {
	r, g, _ := closedRuntime(t)
	if err := startClosed(r, "s-aaaaaa"); err != nil {
		t.Fatal(err)
	}
	if err := r.StartShaped(context.Background(), startOpts("s-bbbbbb"), KindSpawned, Shape{}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		if argv := g.callsOf("create")[i].argv; slices.Contains(argv, "--cap-drop=all") != want {
			t.Errorf("create %d: %q", i, argv)
		}
	}
}
