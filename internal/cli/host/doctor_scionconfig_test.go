package host

import (
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/state"
)

func TestCheckScionConfig(t *testing.T) {
	for _, c := range []struct {
		label      string
		tier       func() (bool, error)
		ok         bool
		wantDetail string
		wantFix    string
	}{
		{"empty", func() (bool, error) { return true, nil }, true, "project tier empty", ""},
		{"tier not empty", func() (bool, error) {
			return true, errors.New("config: /t/.scion/templates holds \"lever\": scion's broker reads it")
		}, false, `holds "lever"`, "move what it names out of the tree"},
		{"no .scion yet", func() (bool, error) { return false, nil }, true, "no .scion in the tree yet", ""},
	} {
		r := checkScionConfig(nil, c.tier)
		if r.name != "scion project config" || r.ok != c.ok ||
			!strings.Contains(r.detail, c.wantDetail) || !strings.Contains(r.fix, c.wantFix) {
			t.Errorf("%s: %+v", c.label, r)
		}
	}
}

// While a worker that mounted .scion is on record the row fails, whatever
// the tier says, and names apply as the way out.
func TestCheckScionConfigLatched(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	latched := func() error { return brokerctl.ScionConfigLatched(st) }
	held := func() (bool, error) { return true, nil }
	if r := checkScionConfig(latched, held); !r.ok {
		t.Fatalf("no latch: %+v", r)
	}
	if err := st.SaveScionConfigBreach(state.ScionConfigBreach{Worker: "w1\x1b[2J", Mounts: []string{"/workspace"}}); err != nil {
		t.Fatal(err)
	}
	r := checkScionConfig(latched, held)
	if r.ok || !strings.Contains(r.detail, "mounted scion's project configuration") || !strings.Contains(r.fix, "lever apply") {
		t.Fatalf("latched: %+v", r)
	}
	if strings.Contains(r.detail, "\x1b") {
		t.Fatalf("the detail carries a worker name's escape: %q", r.detail)
	}
}
