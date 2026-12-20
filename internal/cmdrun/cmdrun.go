// Package cmdrun is the outcome of a command run: a container started from a
// template of kind command, which runs one fixed command and is never started
// again. It holds what podmanrt reads from podman and the broker records.
package cmdrun

import (
	"errors"
	"fmt"
	"time"
)

// Results (Result.Result).
const (
	// Passed: podman reported that the command itself ended with status 0.
	Passed = "passed"
	// Failed: it ended any other way that Lever saw.
	Failed = "failed"
	// Unknown: Lever did not see how it ended.
	Unknown = "unknown"
)

// What ended a run (Result.EndedBy).
const (
	EndedExit     = "exit"
	EndedSignal   = "signal"   // a status over 128, as for a signal
	EndedOOM      = "oom"      // the memory limit killed one of its processes
	EndedDeadline = "deadline" // the template's max_runtime
	EndedStopped  = "stopped"  // lever stop, a destroy with stop, or a stop from outside Lever
	EndedLost     = "lost"     // its end was not seen whole: the VM restarted, its container is gone, or the attach recorded no status
)

// Result is how a run ended. ExitCode is set only when it is the command's
// own status, so a 0 appears with Passed and nowhere else.
type Result struct {
	Result     string    `json:"result"`
	ExitCode   *int      `json:"exit_code,omitempty"`
	EndedBy    string    `json:"ended_by"`
	FinishedAt time.Time `json:"finished_at"`
	// LimitBytes is the container's memory limit when EndedBy is EndedOOM:
	// the memory limit killed it. Its peak is not given: the cgroup ends with
	// the container, and an OOM kill means the peak reached the limit.
	LimitBytes int64 `json:"limit_bytes,omitempty"`
}

// Check refuses a result that Judge and Lost could not have made, so a
// damaged record never reads as a pass.
func (r Result) Check() error {
	want, code := "", r.ExitCode
	switch r.EndedBy {
	case EndedExit:
		if code == nil {
			return errors.New("a run that exited has no exit code")
		}
		want = Failed
		if *code == 0 {
			want = Passed
		}
	case EndedSignal, EndedOOM:
		if code != nil && *code == 0 || code == nil && r.EndedBy == EndedSignal {
			return fmt.Errorf("a run ended by %s has no failing exit code", r.EndedBy)
		}
		want = Failed
	case EndedDeadline, EndedStopped:
		want = Failed
	case EndedLost:
		want = Unknown
	default:
		return fmt.Errorf("invalid ended_by %q", r.EndedBy)
	}
	if r.Result != want {
		return fmt.Errorf("invalid result %q for a run ended by %s", r.Result, r.EndedBy)
	}
	if code != nil && (*code < 0 || *code > 255 || r.EndedBy == EndedDeadline || r.EndedBy == EndedStopped || r.EndedBy == EndedLost) {
		return fmt.Errorf("invalid exit code for a run ended by %s", r.EndedBy)
	}
	if r.FinishedAt.IsZero() {
		return errors.New("no finish time")
	}
	if r.LimitBytes < 0 || r.LimitBytes > 0 && r.EndedBy != EndedOOM {
		return fmt.Errorf("invalid memory limit for a run ended by %s", r.EndedBy)
	}
	return nil
}

// Seen is what podman reports of a container that has ended. The times are
// the guest's clock.
type Seen struct {
	ExitCode              int
	OOMKilled             bool
	StartedAt, FinishedAt time.Time
	// Timeout is the podman --timeout it ran under.
	Timeout time.Duration
	// Ending is EndedDeadline or EndedStopped when Lever was ending it, else
	// "": the status is then the kill's and not the command's.
	Ending string
	// Attached is the exit status podman start --attach returned, as the
	// guest process that held the attach recorded it once the stream had
	// ended; nil when it recorded none (it died with the guest, or the
	// stream never ended). It is the proof that the run was watched to its
	// end: no pass without it.
	Attached *int
	// StoppedByUser: podman reports a stop from outside Lever (podman stop
	// or kill); the status is then that stop's.
	StoppedByUser bool
}

// lostCode is what podman reports when it has no status to report; conmon's
// own timeout leaves it too, as -1 or, in a byte, 255.
const lostCode = 255

