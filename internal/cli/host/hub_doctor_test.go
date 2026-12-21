package host

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/backend"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

func loadNoJailHub(t *testing.T, dir string) *config.App {
	t.Helper()
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func noAdminState(context.Context) (chatserver.AdminState, error) {
	return chatserver.AdminState{}, errors.New("no admin socket")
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
	for _, c := range runHubDoctorChecks(context.Background(), app, filepath.Join(dir, config.CanonicalName), st, hubProbes(), noAdminState, os.Getuid()) {
		names = append(names, c.name)
	}
	want := []string{"hub config", "hub state", "hub", "remote access", "remote exposure", "chat server", "chat", "room admin", "room book"}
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
	if r := checkHubConfig(p, os.Getuid()); r.ok || !strings.Contains(r.detail, "another user may change") {
		t.Fatalf("0664: %+v", r)
	}
	if err := os.Chmod(p, 0o444); err != nil {
		t.Fatal(err)
	}
	if r := checkHubConfig(p, os.Getuid()); !r.ok {
		t.Fatalf("0444: %+v", r)
	}
	if r := checkHubConfig(p, os.Getuid()+1); r.ok || !strings.Contains(r.detail, "neither you") {
		t.Fatalf("another user's: %+v", r)
	}
	// A root-owned config, read-only for the hub's user, is accepted.
	if !hubConfigOwnerOK(0, 1000) || !hubConfigOwnerOK(1000, 1000) || hubConfigOwnerOK(1001, 1000) {
		t.Fatal("hubConfigOwnerOK")
	}
}

func TestCheckHubState(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	uid := os.Getuid()
	if r := checkHubState(st, uid); !r.ok {
		t.Fatalf("pass: %+v", r)
	}
	if r := checkHubState(st, 0); r.ok || !strings.Contains(r.detail, "root") {
		t.Fatalf("root: %+v", r)
	}
	if r := checkHubState(st, uid+1); r.ok || !strings.Contains(r.detail, "not to you") {
		t.Fatalf("another user's: %+v", r)
	}
	key := identity.Path(identity.Dir(st.Dir))
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkHubState(st, uid); r.ok || !strings.Contains(r.detail, "not 0600") {
		t.Fatalf("key 0644: %+v", r)
	}
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.CAKey(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkHubState(st, uid); r.ok || !strings.Contains(r.detail, "left from an instance with agents") {
		t.Fatalf("ca.key: %+v", r)
	}
	if r := checkHubState(state.ForConfig(filepath.Join(dir, "none")), uid); r.ok || !strings.Contains(r.detail, "does not exist") {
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

func TestCheckHubRoomsAdmin(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	app := loadNoJailHub(t, dir)
	if r := checkHubRoomsAdmin(app, st, noAdminState); !r.ok || r.fix == "" {
		t.Fatalf("no admin socket is a warning: %+v", r)
	}
	app.Chat.Server.AdminSocket = filepath.Join(t.TempDir(), "admin", "admin.sock")
	if r := checkHubRoomsAdmin(app, st, noAdminState); r.ok {
		t.Fatalf("a missing admin socket: %+v", r)
	}
}
