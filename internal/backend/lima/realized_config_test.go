package lima

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/backend/backendtest"
	"github.com/stevegeek/lever/v2/internal/backend/common"
	"github.com/stevegeek/lever/v2/internal/proc"
)

// matchingRealizedConfigJSON returns a `limactl list --json <vm>` line (a
// single NDJSON object whose "config" key holds the merged LimaYAML) whose
// containment fields exactly match what template.go renders for projectTree.
func matchingRealizedConfigJSON(vm, projectTree string) string {
	return `{"name":"` + vm + `","status":"Running","config":{` +
		`"mounts":[{"location":"` + projectTree + `","mountPoint":"/lever","writable":true}],` +
		`"portForwards":[` +
		`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
		`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
		`],` +
		`"containerd":{"system":false,"user":false}` +
		`}}`
}

func scriptRealizedConfig(f *proc.FakeRunner, vm, json string) {
	f.Script("limactl list --json "+vm, proc.Result{Stdout: json + "\n"})
}

const configDriftMsg = "mismatched containment config"

func TestVerifyRealizedConfigAcceptsMatch(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptRealizedConfig(f, "lever-x", matchingRealizedConfigJSON("lever-x", "/Users/x/tree"))
	l := New(f, "lever-x", common.Options{})

	if _, err := l.verifyRealizedConfig(context.Background(), "/Users/x/tree"); err != nil {
		t.Fatalf("verifyRealizedConfig on a matching config: %v", err)
	}
}

