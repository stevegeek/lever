package brokerctl

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

// hubTestApp loads a hub config whose chat server is a closed loopback port
// (chat is on, the server unreachable), and its state.
func hubTestApp(t *testing.T) (*config.App, state.State) {
	t.Helper()
	card := testServerCard(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "relay.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "name: hub\nhub: {}\nchat:\n  server:\n    url: https://127.0.0.1:1\n    card: relay.card.json\n    fingerprint: \"" +
		card.Fingerprint() + "\"\n  instances:\n    - {instance: " + hubTestID + ", fingerprint: \"" + hubTestFP + "\"}\n" +
		"remote:\n  enabled: true\n  base_url: https://hub.example.com\n  allowed_users: [boss@example.com, {login: other@example.com, handle: other}]\n"
	p := filepath.Join(root, "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadHubAware(p)
	if err != nil {
		t.Fatal(err)
	}
	return app, state.ForConfig(root)
}

// A hub's rooms table has no manager, the hub's operators and pins, and
// passes the rooms package's check.
func TestRoomsConfigHub(t *testing.T) {
	app, _ := hubTestApp(t)
	c := RoomsConfig(app)
	if c.Manager != "" || !c.NoManager || len(c.Workers) != 0 || len(c.Named) != 0 {
		t.Fatalf("hub rooms config %+v", c)
	}
	if strings.Join(c.Operators, ",") != "boss@example.com,other@example.com" || c.Handles["other@example.com"] != "other" {
		t.Fatalf("operators %v handles %v", c.Operators, c.Handles)
	}
	if c.Pins[hubTestID] == "" {
		t.Fatalf("pins %v", c.Pins)
	}
	if err := checkRooms(c); err != nil {
		t.Fatal(err)
	}
}

// A hub has no tree, so its state is never inside one, whatever the
// working directory is.
func TestStateInsideTreeHub(t *testing.T) {
	app, st := hubTestApp(t)
	t.Chdir(filepath.Dir(st.Dir))
	if inside, err := StateInsideTreeErr(app, st); inside || err != nil {
		t.Fatalf("inside %v err %v", inside, err)
	}
}

func TestCheckHubState(t *testing.T) {
	_, st := hubTestApp(t)
	uid := os.Geteuid()
	if err := CheckHubState(st, false, false, uid); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, false, uid); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, false, uid+1); err == nil || !strings.Contains(err.Error(), "does not belong to the hub's user") {
		t.Fatalf("another owner: %v", err)
	}
	if err := os.Chmod(st.Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, false, uid); err == nil || !strings.Contains(err.Error(), "open to other users") {
		t.Fatalf("0750: %v", err)
	}
	if err := os.Chmod(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Every entry a hub writes passes.
	for _, p := range hubStateEntries(st, false, false) {
		if err := os.WriteFile(filepath.Join(st.Dir, filepath.Base(p)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := CheckHubState(st, false, false, uid); err != nil {
		t.Fatalf("a hub's own entries: %v", err)
	}
	if err := os.Remove(filepath.Join(st.Dir, filepath.Base(st.ChatRecords()))); err != nil {
		t.Fatal(err)
	}
	// Anything else is refused: what an instance with agents leaves, and a
	// file no version writes.
	for _, p := range []string{st.CAKey(), st.BrokerKey(), st.RuntimeAgents(), st.DirectiveSock(), st.Agents(),
		filepath.Join(st.PushDir(), "vapid.json"), filepath.Join(st.MsgStore(), "x"),
		filepath.Join(st.MessageQueue(), "x"), st.Revocation(), filepath.Join(st.Dir, ".tmp-1")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := CheckHubState(st, false, false, uid); err == nil || !strings.Contains(err.Error(), "is not something a hub keeps") {
			t.Fatalf("%s: %v", p, err)
		}
		rel, _ := filepath.Rel(st.Dir, p)
		if err := os.RemoveAll(filepath.Join(st.Dir, strings.Split(rel, string(filepath.Separator))[0])); err != nil {
			t.Fatal(err)
		}
	}
	// The chat server's directory and socket only with chat.serve: a hub
	// on another's server writes neither, and an old instance's chat store
	// there is refused.
	if err := os.MkdirAll(filepath.Join(st.ChatStore(), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, false, uid); err == nil || !strings.Contains(err.Error(), "is not something a hub keeps") {
		t.Fatalf("chat/ without chat.serve: %v", err)
	}
	// The rooms made on the page are records (on any server): a room
	// book is not a hub's, and is named as an earlier pre-release's.
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, true, false, uid); err == nil || !strings.Contains(err.Error(), "rooms is the room book of an earlier 2.0 pre-release") {
		t.Fatalf("a room book: %v", err)
	}
	if err := os.Remove(st.RoomBook()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(st.ChatRecords(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, true, false, uid); err != nil {
		t.Fatalf("chat/ with chat.serve: %v", err)
	}
	if err := CheckHubState(st, false, false, uid); err == nil {
		t.Fatal("chat-records without chat.serve")
	}
	if err := os.RemoveAll(st.ChatRecords()); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(st.ChatDir()); err != nil {
		t.Fatal(err)
	}
	// The push key and subscriptions only with remote.push, and never
	// through a link.
	if err := os.Mkdir(st.PushDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, true, uid); err != nil {
		t.Fatalf("push/ with push on: %v", err)
	}
	if err := CheckHubState(st, false, false, uid); err == nil || !strings.Contains(err.Error(), "is not something a hub keeps") {
		t.Fatalf("push/ with push off: %v", err)
	}
	if err := os.Remove(st.PushDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), st.PushDir()); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, true, uid); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a linked push/: %v", err)
	}
	if err := os.Remove(st.PushDir()); err != nil {
		t.Fatal(err)
	}
	// A symbolic link among the allowed names.
	if err := os.Remove(st.Log()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "log"), st.Log()); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(st, false, false, uid); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("linked log: %v", err)
	}
	link := state.State{Dir: filepath.Join(t.TempDir(), "link")}
	if err := os.Symlink(st.Dir, link.Dir); err != nil {
		t.Fatal(err)
	}
	if err := CheckHubState(link, false, false, uid); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symlink: %v", err)
	}
}