// Judge is the result of a container podman saw end; now stands in for a
// finish time podman does not have.
func Judge(s Seen, now time.Time) Result {
	if s.FinishedAt.IsZero() || s.StartedAt.IsZero() || s.FinishedAt.Before(s.StartedAt) {
		return Lost(now)
	}
	res := Result{Result: Failed, EndedBy: s.Ending, FinishedAt: s.FinishedAt.UTC()}
	if s.Ending != "" {
		return res
	}
	if s.Attached == nil {
		return Result{Result: Unknown, EndedBy: EndedLost, FinishedAt: s.FinishedAt.UTC()}
	}
	if s.StoppedByUser {
		res.EndedBy = EndedStopped
		return res
	}
	// conmon counts from podman init, a little before the start.
	slack := min(time.Minute, s.Timeout/2)
	if (s.ExitCode < 0 || s.ExitCode == lostCode) && s.Timeout > 0 && s.FinishedAt.Sub(s.StartedAt) >= s.Timeout-slack {
		res.EndedBy = EndedDeadline
		return res
	}
	if s.ExitCode < 0 || s.ExitCode > 255 {
		return Result{Result: Unknown, EndedBy: EndedLost, FinishedAt: s.FinishedAt.UTC()}
	}
	if s.OOMKilled {
		res.EndedBy = EndedOOM
		if s.ExitCode != 0 {
			res.ExitCode = &s.ExitCode
		}
		return res
	}
	res.ExitCode = &s.ExitCode
	switch {
	case s.ExitCode == 0 && *s.Attached != 0:
		// podman's state and the attach disagree: neither is taken.
		return Result{Result: Unknown, EndedBy: EndedLost, FinishedAt: s.FinishedAt.UTC()}
	case s.ExitCode == 0:
		res.Result, res.EndedBy = Passed, EndedExit
	case s.ExitCode > 128 && s.ExitCode <= 128+64:
		res.EndedBy = EndedSignal
	default:
		res.EndedBy = EndedExit
	}
	return res
}

// Lost is the result of a run whose end Lever did not see, noticed at now.
func Lost(now time.Time) Result {
	return Result{Result: Unknown, EndedBy: EndedLost, FinishedAt: now.UTC()}
}

// OutputKeep is how many bytes of a run's output are kept from its start,
// and as many from its end.
const OutputKeep = 1 << 20

// OutputNotEnded follows the head of a run not seen to end yet: what comes
// before it is only the output so far.
const OutputNotEnded = "\n[lever: the run had not been seen to end when this was read; this is its output so far]\n"

// OutputNotCaptured follows the head of an ended run whose output was not
// marked whole: its end is missing.
const OutputNotCaptured = "\n[lever: the end of the output was not captured]\n"

// OutputMax bounds every output CommandOutput returns.
const OutputMax = 2*OutputKeep + 128

// OutputCut stands where the middle of a longer output was dropped.
const OutputCut = "\n[lever cut the output here: only its first and last 1 MiB are kept]\n"

// JoinOutput is a run's output from its first OutputKeep bytes and the last
// OutputKeep+1 bytes of the rest: that one byte more says some were dropped.
func JoinOutput(head, tail []byte) []byte {
	out := append([]byte{}, head...)
	if len(tail) > OutputKeep {
		out = append(out, OutputCut...)
		tail = tail[len(tail)-OutputKeep:]
	}
	return append(out, tail...)
}

// Command limits.
const (
	MaxArgs  = 64
	MaxBytes = 16 << 10
)

// CheckCommand refuses a command podman could not be given as it is: no
// program, too much of it, or a control character other than a line break or
// tab in an argument.
func CheckCommand(argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("command names no program")
	}
	if len(argv) > MaxArgs {
		return fmt.Errorf("command has more than %d elements", MaxArgs)
	}
	n := 0
	for i, a := range argv {
		n += len(a)
		for _, c := range []byte(a) {
			if c < 0x20 && (i == 0 || c != '\n' && c != '\t') || c == 0x7f {
				return fmt.Errorf("command element %d holds a control character", i+1)
			}
		}
	}
	if n > MaxBytes {
		return fmt.Errorf("command is longer than %d bytes", MaxBytes)
	}
	return nil
}
