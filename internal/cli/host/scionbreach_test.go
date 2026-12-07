package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/state"
)

// apply clears the latch only once the tree's scion configuration checks
// out; otherwise it fails and the latch stays.
func TestClearScionConfigLatch(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	var logged []string
	log := func(f string, a ...any) { logged = append(logged, f) }
	asked := 0
	sound := func(err error) func(context.Context, string) error {
		return func(_ context.Context, jp string) error {
			asked++
			if jp != "/lever" {
				t.Fatalf("checked %q", jp)
			}
			return err
		}
	}
	if err := clearScionConfigLatch(context.Background(), st, "/lever", sound(errors.New("unused")), log); err != nil || asked != 0 {
		t.Fatalf("no latch: %v, asked %d", err, asked)
	}
	if err := st.SaveScionConfigBreach(state.ScionConfigBreach{Worker: "w1", Mounts: []string{"/workspace"}}); err != nil {
		t.Fatal(err)
	}
	err := clearScionConfigLatch(context.Background(), st, "/lever", sound(errors.New("settings.yaml exists")), log)
	if err == nil || !strings.Contains(err.Error(), "settings.yaml exists") || !strings.Contains(err.Error(), "keeps refusing every worker start") {
		t.Fatalf("unsound: %v", err)
	}
	if _, found, _ := st.LoadScionConfigBreach(); !found {
		t.Fatal("SECURITY: the latch was cleared over an unsound tree")
	}
	if err := clearScionConfigLatch(context.Background(), st, "/lever", sound(nil), log); err != nil {
		t.Fatalf("sound: %v", err)
	}
	if _, found, _ := st.LoadScionConfigBreach(); found {
		t.Fatal("a sound tree must clear the latch")
	}
	if len(logged) != 1 {
		t.Fatalf("the clear must be logged once: %q", logged)
	}
}
