package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/backend"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
)

func loadNoJailHub(t *testing.T, dir string) *config.App {
	t.Helper()
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func hubProbes() doctorProbes {
	return doctorProbes{dial: func(string) error { return errors.New("refused") },
		remoteHealthz: func(healthzProbe) (int, error) { return 0, errors.New("refused") }}
}

// A hub's doctor rows, pinned: no jail, agent, image or VM row.
func TestHubDoctorRows(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	app := loadNoJailHub(t, dir)
	var names []string
	for _, c := range runHubDoctorChecks(context.Background(), app, filepath.Join(dir, config.CanonicalName), st, hubProbes(), os.Getuid()) {
		names = append(names, c.name)
	}
	want := []string{"hub config", "hub state", "chat state", "hub", "remote access", "remote exposure", "files", "push", "chat server", "chat keys", "chat"}
	if !slices.Equal(names, want) {
		t.Fatalf("rows %q, want %q", names, want)
	}
}

// lever doctor in a hub's directory runs the hub's rows and builds no
// backend.
func TestDoctorCommandOnAHub(t *testing.T) {
	dir, _, _ := hubWithIdentity(t)
	t.Chdir(dir)
	root := newRootWith(func(string, string) (backend.Backend, error) {
		t.Error("doctor built a backend on a hub")
		return nil, errors.New("no")
	})
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"doctor"})
	err := root.Execute()
	if err == nil || !strings.Contains(err.Error(), "check(s) failed") {
		t.Fatalf("doctor with the hub down: %v", err)
	}
	for _, s := range []string{"✓ hub config", "✓ hub state", "✗ hub — not running", "✗ remote access", "✓ remote exposure"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("no %q in:\n%s", s, out.String())
		}
	}
	for _, s := range []string{"broker running", "agent image", "lever apply"} {
		if strings.Contains(out.String(), s) {
			t.Errorf("%q in a hub's doctor:\n%s", s, out.String())
		}
	}
}

func TestCheckHubConfig(t *testing.T) {
	dir := writeNoJailHub(t, "")
	p := filepath.Join(dir, config.CanonicalName)
	if r := checkHubConfig(p, os.Getuid()); !r.ok {
		t.Fatalf("0644 and mine: %+v", r)
	}
	if err := os.Chmod(p, 0o664); err != nil {
		t.Fatal(err)
	}
	if r := checkHubConfig(p, os.Getuid()); r.ok || !strings.Contains(r.detail, "writable by group or others") {
		t.Fatalf("0664: %+v", r)
	}
	if err := os.Chmod(p, 0o444); err != nil {
		t.Fatal(err)
	}
	if r := checkHubConfig(p, os.Getuid()); !r.ok {
		t.Fatalf("0444: %+v", r)
	}
	if r := checkHubConfig(p, os.Getuid()+1); r.ok || !strings.Contains(r.detail, "neither the hub's user") {
		t.Fatalf("another user's: %+v", r)
	}
	// A directory another user may write: the config could be replaced.
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if r := checkHubConfig(p, os.Getuid()); r.ok || !strings.Contains(r.detail, "directory") {
		t.Fatalf("writable parent: %+v", r)
	}
}

