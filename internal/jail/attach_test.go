package jail

import (
	"reflect"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

func TestAttachArgv(t *testing.T) {
	inner := []string{"podman", "exec", "-it", "demo", "tmux", "attach"}
	jr := New(Config{Host: proc.NewFakeRunner(), Prefix: orbPrefix("lever-demo", "leveruser"), UID: "501"})
	got := jr.AttachArgv(inner)
	want := []string{
		"orb", "-m", "lever-demo", "-u", "leveruser", "env",
		"XDG_RUNTIME_DIR=/run/user/501",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"podman", "exec", "-it", "demo", "tmux", "attach",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AttachArgv =\n %v\nwant\n %v", got, want)
	}
}
