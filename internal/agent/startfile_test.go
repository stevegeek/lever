package agent

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startDir makes <tmp>/run/lever and returns the start file's path in it.
func startDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "run", "lever")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(d, "start.json")
}

func writeStart(t *testing.T, body string) string {
	t.Helper()
	p := startDir(t)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadStartFileValid(t *testing.T) {
	p := writeStart(t, `{"v":1,"mode":"continue","task":"fix \"it\"\nnow","model":"claude-opus-4-5","instructions":"be kind"}`)
	sf, err := LoadStartFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := StartFile{V: 1, Mode: "continue", Task: "fix \"it\"\nnow", Model: "claude-opus-4-5", Instructions: "be kind"}
	if sf != want {
		t.Fatalf("got %+v, want %+v", sf, want)
	}
	if _, err := LoadStartFile(writeStart(t, `{"v":1,"mode":"fresh"}`)); err != nil {
		t.Fatalf("minimal file: %v", err)
	}
}

func TestLoadStartFileRefusals(t *testing.T) {
	big := `{"v":1,"mode":"fresh","instructions":"` + strings.Repeat("a", maxStartFileBytes) + `"}`
	for _, tc := range []struct{ name, body string }{
		{"unknown mode", `{"v":1,"mode":"resume"}`},
		{"no mode", `{"v":1}`},
		{"bad version", `{"v":2,"mode":"fresh"}`},
		{"unknown field", `{"v":1,"mode":"fresh","extra":1}`},
		{"trailing data", `{"v":1,"mode":"fresh"} {}`},
		{"not json", `mode=fresh`},
		{"flag-shaped task", `{"v":1,"mode":"fresh","task":"--model x"}`},
		{"dashes task", `{"v":1,"mode":"fresh","task":"--"}`},
		{"flag-shaped model", `{"v":1,"mode":"fresh","model":"-x"}`},
		{"model with a space", `{"v":1,"mode":"fresh","model":"a b"}`},
		{"task over the cap", `{"v":1,"mode":"fresh","task":"` + strings.Repeat("a", MaxTaskBytes+1) + `"}`},
		{"NUL in task", `{"v":1,"mode":"fresh","task":"a\u0000b"}`},
		{"over 1 MiB", big},
	} {
		if _, err := LoadStartFile(writeStart(t, tc.body)); err == nil {
			t.Errorf("%s: loaded, want an error", tc.name)
		}
	}
	// A markdown list item is a task, not a flag.
	if _, err := LoadStartFile(writeStart(t, `{"v":1,"mode":"fresh","task":"- do x"}`)); err != nil {
		t.Errorf("list-item task refused: %v", err)
	}
}

func TestLoadStartFileMissingLinkAndFIFO(t *testing.T) {
	if _, err := LoadStartFile(startDir(t)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing: err = %v, want ErrNotExist", err)
	}

	p := startDir(t)
	real := filepath.Join(filepath.Dir(p), "real.json")
	if err := os.WriteFile(real, []byte(`{"v":1,"mode":"fresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, p); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStartFile(p); !errors.Is(err, errRefusedPath) {
		t.Fatalf("symlink: err = %v, want errRefusedPath", err)
	}

	// A linked start directory is refused too.
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "elsewhere"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "elsewhere", "start.json"), []byte(`{"v":1,"mode":"fresh"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(base, "lever")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadStartFile(filepath.Join(base, "lever", "start.json")); !errors.Is(err, errRefusedPath) {
		t.Fatalf("linked directory: err = %v, want errRefusedPath", err)
	}

	fifo := startDir(t)
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := LoadStartFile(fifo); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, errRefusedPath) {
			t.Fatalf("fifo: err = %v, want errRefusedPath", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO blocked the read")
	}
}