func TestServeHubRefusesAnInstance(t *testing.T) {
	app := centralApp(t, testServerCard(t), "")
	err := ServeHub(context.Background(), app, state.ForConfig(t.TempDir()), "test", func(context.Context) error {
		t.Error("the page ran")
		return nil
	})
	if !errors.Is(err, ErrNotHub) {
		t.Fatalf("err %v", err)
	}
}

// Chat off is an error that names why, and nothing is bound.
func TestServeHubChatOff(t *testing.T) {
	app, st := hubTestApp(t)
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Another process's identity lock: chat is off.
	held, err := identity.Lock(identity.Dir(st.Dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	err = ServeHub(context.Background(), app, st, "test", func(context.Context) error {
		t.Error("the page ran")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "chat is off: ") || !strings.Contains(err.Error(), "a hub serves nothing without it") {
		t.Fatalf("err %v", err)
	}
	// A hub has no lever stop: the reason names the identity lock instead.
	if !strings.Contains(err.Error(), "identity lock") || strings.Contains(err.Error(), "lever stop") {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Lstat(st.OperatorSock()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("operator socket: %v", err)
	}
}

// ServeHub binds the 0600 operator socket with the hub's routes only, runs
// the page beside it, and ends when the page does, with its error. It
// leaves no CA, broker key, agent records, usage ledger, queue or tool logs.
func TestServeHubServesAndEnds(t *testing.T) {
	app, st := hubTestApp(t)
	errPage := errors.New("page stopped")
	err := ServeHub(context.Background(), app, st, "test", func(ctx context.Context) error {
		fi, err := os.Stat(st.OperatorSock())
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("operator socket: %v %v", fi, err)
		}
		if fi, err := os.Stat(st.Dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("state dir: %v %v", fi, err)
		}
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", st.OperatorSock())
			}}}
		for path, want := range map[string]int{
			broker.PathOperatorAgentsState: http.StatusNotFound,
			broker.PathOperatorHealth:      http.StatusNotFound,
			"/bootstrap":                   http.StatusNotFound,
		} {
			resp, err := c.Get("http://lever" + path)
			if err != nil {
				t.Errorf("GET %s: %v", path, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, want)
			}
		}
		return errPage
	})
	if !errors.Is(err, errPage) {
		t.Fatalf("err %v", err)
	}
	for _, p := range []string{st.OperatorSock(), st.PID(), st.CAKey(), st.BrokerKey(), st.RuntimeDir(),
		st.UsageLedger(), st.MessageQueue(), st.ToolLogDir(), st.ChatDir()} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after the hub: %v", p, err)
		}
	}
	if _, err := os.Stat(st.Log()); err != nil {
		t.Errorf("broker.log: %v", err)
	}
	// What the hub left is what a hub may keep: it starts again.
	if err := CheckHubState(st, false, false, os.Geteuid()); err != nil {
		t.Errorf("after a run: %v", err)
	}
}
