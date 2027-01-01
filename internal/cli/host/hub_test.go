package host

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

func runRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), err
}

// hubWithIdentity is a hub's directory whose state holds an instance id and
// an identity, as a first hub serve leaves them.
func hubWithIdentity(t *testing.T) (dir string, st state.State, id *identity.Identity) {
	t.Helper()
	dir = writeNoJailHub(t, "")
	st = state.ForConfig(dir)
	iid, err := st.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err = identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	return dir, st, id
}

func TestHubServeRefusesAnInstance(t *testing.T) {
	dir := writeInstance(t, "")
	_, err := runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
	if !errors.Is(err, brokerctl.ErrNotHub) {
		t.Fatalf("err %v", err)
	}
}

// Chat off (here: another process holds the identity) ends hub serve with
// an error that names why, in process, before anything is bound.
func TestHubServeExitsWhenChatIsOff(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	_, err = runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
	if err == nil || !strings.Contains(err.Error(), "chat is off: ") {
		t.Fatalf("err %v", err)
	}
	for _, p := range []string{st.OperatorSock(), st.PID(), st.RemotePID()} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v", p, err)
		}
	}
	// The grants were written before the start, so the page admits its logins.
	if g, err := st.LoadRemoteGrants(); err != nil || !g.Enabled || g.Logins["boss@example.com"] == "" {
		t.Errorf("grants %+v %v", g, err)
	}
}

