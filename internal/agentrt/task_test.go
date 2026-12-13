package agentrt

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestCheckTaskBoundary(t *testing.T) {
	atCap := strings.Repeat("a", MaxTaskBytes)
	if err := CheckTask(atCap); err != nil {
		t.Fatalf("a task exactly at the cap must pass: %v", err)
	}
	err := CheckTask(atCap + "a")
	var tl *TaskTooLongError
	if !errors.As(err, &tl) || tl.Bytes != MaxTaskBytes+1 {
		t.Fatalf("one byte over the cap must fail with *TaskTooLongError, got %v", err)
	}
	for _, want := range []string{strconv.Itoa(MaxTaskBytes + 1), strconv.Itoa(MaxTaskBytes), "instructions_file"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q must mention %q", err, want)
		}
	}
}

func TestCheckInstructions(t *testing.T) {
	if err := CheckInstructions(""); err != nil {
		t.Fatalf("empty means no config and must pass: %v", err)
	}
	if err := CheckInstructions(strings.Repeat("m", MaxInstructionsBytes)); err != nil {
		t.Fatalf("exactly at the cap must pass: %v", err)
	}
	if err := CheckInstructions(strings.Repeat("m", MaxInstructionsBytes+1)); err == nil || !strings.Contains(err.Error(), strconv.Itoa(MaxInstructionsBytes)) {
		t.Fatalf("one byte over the cap must fail naming the cap, got %v", err)
	}
	// scion resolves a leading file:// as a file reference, so refuse rather
	// than stage some other file as the instructions.
	for _, bad := range []string{"file:///etc/passwd", "file://relative.md"} {
		if err := CheckInstructions(bad); err == nil || !strings.Contains(err.Error(), "file://") {
			t.Fatalf("%q must be refused by name, got %v", bad, err)
		}
	}
	if err := CheckInstructions("# Manual\nsee file://x later\n"); err != nil {
		t.Fatalf("file:// anywhere but the start is plain text: %v", err)
	}
}

// A flag-shaped task is refused by name. Leading whitespace or a dash later in
// the text is not a flag to cobra and passes.
func TestCheckTaskRefusesLeadingDash(t *testing.T) {
	for _, task := range []string{"-", "--", "-b", "--config=/lever/x.json", "--no-auth"} {
		err := CheckTask(task)
		var fe *TaskFlagError
		if !errors.As(err, &fe) {
			t.Fatalf("CheckTask(%q) = %v, want *TaskFlagError", task, err)
		}
		if msg := err.Error(); !strings.Contains(msg, "flag") || !strings.Contains(msg, "-") {
			t.Fatalf("CheckTask(%q) error must name the reason, got %q", task, msg)
		}
	}
	for _, task := range []string{"", "do x", " -not a flag", "fix --config handling", "a\n- list"} {
		if err := CheckTask(task); err != nil {
			t.Fatalf("CheckTask(%q) = %v, want nil", task, err)
		}
	}
}

// The size rule still holds for a task that also begins with "-": whichever
// error comes first, an over-cap task never passes.
func TestCheckTaskSizeRuleSurvivesFlagRule(t *testing.T) {
	if err := CheckTask(strings.Repeat("x", MaxTaskBytes+1)); err == nil {
		t.Fatal("over-cap task must still be refused")
	}
	if err := CheckTask(strings.Repeat("-", MaxTaskBytes+1)); err == nil {
		t.Fatal("over-cap flag-shaped task must be refused")
	}
}

// TestCheckTaskFlagRuleIsShapeNotPrefix: only a flag SHAPE is refused. A
// markdown list item or a negative number starts with "-" and is a task.
func TestCheckTaskFlagRuleIsShapeNotPrefix(t *testing.T) {
	for _, task := range []string{"- do the thing\n- then this", "-1 is the answer", "-. odd but not a flag"} {
		if err := CheckTask(task); err != nil {
			t.Errorf("CheckTask(%q) = %v, want nil (not flag-shaped)", task, err)
		}
	}
	for _, task := range []string{"-b", "--config=/lever/x.json", "--", "-", "---", "--no-auth rest", "-a rest"} {
		var fe *TaskFlagError
		if err := CheckTask(task); !errors.As(err, &fe) {
			t.Errorf("CheckTask(%q) = %v, want *TaskFlagError", task, err)
		}
	}
}
