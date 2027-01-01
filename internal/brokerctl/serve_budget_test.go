package brokerctl

import (
	"context"
	"errors"
	"testing"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/config"
)

type fakeSizer struct {
	size backend.VMSize
	err  error
}

func (f fakeSizer) VMSize(context.Context) (backend.VMSize, error) { return f.size, f.err }

// The broker's memory budget comes from the size the VM really has: a raised
// memory: in lever.yaml changes nothing until the VM is made again, and the
// broker must not admit agents for memory the VM does not hold.
func TestServeMemoryBudgetUsesTheVMSize(t *testing.T) {
	const gib = 1 << 30
	app := &config.App{Memory: "18GiB"}
	fromConfig := memoryBudget(app)
	real, _ := app.MemoryBudgetBytesFor(12 * gib)
	if fromConfig == 0 || real == 0 || real >= fromConfig {
		t.Fatalf("setup: config %d, real %d", fromConfig, real)
	}
	for name, tc := range map[string]struct {
		sz   backend.VMSizer
		want int64
	}{
		"no sizer (OrbStack)":     {nil, fromConfig},
		"the VM is smaller":       {fakeSizer{size: backend.VMSize{MemoryBytes: 12 * gib}}, real},
		"the VM matches":          {fakeSizer{size: backend.VMSize{MemoryBytes: 18 * gib}}, fromConfig},
		"the VM cannot be read":   {fakeSizer{err: errors.New("limactl failed")}, fromConfig},
		"the VM reports no size":  {fakeSizer{}, fromConfig},
		"too small for the guest": {fakeSizer{size: backend.VMSize{MemoryBytes: 512 << 20}}, 1},
	} {
		if got := serveMemoryBudget(app, tc.sz); got != tc.want {
			t.Errorf("%s: budget %d, want %d", name, got, tc.want)
		}
	}
	// A budget set in the config stays whatever the VM holds.
	set := &config.App{Memory: "18GiB"}
	set.Broker.MemoryBudget = "5GiB"
	if got := serveMemoryBudget(set, fakeSizer{size: backend.VMSize{MemoryBytes: 12 * gib}}); got != 5*gib {
		t.Errorf("a configured budget: %d", got)
	}
}