// A second hub on the same directory exits naming the first, and leaves
// its socket alone.
func TestHubServeOnePerDirectory(t *testing.T) {
	dir, st, _ := hubWithIdentity(t)
	unlock, err := hostledger.TryLockFileAs(st.ConversationLock(), "lever hub serve (pid 1)")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := os.WriteFile(st.OperatorSock(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
	if err == nil || !strings.Contains(err.Error(), "lever hub serve (pid 1) holds this hub's state directory") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Lstat(st.OperatorSock()); err != nil {
		t.Fatalf("the first hub's socket: %v", err)
	}
}

// The page's listener is loopback whatever the config says: the flag is
// false in code, and the listener refuses a wider bind.
func TestHubServeForcesLoopback(t *testing.T) {
	dir := writeNoJailHub(t, "")
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	app.Remote.Bind = "0.0.0.0" // past validation, as a bug would put it
	app.Remote.AllowWildcardBind = true
	sc := hubServeConfig(app, state.ForConfig(dir), http.NotFoundHandler())
	if sc.AllowNonLoopback || sc.Stamp != nil {
		t.Fatalf("serve config %+v", sc)
	}
	sc.Port = 0
	err = remoteproxy.Serve(context.Background(), sc)
	if err == nil || !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("Serve: %v", err)
	}
}

// A hub's proxy has the hub's name, no manager and no agent source.
func TestHubRemoteConfig(t *testing.T) {
	dir := writeNoJailHub(t, "")
	app, err := config.LoadHubAware(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	c := hubRemoteConfig(app, state.ForConfig(dir), nil, &remoteproxy.Push{})
	if c.Hub != "hub" || c.Push == nil || c.Spawned != nil || c.ChatAgent != "" || c.Chat == nil || c.RoomAdmin == nil || c.LoginCurrent == nil {
		t.Fatalf("config %+v", c)
	}
	// Every field of the proxy's config is read here, so one added to
	// remoteproxy.Config later (an agent source, a trust switch) fails this
	// test when a hub sets it, until it is listed as a hub's.
	hubFields := []string{"ServeHost", "ListenPort", "AllowedUsers", "LoginCurrent", "IdentityHeader", "BindHost", "Audit",
		"Chat", "Operators", "Handles", "ChatCentral", "RoomAdmin", "Hub", "Push"}
	v := reflect.ValueOf(c)
	for i := range v.NumField() {
		if f := v.Type().Field(i); !v.Field(i).IsZero() && !slices.Contains(hubFields, f.Name) {
			t.Errorf("a hub's proxy sets %s", f.Name)
		}
	}
}

// A malformed or unpaired push test host stops hub serve; a fault in the
// push files does not: the hub goes on (here until chat fails) with push off
// and says how to fix it.
func TestHubServePush(t *testing.T) {
	on := "  push:\n    enabled: true\n    subject: mailto:op@example.com\n"
	serve := func(t *testing.T, extra string, setup func(st state.State)) (string, error) {
		t.Helper()
		dir := writeNoJailHub(t, extra)
		st := state.ForConfig(dir)
		iid, err := st.EnsureInstanceID()
		if err != nil {
			t.Fatal(err)
		}
		held, err := identity.Lock(identity.Dir(st.Dir))
		if err != nil {
			t.Fatal(err)
		}
		defer held.Unlock() // held: chat is off, so serve returns
		if _, err := identity.Create(held, iid); err != nil {
			t.Fatal(err)
		}
		if setup != nil {
			setup(st)
		}
		return runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
	}
	if _, err := serve(t, on+"    test_hosts: [\"127.0.0.1:9447\"]\n", nil); err == nil || !strings.Contains(err.Error(), "TEST ONLY") {
		t.Fatalf("test_hosts with no environment variable: %v", err)
	}
	var push string
	if _, err := serve(t, on, func(st state.State) { push = st.PushDir() }); err == nil || !strings.Contains(err.Error(), "chat is off") {
		t.Fatalf("push on: %v", err)
	}
	for p, want := range map[string]os.FileMode{push: 0o700, filepath.Join(push, "vapid.key"): 0o600} {
		if fi, err := os.Lstat(p); err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: %v %v, want %v", p, fi, err, want)
		}
	}
	out, err := serve(t, on, func(st state.State) {
		if err := os.Mkdir(st.PushDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st.PushDir(), "vapid.key"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "chat is off") || !strings.Contains(out, "push stays off") || !strings.Contains(out, "restart the hub's service") {
		t.Fatalf("a broken key: %v\n%s", err, out)
	}
}

// hub serve refuses root before it touches anything.
func TestHubServeRefusesRoot(t *testing.T) {
	dir := writeNoJailHub(t, "")
	hubEUID = func() int { return 0 }
	t.Cleanup(func() { hubEUID = os.Geteuid })
	_, err := runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
	if err == nil || !strings.Contains(err.Error(), "refusing to run as root") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Lstat(state.ForConfig(dir).Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state dir made as root: %v", err)
	}
}

// hub serve refuses a state directory that holds anything a hub does not
// write, a config directory another user may write, and a state directory
// of another user.
func TestHubServeRefusesForeignState(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(t *testing.T, dir string, st state.State)
		want  string
	}{
		"push keys": {func(t *testing.T, _ string, st state.State) {
			if err := os.MkdirAll(st.PushDir(), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "is not something a hub keeps"},
		"agent registry": {func(t *testing.T, _ string, st state.State) {
			if err := os.WriteFile(st.Agents(), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "is not something a hub keeps"},
		"writable parent": {func(t *testing.T, dir string, _ state.State) {
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
		}, "writable by group or others"},
		"another user's state": {func(t *testing.T, _ string, _ state.State) {
			hubEUID = func() int { return os.Geteuid() + 1 }
			t.Cleanup(func() { hubEUID = os.Geteuid })
		}, "does not belong to the hub's user"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, st, _ := hubWithIdentity(t)
			tc.setup(t, dir, st)
			_, err := runRoot(t, "hub", "serve", filepath.Join(dir, config.CanonicalName))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if _, err := os.Lstat(st.OperatorSock()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("operator socket: %v", err)
			}
		})
	}
}

// identity works on a hub, and a busy identity names the hub's service,
// never lever stop.
func TestIdentityOnAHub(t *testing.T) {
	dir, st, id := hubWithIdentity(t)
	cfg := filepath.Join(dir, config.CanonicalName)
	out, err := runIdentity(t, "show", cfg)
	if err != nil || !strings.Contains(out, id.Card(identity.KindInstance, "hub", "").Fingerprint()) {
		t.Fatalf("show: %v %s", err, out)
	}
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	_, err = runIdentity(t, "rotate", cfg)
	held.Unlock()
	if err == nil || !strings.Contains(err.Error(), "the hub is running") || strings.Contains(err.Error(), "lever stop") {
		t.Fatalf("rotate while busy: %v", err)
	}
	out, err = runIdentity(t, "rotate", cfg)
	if err != nil || !strings.Contains(out, "restart its service") || strings.Contains(out, "lever stop") {
		t.Fatalf("rotate: %v %s", err, out)
	}
}

// remote status reads a hub's config.
func TestRemoteStatusOnAHub(t *testing.T) {
	dir := writeNoJailHub(t, "")
	out, err := runRoot(t, "remote", "status", filepath.Join(dir, config.CanonicalName))
	if err != nil || !strings.Contains(out, "proxy: not running") || !strings.Contains(out, "serve URL: https://hub.example.com") {
		t.Fatalf("remote status: %v %s", err, out)
	}
}
