package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/jail"
	"github.com/stevegeek/lever/internal/state"
)

func TestCheckScionConfig(t *testing.T) {
	listing := func(agents ...agentrt.Agent) agentLister {
		return func(context.Context, string) ([]agentrt.Agent, error) { return agents, nil }
	}
	inspectOf := func(m map[string][]jail.Mount) mountInspector {
		return func(_ context.Context, ref string) ([]jail.Mount, error) {
			mounts, ok := m[ref]
			if !ok {
				return nil, fmt.Errorf("inspect %s: %w", ref, jail.ErrNoContainer)
			}
			return mounts, nil
		}
	}
	// probeOf reports each target in writable as read-write, whatever podman
	// listed: the guest-side view is the one that counts.
	probeOf := func(err error, writable ...string) liveMountChecker {
		return func(_ context.Context, _ string, want []jail.LiveMount) ([]jail.LiveMountProblem, error) {
			if err != nil {
				return nil, err
			}
			var out []jail.LiveMountProblem
			for _, w := range want {
				for _, x := range writable {
					if w.Target == x {
						out = append(out, jail.LiveMountProblem{Target: w.Target, Reason: jail.LiveMountWritable})
					}
				}
			}
			return out, nil
		}
	}
	held := func() (bool, error) { return true, nil }
	mgr := listing(agentrt.Agent{Slug: "assistant", Phase: "running", ContainerStatus: "Up 3 hours", ContainerID: "cm"})
	ws := jail.Mount{Source: "/lever", Destination: "/workspace", RW: true}
	ro := jail.Mount{Source: "/lever/.scion", Destination: "/workspace/.scion"}
	for _, c := range []struct {
		label      string
		tier       func() (bool, error)
		list       agentLister
		inspect    mountInspector
		probe      liveMountChecker
		ok, warn   bool
		wantDetail string
		wantFix    string
	}{
		{"held", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(nil), true, false, ".scion mounted read-only in \"assistant\" (checked live", ""},
		{"tier not empty", func() (bool, error) {
			return true, errors.New("config: /t/.scion/templates holds \"lever\": scion's broker reads it")
		}, mgr,
			inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(nil), false, false, `holds "lever"`, "move what it names out of the tree"},
		{"no .scion yet", func() (bool, error) { return false, nil }, mgr, inspectOf(nil), probeOf(nil), true, false, "no .scion in the tree yet", ""},
		{"not mounted", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws}}), probeOf(nil), false, false,
			".scion not mounted read-only: the agent can write it", "lever up --fresh"},
		{"mounted read-write", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, {Source: "/lever/.scion", Destination: "/workspace/.scion", RW: true}}}), probeOf(nil), false, false,
			".scion mounted read-write", "lever up --fresh"},
		{"from elsewhere", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, {Source: "/tmp/cfg", Destination: "/workspace/.scion"}}}), probeOf(nil), false, false,
			".scion mounted from another source", "lever up --fresh"},
		// podman lists it read-only, the kernel says otherwise.
		{"writable live", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(nil, "/workspace/.scion"), false, false,
			".scion mounted read-write", "lever up --fresh"},
		{"foreign namespace", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(jail.ErrForeignNamespace), false, false, "mount namespace made inside the container", "compromised"},
		{"probe cannot run", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(errors.New("cannot read")), true, true, "live check could not run", "re-run doctor"},
		{"probe not wired", held, mgr, inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), nil, true, true, "live check is not wired", "wiring gap"},
		{"stopped", held, listing(agentrt.Agent{Slug: "assistant", Phase: "suspended", ContainerStatus: "Exited (0)", ContainerID: "cm"}),
			inspectOf(map[string][]jail.Mount{"cm": {ws, ro}}), probeOf(nil), true, true, "live check did not run", "lever up"},
		{"no record", held, listing(), inspectOf(nil), probeOf(nil), true, false, "not checked (no manager record)", ""},
		{"no container", held, mgr, inspectOf(nil), probeOf(nil), true, false, "not checked (no manager container)", ""},
		{"list fails", held, func(context.Context, string) ([]agentrt.Agent, error) { return nil, errors.New("hub down") }, inspectOf(nil), probeOf(nil), true, false, "not checked", ""},
		{"nil probes", held, nil, nil, nil, true, false, "not checked", ""},
	} {
		r := checkScionConfig(context.Background(), "/lever", "assistant", nil, c.tier, c.list, c.inspect, c.probe)
		if r.name != "scion project config" {
			t.Fatalf("%s: name %q", c.label, r.name)
		}
		if r.ok != c.ok {
			t.Errorf("%s: ok=%v, want %v (%+v)", c.label, r.ok, c.ok, r)
		}
		if c.warn && r.fix == "" {
			t.Errorf("%s: a check that did not run must warn: %+v", c.label, r)
		}
		if !c.ok && !c.warn && r.fix == "" {
			t.Errorf("%s: a failure needs a fix: %+v", c.label, r)
		}
		if !strings.Contains(r.detail, c.wantDetail) {
			t.Errorf("%s: detail %q should mention %q", c.label, r.detail, c.wantDetail)
		}
		if !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: fix %q should mention %q", c.label, r.fix, c.wantFix)
		}
	}
}

// While a worker that mounted .scion is on record the row fails, whatever
// the tier and the manager's mount say, and names apply as the way out.
func TestCheckScionConfigLatched(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	latched := func() error { return brokerctl.ScionConfigLatched(st) }
	held := func() (bool, error) { return true, nil }
	if r := checkScionConfig(context.Background(), "/lever", "assistant", latched, held, nil, nil, nil); !r.ok {
		t.Fatalf("no latch: %+v", r)
	}
	if err := st.SaveScionConfigBreach(state.ScionConfigBreach{Worker: "w1\x1b[2J", Mounts: []string{"/workspace"}}); err != nil {
		t.Fatal(err)
	}
	r := checkScionConfig(context.Background(), "/lever", "assistant", latched, held, nil, nil, nil)
	if r.ok || !strings.Contains(r.detail, "mounted scion's project configuration") || !strings.Contains(r.fix, "lever apply") {
		t.Fatalf("latched: %+v", r)
	}
	if strings.Contains(r.detail, "\x1b") {
		t.Fatalf("the detail carries a worker name's escape: %q", r.detail)
	}
}
