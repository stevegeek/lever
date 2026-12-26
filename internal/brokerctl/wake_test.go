package brokerctl

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

const wakeA, wakeB = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"

// wakeFix is a waker with a command for wakeA and none for wakeB.
func wakeFix(t *testing.T, st state.State, command ...string) (*waker, *bytes.Buffer, *time.Time) {
	t.Helper()
	if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	app := &config.App{Hub: &config.Hub{}, Chat: config.Chat{Serve: &config.ChatServe{Instances: []config.ChatServeInstance{
		{Instance: wakeA, Name: "lab", Wake: &config.ChatWake{Command: command}}, {Instance: wakeB}}}}}
	var log bytes.Buffer
	w := newWaker(app, st, nil, slog.New(slog.NewTextHandler(&log, nil)))
	now := time.Now()
	w.now = func() time.Time { return now }
	return w, &log, &now
}

func TestWake(t *testing.T) {
	dir := t.TempDir()
	st, out := state.ForConfig(dir), filepath.Join(dir, "ran")
	t.Setenv("WAKE_TEST_SECRET", "x")
	argv := []string{"/bin/sh", "-c", `echo "$1 ${WAKE_TEST_SECRET-unset}" >> "$2"; echo noise`, "sh", "$(lab)", out}
	w, log, now := wakeFix(t, st, argv...)
	runs := func(first, last int64) int {
		t.Helper()
		w.pass(t.Context(), map[string]chatserver.Waiting{wakeA: {First: first, Last: last}, wakeB: {First: first, Last: last}})
		w.wg.Wait()
		b, _ := os.ReadFile(out)
		return strings.Count(string(b), "$(lab) unset\n")
	}
	if n := runs(14, 14); n != 0 {
		t.Fatal("ran for an instance that may be connected")
	}
	w.pass(t.Context(), nil)
	if n := runs(20, 1); n != 1 {
		t.Fatalf("ran %d times", n)
	}
	last, err := ReadWakes(st)
	if l := last[wakeA]; err != nil || len(last) != 1 || !l.OK || l.Result != "exit 0" || !l.At.Equal(*now) {
		t.Fatalf("%+v %v", last, err)
	}
	// Nothing inside min_interval, after a restart of the hub too.
	*now = now.Add(config.DefaultWakeInterval - time.Second)
	if n := runs(200, 1); n != 1 {
		t.Fatalf("ran %d times inside min_interval", n)
	}
	at := *now
	w, _, now = wakeFix(t, st, argv...)
	*now = at
	if n := runs(200, 1); n != 1 {
		t.Fatalf("ran %d times inside min_interval after a restart", n)
	}
	// Again while a message still waits, until it is too old to deliver.
	*now = now.Add(time.Second)
	if n := runs(700, 601); n != 1 {
		t.Fatal("ran for a message too old to deliver")
	}
	if n := runs(700, 600); n != 2 {
		t.Fatalf("ran %d times after min_interval", n)
	}
	if s := log.String(); strings.Contains(s, "noise") || !strings.Contains(s, "instance="+wakeA) || !strings.Contains(s, `result="exit 0"`) {
		t.Fatalf("log: %s", s)
	}
}

// One run at a time, whatever min_interval says, and none outlives its
// timeout or the hub.
func TestWakeOverlapAndEnd(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	pidFile := filepath.Join(t.TempDir(), "pid")
	w, _, now := wakeFix(t, st, "/bin/sh", "-c", `echo $$ >> "$0"; sleep 60 & wait`, pidFile)
	ctx, cancel := context.WithCancel(t.Context())
	due := map[string]chatserver.Waiting{wakeA: {First: 20}}
	w.pass(ctx, due)
	waitTrue(t, func() bool { b, _ := os.ReadFile(pidFile); return len(b) > 0 })
	if last, _ := ReadWakes(st); last[wakeA].Result != WakeRunning {
		t.Fatalf("%+v", last)
	}
	*now = now.Add(24 * time.Hour)
	w.pass(ctx, due)
	cancel()
	w.wg.Wait()
	if b, _ := os.ReadFile(pidFile); strings.Count(string(b), "\n") != 1 {
		t.Fatalf("two runs at once: %q", b)
	}
	if last, _ := ReadWakes(st); last[wakeA].OK || last[wakeA].Result != "stopped with the hub" {
		t.Fatalf("%+v", last)
	}
	for _, c := range []struct {
		want string
		argv []string
	}{
		{"stopped after 100ms", []string{"/bin/sh", "-c", "sleep 60 & wait"}},
		{"exit status 7", []string{"/bin/sh", "-c", "exit 7"}},
		{"could not start: ", []string{filepath.Join(t.TempDir(), "none")}},
	} {
		if ok, got := runWake(t.Context(), c.argv, map[bool]time.Duration{true: 100 * time.Millisecond, false: 20 * time.Second}[strings.Contains(c.want, "100ms")]); ok || !strings.HasPrefix(got, c.want) {
			t.Errorf("%v %q, want %q", ok, got, c.want)
		}
	}
}

func TestNoWaker(t *testing.T) {
	app := &config.App{Hub: &config.Hub{}, Chat: config.Chat{Serve: &config.ChatServe{Instances: []config.ChatServeInstance{{Instance: wakeA}}}}}
	if newWaker(app, state.ForConfig(t.TempDir()), nil, slog.Default()) != nil || newWaker(&config.App{}, state.ForConfig(t.TempDir()), nil, slog.Default()) != nil {
		t.Fatal("a waker with no command")
	}
}