func TestCheckHubState(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	uid := os.Getuid()
	if r := checkHubState(&config.App{}, st, uid); !r.ok {
		t.Fatalf("pass: %+v", r)
	}
	if r := checkHubState(&config.App{}, st, 0); r.ok || !strings.Contains(r.detail, "root") {
		t.Fatalf("root: %+v", r)
	}
	if r := checkHubState(&config.App{}, st, uid+1); r.ok || !strings.Contains(r.detail, "does not belong to the hub's user") {
		t.Fatalf("another user's: %+v", r)
	}
	key := identity.Path(identity.Dir(st.Dir))
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkHubState(&config.App{}, st, uid); r.ok || !strings.Contains(r.detail, "not 0600") {
		t.Fatalf("key 0644: %+v", r)
	}
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	// Anything a hub does not write fails the row: an instance's push keys
	// or agent registry among them.
	for _, p := range []string{st.CAKey(), st.Agents(), filepath.Join(st.PushDir(), "vapid.json")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := checkHubState(&config.App{}, st, uid); r.ok || !strings.Contains(r.detail, "is not something a hub keeps") {
			t.Fatalf("%s: %+v", p, r)
		}
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(st.PushDir()); err != nil {
		t.Fatal(err)
	}
	if r := checkHubState(&config.App{}, st, uid); !r.ok {
		t.Fatalf("cleaned: %+v", r)
	}
	if r := checkHubState(&config.App{}, state.ForConfig(filepath.Join(dir, "none")), uid); r.ok || !strings.Contains(r.detail, "does not exist") {
		t.Fatalf("missing: %+v", r)
	}
}

func TestCheckHubRunning(t *testing.T) {
	_, st, _ := hubWithIdentity(t)
	if r := checkHubRunning(st); r.ok || !strings.Contains(r.detail, "not running") {
		t.Fatalf("no pid: %+v", r)
	}
	if err := os.WriteFile(st.PID(), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkHubRunning(st); r.ok || !strings.Contains(r.detail, "not a socket") {
		t.Fatalf("no socket: %+v", r)
	}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := os.Chmod(st.OperatorSock(), 0o666); err != nil {
		t.Fatal(err)
	}
	if r := checkHubRunning(st); r.ok || !strings.Contains(r.detail, "not 0600") {
		t.Fatalf("socket 0666: %+v", r)
	}
	if err := os.Chmod(st.OperatorSock(), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkHubRunning(st); !r.ok {
		t.Fatalf("running: %+v", r)
	}
	// A killed hub leaves its socket file and its pid file, and the pid may
	// be another process's now: nothing answers on the socket.
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	ln.Close()
	if r := checkHubRunning(st); r.ok || !strings.Contains(r.detail, "nothing answers") {
		t.Fatalf("stale socket: %+v", r)
	}
}

func TestCheckHubExposure(t *testing.T) {
	app := loadNoJailHub(t, writeNoJailHub(t, ""))
	if r := checkHubExposure(app); !r.ok || !strings.Contains(r.detail, "firewall") {
		t.Fatalf("loopback: %+v", r)
	}
	app.Remote.Bind = "0.0.0.0"
	if r := checkHubExposure(app); r.ok || !strings.Contains(r.detail, "not loopback") {
		t.Fatalf("0.0.0.0: %+v", r)
	}
	app.Remote.Bind = "192.0.2.1"
	if r := checkHubExposure(app); r.ok {
		t.Fatalf("192.0.2.1: %+v", r)
	}
	app.Remote.Bind = ""
	app.Remote.TrustForwardedHost = true
	if r := checkHubExposure(app); r.ok {
		t.Fatalf("trust_forwarded_host: %+v", r)
	}
}

func TestCheckHubRemoteFix(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	r := checkHubRemote(context.Background(), loadNoJailHub(t, dir), st, hubProbes())
	if r.ok || r.fix != hubRestartFix {
		t.Fatalf("%+v", r)
	}
}

// The hub's chat state row fails as hub serve would on a chat
// store with no format file, and names the hub's start, not lever start.
func TestCheckHubChatState(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	app := loadNoJailHub(t, dir)
	if r := checkChatState(app, st); !r.ok {
		t.Fatalf("no chat state: %+v", r)
	}
	if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
		t.Fatal(err)
	}
	r := checkChatState(app, st)
	if r.ok || !strings.Contains(r.fix, "lever hub serve") || strings.Contains(r.fix, "lever start") {
		t.Fatalf("a store with no format: %+v", r)
	}
}

// The peer addresses row lists each pinned instance's page address and
// the pins with none; no row when no pin has one.
func TestCheckPeerAddresses(t *testing.T) {
	const a, b = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	app := &config.App{Chat: config.Chat{Instances: []config.ChatInstancePin{{Instance: a, Name: "lab"}, {Instance: b}}}}
	if r := checkPeerAddresses(app); r.name != "" {
		t.Fatalf("no url: %+v", r)
	}
	app.Chat.Instances[0].URL = "https://lab.example.com"
	r := checkPeerAddresses(app)
	if r.name != "peer addresses" || !r.ok || r.detail != "the chat page links agents of lab https://lab.example.com; no address for "+b+" (its agents show no link)" {
		t.Fatalf("instance: %+v", r)
	}
	app.Chat.Instances[0].Frames = true
	if r := checkPeerAddresses(app); !strings.Contains(r.detail, "shows terminals in place of lab (") {
		t.Fatalf("frames: %+v", r)
	}
	hub := &config.App{Hub: &config.Hub{}, Chat: config.Chat{Serve: &config.ChatServe{Instances: []config.ChatServeInstance{{Instance: b, URL: "https://b.example.com:8445"}}}}}
	if r := checkPeerAddresses(hub); r.detail != "the chat page links agents of "+b+" https://b.example.com:8445" {
		t.Fatalf("hub: %+v", r)
	}
}

// The remote frames row: none without hub_origins, the origins, and a
// warning when the page is served under a path.
func TestCheckHubOrigins(t *testing.T) {
	app := &config.App{Remote: config.Remote{Enabled: true, BaseURL: "https://lab.example.com"}}
	if r := checkHubOrigins(app); r.name != "" {
		t.Fatalf("none: %+v", r)
	}
	app.Remote.HubOrigins = []string{"https://hub.example.com"}
	if r := checkHubOrigins(app); !r.ok || r.fix != "" || !strings.Contains(r.detail, "https://hub.example.com") || !strings.Contains(r.detail, "watch only") {
		t.Fatalf("one: %+v", r)
	}
	app.Remote.HubTyping = true
	if r := checkHubOrigins(app); !r.ok || strings.Contains(r.detail, "watch only") || !strings.Contains(r.detail, "with typing") {
		t.Fatalf("typing: %+v", r)
	}
	app.Remote.BaseURL = "https://front.example.com/s/lab"
	if r := checkHubOrigins(app); r.fix == "" || !strings.Contains(r.detail, "has a path") {
		t.Fatalf("path: %+v", r)
	}
}

// The chat frames row: none without chat_origins, then the origins and
// whether a person may write there.
func TestCheckChatOrigins(t *testing.T) {
	app := &config.App{Remote: config.Remote{Enabled: true}}
	if r := checkChatOrigins(app); r.name != "" {
		t.Fatalf("none: %+v", r)
	}
	app.Remote.ChatOrigins = []string{"https://work.example.com"}
	if r := checkChatOrigins(app); !r.ok || !strings.Contains(r.detail, "read only") || !strings.Contains(r.detail, "https://work.example.com") {
		t.Fatalf("one: %+v", r)
	}
	app.Remote.ChatWriting = true
	if r := checkChatOrigins(app); !r.ok || strings.Contains(r.detail, "read only") {
		t.Fatalf("writing: %+v", r)
	}
}

// The wake commands row: none without a command, then each last run, and a
// warning for one that failed (not one the hub's stop cut short).
func TestCheckWakes(t *testing.T) {
	st, now := state.ForConfig(t.TempDir()), time.Now().UTC()
	in := config.ChatServeInstance{Instance: "22222222-2222-4222-8222-222222222222", Name: "lab"}
	app := func() *config.App {
		return &config.App{Hub: &config.Hub{}, Chat: config.Chat{Serve: &config.ChatServe{Instances: []config.ChatServeInstance{in}}}}
	}
	if r := checkWakes(app(), st, now); r.name != "" {
		t.Fatalf("none: %+v", r)
	}
	in.Wake = &config.ChatWake{Command: []string{"/bin/true"}}
	if r := checkWakes(app(), st, now); !r.ok || r.fix != "" || r.detail != "lab: not run yet" {
		t.Fatalf("not run: %+v", r)
	}
	if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		wake brokerctl.Wake
		warn bool
		want string
	}{
		{brokerctl.Wake{At: now, OK: true, Result: "exit 0"}, false, "exit 0"},
		{brokerctl.Wake{At: now, Result: brokerctl.WakeStopped}, false, "stopped with the hub"},
		{brokerctl.Wake{At: now, Result: "exit status 7"}, true, "exit status 7"},
		{brokerctl.Wake{At: now, Result: brokerctl.WakeRunning}, false, "running"},
		{brokerctl.Wake{At: now.Add(-time.Hour), Result: brokerctl.WakeRunning}, false, "the hub stopped before it ended"},
	} {
		b, err := json.Marshal(map[string]brokerctl.Wake{in.Instance: c.wake})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.ChatWakes(), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := checkWakes(app(), st, now); (r.fix != "") != c.warn || !strings.HasSuffix(r.detail, " UTC, "+c.want) {
			t.Errorf("%+v: %+v", c.wake, r)
		}
	}
	if err := os.WriteFile(st.ChatWakes(), []byte("{no"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkWakes(app(), st, now); r.fix == "" {
		t.Fatalf("malformed: %+v", r)
	}
}
