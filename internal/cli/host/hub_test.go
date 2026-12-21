package host

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hostledger"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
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
	c := hubRemoteConfig(app, state.ForConfig(dir), nil)
	if c.Hub != "hub" || c.ChatAgent != "" || c.Chat == nil || c.RoomAdmin == nil || c.LoginCurrent == nil {
		t.Fatalf("config %+v", c)
	}
	if c.AgentRecords != nil || c.Spawned != nil || c.Wake != nil || c.Files != nil || c.Voice != nil || c.Push != nil ||
		c.Terminal != nil || c.Spawner != nil || c.ManagerVerb != nil || c.AgentVerb != nil || len(c.Workers) > 0 || len(c.Contacts) > 0 {
		t.Fatalf("a hub's proxy has an agent source: %+v", c)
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
