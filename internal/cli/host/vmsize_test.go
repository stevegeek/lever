package host

import (
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/config"
)

func TestCheckVMSize(t *testing.T) {
	const fix = "`lever conversation backup`, `lever destroy`, `lever start`, then `lever conversation restore`"
	vm := &backend.VMSize{CPUs: 4, MemoryBytes: 12 << 30}
	cases := []struct {
		name   string
		app    config.App
		vm     *backend.VMSize
		err    error
		ok     bool
		detail []string
	}{
		{"equal", config.App{Memory: "12GiB", CPUs: 4}, vm, nil, true, []string{"VM has 12GiB memory and 4 cpus", "the same as lever.yaml"}},
		{"unset", config.App{}, vm, nil, true, []string{"VM has 12GiB memory and 4 cpus", "unset in lever.yaml"}},
		{"memory", config.App{Memory: "18GiB", CPUs: 4}, vm, nil, false, []string{"memory is 18GiB in lever.yaml but the VM has 12GiB"}},
		{"cpus", config.App{Memory: "12GiB", CPUs: 8}, vm, nil, false, []string{"cpus is 8 in lever.yaml but the VM has 4"}},
		{"unreadable", config.App{Memory: "18GiB"}, nil, errors.New("limactl exploded"), true, []string{"not checked", "could not be read", "limactl exploded"}},
		{"orbstack", config.App{Memory: "18GiB"}, nil, nil, true, []string{"not applicable"}},
	}
	for _, c := range cases {
		r := checkVMSize(&c.app, c.vm, c.err)
		if r.ok != c.ok {
			t.Errorf("%s: ok = %v: %+v", c.name, r.ok, r)
		}
		for _, w := range c.detail {
			if !strings.Contains(r.detail, w) {
				t.Errorf("%s: detail %q lacks %q", c.name, r.detail, w)
			}
		}
		if c.ok != (r.fix == "") || (!c.ok && !strings.Contains(r.fix, fix)) {
			t.Errorf("%s: fix %q", c.name, r.fix)
		}
	}
}

func TestCheckMemoryBudgetUsesVMSize(t *testing.T) {
	app := config.App{Memory: "18GiB", Manager: config.Manager{Resources: config.Resources{Memory: "10GiB"}}}
	r := checkMemoryBudget(&app, &backend.VMSize{CPUs: 4, MemoryBytes: 12 << 30})
	if !r.ok || !strings.Contains(r.detail, "1GiB for running agents (the VM's memory 12GiB less") {
		t.Fatalf("budget from the VM's memory: %+v", r)
	}
	r = checkMemoryBudget(&app, nil)
	if !strings.Contains(r.detail, "7GiB for running agents (memory 18GiB less") {
		t.Fatalf("budget from the config: %+v", r)
	}
}
