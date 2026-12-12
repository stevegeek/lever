package apply

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/agentrt"
)

func TestExitHint(t *testing.T) {
	for code, want := range map[int]string{
		64:  "start file",
		65:  "enrolment",
		66:  "first-run state",
		67:  "tmux did not start",
		70:  "OOM killer",
		137: "SIGKILL",
	} {
		if got := ExitHint(code); !strings.Contains(got, want) {
			t.Errorf("ExitHint(%d) = %q, want %q in it", code, got, want)
		}
	}
	for _, code := range []int{0, 1, 2, 63, 68, 71, 143, -1} {
		if got := ExitHint(code); got != "" {
			t.Errorf("ExitHint(%d) = %q, want none", code, got)
		}
	}
}

// The gate over a record that reads error fails at once, with init's exit
// code and its fixed hint; an unknown code adds the code and no hint.
func TestGateOverAnErrorRecordFailsWithTheExitHint(t *testing.T) {
	for _, c := range []struct {
		code int
		want string
	}{
		{65, "the ticket was spent"},
		{70, "tmux server ended without Claude's status"},
		{137, "SIGKILL"},
		{3, ""},
	} {
		t.Run(fmt.Sprint(c.code), func(t *testing.T) {
			fm := &fakeManager{name: "hello", initPhase: agentrt.PhaseError, initContainerStatus: fmt.Sprintf("Exited (%d) 1 second ago", c.code), exitCode: c.code}
			d := Deps{ManagerVerbs: fm, ManagerLiveRetry: RetryBudget{Attempts: 50, Interval: 0}}
			d.ManagerLiveRetry.Interval = 1
			err := WaitManagerLive(context.Background(), d, "hello", "/lever", nil)
			if !errors.Is(err, agentrt.ErrAgentDied) {
				t.Fatalf("err %v, want ErrAgentDied", err)
			}
			if fm.lists != 1 {
				t.Fatalf("lists %d: an error record fails at the first look", fm.lists)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("exited with code %d", c.code)) {
				t.Fatalf("err %q lacks the exit code", err)
			}
			if c.want != "" && !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %q lacks the hint %q", err, c.want)
			}
			if c.want == "" && strings.Contains(err.Error(), "code 3:") {
				t.Fatalf("err %q gives a hint for an unknown code", err)
			}
		})
	}
}

// A container that exits after start-manager started it: the gate names the
// death and init's exit code.
func TestStartManagerDeathCarriesTheExitHint(t *testing.T) {
	fm := newFakeManager("hello", agentrt.PhaseSuspended)
	fm.dieAfterLiveLists, fm.exitCode = 1, 70
	u := ensure(t, upApp(t), fm, ManagerRequest{Intent: ManagerKeep}, func(d *Deps) {
		d.ManagerLiveRetry = RetryBudget{Attempts: 5, Interval: 1, Settle: 50 * 1e6}
	})
	if !errors.Is(u.err, agentrt.ErrAgentDied) || !strings.Contains(u.err.Error(), "OOM killer") {
		t.Fatalf("err %v, want the death with the tmux hint", u.err)
	}
}

// A gate failure that is not a death, or a container podman does not list
// as exited, is left as it is.
func TestWithExitHintLeavesOtherErrorsAlone(t *testing.T) {
	fm := &fakeManager{name: "hello", initPhase: agentrt.PhaseRunning, exitCode: 70}
	d := Deps{ManagerVerbs: fm}
	other := errors.New("list failed")
	if got := withExitHint(context.Background(), d, other, "hello"); got != other {
		t.Fatalf("got %v", got)
	}
	died := fmt.Errorf("%w: gone", agentrt.ErrAgentDied)
	if got := withExitHint(context.Background(), d, died, "hello"); got != died {
		t.Fatalf("a running container: got %v", got)
	}
	if withExitHint(context.Background(), d, nil, "hello") != nil {
		t.Fatal("nil became an error")
	}
}