func TestVerifyRealizedConfigDetectsDrift(t *testing.T) {
	cases := []struct {
		name string
		json string
	}{
		{
			name: "second mount",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true},{"location":"/etc","mountPoint":"/etc-host","writable":false}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "mount not writable",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":false}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "missing the 127.0.0.1 ignore rule",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "a portForward not marked ignore (a real forward slipped in)",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":false}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "proto tcp instead of any (the FIX 1 regression case)",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"tcp","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "containerd system enabled",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":true,"user":false}}}`,
		},
		{
			name: "containerd user enabled",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":true}}}`,
		},
		{
			name: "0.0.0.0 rule missing guestIPMustBeZero",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":false,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
		{
			name: "mount points at the wrong project tree (stale adoption)",
			json: `{"name":"lever-x","status":"Running","config":{` +
				`"mounts":[{"location":"/Users/x/OTHER-tree","mountPoint":"/lever","writable":true}],` +
				`"portForwards":[` +
				`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},` +
				`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}` +
				`],"containerd":{"system":false,"user":false}}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := proc.NewFakeRunner()
			scriptRealizedConfig(f, "lever-x", tc.json)
			l := New(f, "lever-x", common.Options{})

			_, err := l.verifyRealizedConfig(context.Background(), "/Users/x/tree")
			if err == nil {
				t.Fatal("expected a drift error, got nil")
			}
			if !strings.Contains(err.Error(), configDriftMsg) || !strings.Contains(err.Error(), vm) {
				t.Fatalf("error should name the VM and say %q; got: %v", configDriftMsg, err)
			}
			if !strings.Contains(err.Error(), "lever destroy") || !strings.Contains(err.Error(), "lever start") {
				t.Fatalf("error should tell the operator to 'lever destroy' then 'lever start'; got: %v", err)
			}
		})
	}
}

// TestEnsureUpFailsClosedOnDriftedRunningVM: an adopted Running VM whose
// realized config has drifted from the template must fail EnsureUp closed,
// before provisioning anything on it.
func TestEnsureUpFailsClosedOnDriftedRunningVM(t *testing.T) {
	f := proc.NewFakeRunner()
	limaVersionScript(f)
	scriptList(f, listRunning)
	// Drift: a second mount an operator's global override could have added.
	scriptRealizedConfig(f, vm, `{"name":"lever-x","status":"Running","config":{`+
		`"mounts":[{"location":"/Users/x/tree","mountPoint":"/lever","writable":true},{"location":"/","mountPoint":"/host","writable":true}],`+
		`"portForwards":[`+
		`{"guestIP":"0.0.0.0","guestIPMustBeZero":true,"guestPortRange":[1,65535],"proto":"any","ignore":true},`+
		`{"guestIP":"127.0.0.1","guestPortRange":[1,65535],"proto":"any","ignore":true}`+
		`],"containerd":{"system":false,"user":false}}}`)
	l := New(f, vm, common.Options{})

	err := l.EnsureUp(context.Background(), backend.Config{MachineName: vm, ProjectTree: tree})
	if err == nil {
		t.Fatal("expected EnsureUp to fail closed on a drifted realized config")
	}
	if !strings.Contains(err.Error(), configDriftMsg) {
		t.Fatalf("error should say %q; got: %v", configDriftMsg, err)
	}
	if f.Called(proc.Subcommand("limactl", "shell")) {
		t.Fatalf("EnsureUp must not provision (no `limactl shell` calls) a VM that failed the drift check: %+v", f.Calls)
	}
}

// TestEnsureUpVerifiesRealizedConfigOnFreshCreate: the check also runs right
// after `limactl create`, not just on adoption.
func TestEnsureUpVerifiesRealizedConfigOnFreshCreate(t *testing.T) {
	f := proc.NewFakeRunner()
	limaVersionScript(f)
	scriptList(f, listAbsent)
	scriptLifecycle(f)
	limaGuest.ScriptProvision(f, "501", backendtest.AhostsV4)
	l := New(f, vm, common.Options{})

	if err := l.EnsureUp(context.Background(), backend.Config{MachineName: vm, ProjectTree: tree}); err != nil {
		t.Fatalf("EnsureUp with a matching freshly-created config: %v", err)
	}

	createIdx := callIndex(f, "create", "--name="+vm, "--tty=false")
	verifyIdx := callIndex(f, "list", "--json", vm)
	startIdx := callIndex(f, "start", "--tty=false", vm)
	if createIdx < 0 || verifyIdx < 0 || startIdx < 0 {
		t.Fatalf("expected create, verify (list --json), and start calls; got %+v", f.Calls)
	}
	if !(createIdx < verifyIdx && verifyIdx < startIdx) {
		t.Fatalf("expected create < verify < start; got create=%d verify=%d start=%d", createIdx, verifyIdx, startIdx)
	}
}

// TestEnsureUpIsIdempotentWhenRunningAndMatching: with the verify call
// interposed, a matching config still results in no create/start calls.
func TestEnsureUpIsIdempotentWhenRunningAndMatching(t *testing.T) {
	f := proc.NewFakeRunner()
	scriptedVM(f) // scripts a matching realized config for "/Users/x/tree" too
	l := New(f, vm, common.Options{})

	if err := l.EnsureUp(context.Background(), backend.Config{
		MachineName: vm, ProjectTree: tree,
	}); err != nil {
		t.Fatalf("EnsureUp: %v", err)
	}
	backendtest.AssertNoSubcommand(t, f, "limactl", "create", "start")
}

func TestRealizedSize(t *testing.T) {
	var inst realizedInstance
	if _, err := inst.size(); err == nil {
		t.Fatal("no cpus or memory must be an error")
	}
	four, mem := 4, "12GiB"
	inst.Config.CPUs, inst.Config.Memory = &four, &mem
	if v, err := inst.size(); err != nil || v.CPUs != 4 || v.MemoryBytes != 12<<30 {
		t.Fatalf("size = %+v, %v", v, err)
	}
	odd := "lots"
	inst.Config.Memory = &odd
	if _, err := inst.size(); err == nil {
		t.Fatal("an unreadable memory must be an error")
	}
}

func TestSizingDrift(t *testing.T) {
	four, mem := 4, "4GiB"
	var inst realizedInstance
	inst.Config.CPUs, inst.Config.Memory = &four, &mem
	if d := inst.sizingDrift(0, ""); d != nil {
		t.Fatalf("unset keys must not warn, got %q", d)
	}
	if d := inst.sizingDrift(4, "4096MiB"); d != nil {
		t.Fatalf("equal sizes in other units must not warn, got %q", d)
	}
	// Lima reads GB as GiB (go-units RAMInBytes): 4GB is this 4GiB VM.
	if d := inst.sizingDrift(4, "4GB"); d != nil {
		t.Fatalf("4GB against a 4GiB VM must not warn, got %q", d)
	}
	for in, want := range map[string]int64{"4GB": 4 << 30, "512MB": 512 << 20, "3.5GiB": 3584 << 20} {
		if got, ok := memBytes(in); !ok || got != want {
			t.Fatalf("memBytes(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	if _, ok := memBytes("99999999999TB"); ok {
		t.Fatal("a size past int64 must not parse")
	}
	d := inst.sizingDrift(8, "24GiB")
	if len(d) != 2 || !strings.Contains(d[0], "cpus is 8 but the existing VM has 4") || !strings.Contains(d[1], "memory is 24GiB but the existing VM has 4GiB") {
		t.Fatalf("drift = %q", d)
	}
	frac := "3.906GiB"
	inst.Config.Memory = &frac
	if d := inst.sizingDrift(0, "4GiB"); len(d) != 1 {
		t.Fatalf("Lima's fractional default must parse and differ, got %q", d)
	}
	odd := "lots"
	inst.Config.Memory, inst.Config.CPUs = &odd, nil
	if d := inst.sizingDrift(8, "4GiB"); d != nil {
		t.Fatalf("an unreadable realized value must not warn, got %q", d)
	}
}

// TestEnsureUpWarnsOnSizingDrift: an existing VM keeps its create-time cpus
// and memory, so a changed config value only earns a warning — and a fresh
// create none.
func TestEnsureUpWarnsOnSizingDrift(t *testing.T) {
	sized := strings.TrimSuffix(matchingRealizedConfigJSON(vm, tree), "}}") + `,"cpus":4,"memory":"4GiB"}}`
	f := proc.NewFakeRunner()
	limaVersionScript(f)
	scriptList(f, listRunning)
	scriptRealizedConfig(f, vm, sized)
	limaGuest.ScriptProvision(f, "501", backendtest.AhostsDual)
	var warns []string
	warn := func(format string, a ...any) { warns = append(warns, fmt.Sprintf(format, a...)) }
	l := New(f, vm, common.Options{})
	if err := l.EnsureUp(context.Background(), backend.Config{MachineName: vm, ProjectTree: tree, CPUs: 8, Memory: "4GiB", Warn: warn}); err != nil {
		t.Fatalf("EnsureUp: %v", err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "cpus is 8 but the existing VM has 4") || !strings.Contains(warns[0], "only when it creates the VM") {
		t.Fatalf("warns = %q", warns)
	}

	f = proc.NewFakeRunner()
	limaVersionScript(f)
	scriptList(f, listAbsent)
	scriptLifecycle(f)
	scriptRealizedConfig(f, vm, sized)
	limaGuest.ScriptProvision(f, "501", backendtest.AhostsV4)
	warns = nil
	l = New(f, vm, common.Options{})
	if err := l.EnsureUp(context.Background(), backend.Config{MachineName: vm, ProjectTree: tree, CPUs: 8, Warn: warn}); err != nil {
		t.Fatalf("EnsureUp (create): %v", err)
	}
	if len(warns) != 0 {
		t.Fatalf("a fresh create must not warn, got %q", warns)
	}
}

// VMSize runs limactl list for the VM and reads the size it holds: a VM that
// is not listed, a failing limactl and an unreadable answer are errors, never
// a size.
func TestLimaVMSize(t *testing.T) {
	ctx := context.Background()
	f := proc.NewFakeRunner()
	scriptRealizedConfig(f, "lever-x", `{"name":"lever-x","status":"Running","config":{"cpus":4,"memory":"12GiB"}}`)
	v, err := New(f, "lever-x", common.Options{}).VMSize(ctx)
	if err != nil || v.CPUs != 4 || v.MemoryBytes != 12<<30 {
		t.Fatalf("VMSize = %+v, %v", v, err)
	}
	f = proc.NewFakeRunner()
	f.Script("limactl list --json lever-x", proc.Result{Stdout: "\n"})
	if _, err := New(f, "lever-x", common.Options{}).VMSize(ctx); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a VM that is not listed: %v", err)
	}
	f = proc.NewFakeRunner()
	f.Script("limactl list --json lever-x", proc.Result{Stdout: "not json\n"})
	if _, err := New(f, "lever-x", common.Options{}).VMSize(ctx); err == nil {
		t.Fatal("an unreadable answer was taken for a size")
	}
	if _, err := New(proc.NewFakeRunner(), "lever-x", common.Options{}).VMSize(ctx); err == nil {
		t.Fatal("a limactl that fails was taken for a size")
	}
}
