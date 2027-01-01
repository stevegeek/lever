package registry

import (
	"errors"
	"slices"
	"testing"

	"github.com/stevegeek/lever/v2/internal/proc"
)

func TestJailRunnerKnownAndUnknown(t *testing.T) {
	if jr, err := JailRunner("orbstack", proc.RealRunner{}, "lever-x", "u", "501"); err != nil || jr == nil {
		t.Fatalf("JailRunner(orbstack) = %v, %v", jr, err)
	}
	if jr, err := JailRunner("", proc.RealRunner{}, "lever-x", "u", "501"); err != nil || jr == nil {
		t.Fatalf("JailRunner(\"\") should use the default backend, got %v, %v", jr, err)
	}
	if _, err := JailRunner("nope", proc.RealRunner{}, "m", "u", "1"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("JailRunner(nope) err = %v, want unknown-backend error", err)
	}
}

func TestJailArgvKnownAndUnknown(t *testing.T) {
	got, err := JailArgv("orbstack", "lever-x", "devuser")
	if err != nil {
		t.Fatalf("JailArgv(orbstack): %v", err)
	}
	if !slices.Equal(got, []string{"orb", "-m", "lever-x", "-u", "devuser"}) {
		t.Fatalf("JailArgv(orbstack) = %v", got)
	}
	if got, err := JailArgv("lima", "lever-x", "ignored"); err != nil ||
		!slices.Equal(got, []string{"limactl", "shell", "lever-x"}) {
		t.Fatalf("JailArgv(lima) = %v, %v", got, err)
	}
	if got, err := JailArgv("", "lever-x", "devuser"); err != nil || len(got) == 0 {
		t.Fatalf("JailArgv(\"\") should use the default backend, got %v, %v", got, err)
	}
	if _, err := JailArgv("nope", "m", "u"); !errors.Is(err, ErrUnknownBackend) {
		t.Fatalf("JailArgv(nope) err = %v, want unknown-backend error", err)
	}
}
