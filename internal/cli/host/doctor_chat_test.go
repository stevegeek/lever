package host

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/brokerctl"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

func messageStoreFixture(t *testing.T, users ...string) (*config.App, state.State) {
	t.Helper()
	root := t.TempDir()
	tree := filepath.Join(root, "workspace")
	st := state.ForConfig(root)
	for _, d := range []string{tree, st.Dir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return &config.App{Tree: tree, Remote: config.Remote{Enabled: true, AllowedUsers: remoteUsers(users...)}}, st
}

func TestCheckMessageStore(t *testing.T) {
	t.Run("remote off still checks the store: msg send uses it", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		app.Remote.Enabled = false
		if r := checkChatStore(app, st); !r.ok || r.fix != "" || !strings.Contains(r.detail, "no message yet") {
			t.Fatalf("row = %+v, want a plain pass", r)
		}
	})
	t.Run("state inside the tree fails", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		app.Tree = filepath.Dir(st.Dir)
		if r := checkChatStore(app, st); r.ok || !strings.Contains(r.detail, "no web chat") || !strings.Contains(r.detail, "msg send") {
			t.Fatalf("row = %+v, want a failure", r)
		}
	})
	t.Run("no message yet", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		if r := checkChatStore(app, st); !r.ok || r.fix != "" || !strings.Contains(r.detail, "no message yet") {
			t.Fatalf("row = %+v", r)
		}
	})
	t.Run("a safe directory passes", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		if err := os.MkdirAll(filepath.Join(st.ChatStore(), "0123"), 0o700); err != nil {
			t.Fatal(err)
		}
		if r := checkChatStore(app, st); !r.ok || r.fix != "" || !strings.Contains(r.detail, "1 rooms") {
			t.Fatalf("row = %+v, want a pass", r)
		}
	})
	t.Run("a group-writable directory fails", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		if err := os.MkdirAll(st.ChatStore(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(st.ChatStore(), 0o770); err != nil {
			t.Fatal(err)
		}
		if r := checkChatStore(app, st); r.ok || !strings.Contains(r.fix, "chmod 700") {
			t.Fatalf("row = %+v, want a failure", r)
		}
	})
	t.Run("a symlink fails", func(t *testing.T) {
		app, st := messageStoreFixture(t, "op@example.com")
		if err := os.MkdirAll(st.ChatDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), st.ChatStore()); err != nil {
			t.Fatal(err)
		}
		if r := checkChatStore(app, st); r.ok {
			t.Fatalf("row = %+v, want a failure", r)
		}
	})
}

func remoteUsers(logins ...string) []config.RemoteUser {
	out := make([]config.RemoteUser, len(logins))
	for i, l := range logins {
		out[i] = config.RemoteUser{Login: l}
	}
	return out
}

func TestCheckChatLabels(t *testing.T) {
	tree := t.TempDir()
	app := &config.App{Name: "boss", Tree: tree, Workers: []config.Worker{{Name: "w1"}},
		Remote: config.Remote{Enabled: true, LabelsFile: "labels.json"}}
	p := filepath.Join(tree, "labels.json")
	write := func(b []byte) func() {
		return func() {
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		setup    func()
		warn     bool
		contains string
	}{
		"absent":    {func() {}, false, "absent"},
		"good":      {write([]byte(`{"w1":"a","boss":"b","zz":"c"}`)), false, "2 label(s) for known agents in labels.json (1 other name(s) ignored)"},
		"not json":  {write([]byte(`[1]`)), true, "is not a JSON object of strings"},
		"too big":   {write(bytes.Repeat([]byte(" "), 16<<10+1)), true, "is larger than 16 KiB"},
		"symlink":   {func() { _ = os.Symlink("/etc/hosts", p) }, true, "symbolic link"},
		"directory": {func() { _ = os.Mkdir(p, 0o755) }, true, "is not a regular file"},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.RemoveAll(p)
			tc.setup()
			r := checkChatLabels(app)
			// A bad file is a warning: a passing row that carries a fix.
			if !r.ok || (r.fix != "") != tc.warn || !strings.Contains(r.detail, tc.contains) || r.name != "chat labels" {
				t.Fatalf("%+v", r)
			}
		})
	}
	app.Remote.LabelsFile = ""
	if r := checkChatLabels(app); !r.ok || !strings.Contains(r.detail, "not set") {
		t.Fatalf("unset: %+v", r)
	}
}

func TestCheckAgentMessages(t *testing.T) {
	tree := t.TempDir()
	st := state.State{Dir: t.TempDir()}
	app := &config.App{Name: "x", Tree: tree, Remote: config.Remote{Enabled: true,
		AllowedUsers: []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"x"}}}}}
	if r := checkAgentMessages(app, st, agentMsgsLive{}); !r.ok || !strings.Contains(r.detail, "off") {
		t.Fatalf("off: %+v", r)
	}
	app.Remote.AgentMessages.Enabled = true
	r := checkAgentMessages(app, st, agentMsgsLive{})
	if !r.ok || !strings.Contains(r.detail, "c@x (x)") || !strings.Contains(r.detail, "follow_up_after 24h,") ||
		!strings.Contains(r.detail, "max_open 2,") || !strings.Contains(r.detail, "max_chars 4000") || !strings.Contains(r.detail, "image") {
		t.Fatalf("on: %+v", r)
	}
	if strings.Contains(r.detail, "op@x") {
		t.Fatalf("an operator is not a contact: %+v", r)
	}
	app.Remote.AgentMessages.FollowUpAfter = 90 * time.Minute
	if r := checkAgentMessages(app, st, agentMsgsLive{}); !strings.Contains(r.detail, "follow_up_after 1h30m0s") {
		t.Fatalf("a duration that is not whole hours: %+v", r)
	}
	inside := state.State{Dir: filepath.Join(tree, ".lever-state")}
	if r := checkAgentMessages(app, inside, agentMsgsLive{}); r.ok {
		t.Fatalf("state inside the tree must fail: %+v", r)
	}
}

// While the setting is on the row names a broker or proxy started with another
// config; while off, only a process running with agent messages on.
func TestCheckAgentMessagesNamesAStaleProcess(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	users := []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"x"}}}
	off := &config.App{Name: "x", Tree: t.TempDir(), Remote: config.Remote{Enabled: true, AllowedUsers: users}}
	on := *off
	on.Remote.AgentMessages.Enabled = true
	other := *off
	other.Workers = []config.Worker{{Name: "w9"}} // another config, setting off
	broker := func(a *config.App) func() (string, bool) {
		return func() (string, bool) { return brokerctl.ConfigHash(a), true }
	}
	proxy := func(a *config.App) func(string) (bool, bool) {
		return func(h string) (bool, bool) { return true, h == brokerctl.RemoteConfigHash(a, st) }
	}
	none := func() (string, bool) { return "", false }
	noProxy := func(string) (bool, bool) { return false, false }
	for name, tc := range map[string]struct {
		cfg   *config.App
		live  agentMsgsLive
		stale string
	}{
		"on, current":            {&on, agentMsgsLive{broker(&on), proxy(&on)}, ""},
		"on, nothing runs":       {&on, agentMsgsLive{none, noProxy}, ""},
		"on, both started off":   {&on, agentMsgsLive{broker(off), proxy(off)}, "broker and remote proxy"},
		"on, proxy started off":  {&on, agentMsgsLive{broker(&on), proxy(off)}, "running remote proxy started"},
		"off, current":           {off, agentMsgsLive{broker(off), proxy(off)}, ""},
		"off, both started on":   {off, agentMsgsLive{broker(&on), proxy(&on)}, "broker and remote proxy"},
		"off, other config":      {off, agentMsgsLive{broker(&other), proxy(&other)}, ""},
		"off, broker started on": {off, agentMsgsLive{broker(&on), proxy(off)}, "running broker started"},
	} {
		r := checkAgentMessages(tc.cfg, st, tc.live)
		if !r.ok || (tc.stale == "") != (r.fix == "") || !strings.Contains(r.detail, tc.stale) {
			t.Errorf("%s: %+v", name, r)
		}
		if tc.stale != "" && !strings.Contains(r.detail, "`lever init` + `lever apply`") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

// Without remote access the setting cannot be on, so the broker is not probed.
func TestCheckAgentMessagesSkipsTheBrokerProbeWhenItCannotBeOn(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	app := &config.App{Name: "x", Tree: t.TempDir()}
	probed := false
	live := agentMsgsLive{brokerHash: func() (string, bool) { probed = true; return "", false }}
	if r := checkAgentMessages(app, st, live); !r.ok || probed {
		t.Fatalf("remote off: probed=%v %+v", probed, r)
	}
	app.Remote = config.Remote{Enabled: true, AllowedUsers: []config.RemoteUser{{Login: "op@x"}}}
	if checkAgentMessages(app, st, live); !probed {
		t.Fatal("remote on, setting off: a broker started with it on must still be found")
	}
}

// The chat row: the broker's live answer, chat off naming msg send, and
// the drops of acceptMessage by room.
func TestCheckChatLive(t *testing.T) {
	answer := func(resp broker.ChatDroppedResponse, err error) func(*broker.ChatDroppedResponse) error {
		return func(out *broker.ChatDroppedResponse) error { *out = resp; return err }
	}
	if r := checkChatLive(nil); !r.ok || !strings.Contains(r.detail, "not running") {
		t.Fatalf("no broker: %+v", r)
	}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{}, errors.New("refused"))); !r.ok || r.fix == "" {
		t.Fatalf("no answer warns: %+v", r)
	}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: false}, nil)); r.ok || !strings.Contains(r.detail, "msg send") {
		t.Fatalf("chat off: %+v", r)
	}
	why := "waiting for the chat server's operator to approve this instance (fingerprint to compare: 1111)"
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: false, Why: why}, nil)); r.ok || !strings.Contains(r.detail, "waiting for the chat server's operator") {
		t.Fatalf("chat off with a reason: %+v", r)
	}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: true}, nil)); !r.ok || r.fix != "" {
		t.Fatalf("on, no drops: %+v", r)
	}
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: true, Breaches: 2, LastContact: &at}, nil)); !r.ok ||
		!strings.Contains(r.detail, "last answered") || !strings.Contains(r.detail, "2 answers broke") {
		t.Fatalf("client stats: %+v", r)
	}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: true, OperatorRecord: &broker.ChatOperatorRecord{Entries: 9, Full: true}}, nil)); r.fix == "" ||
		!strings.Contains(r.detail, "the operator record is full at 9 entries") {
		t.Fatalf("operator record full: %+v", r)
	}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: true, OperatorRecord: &broker.ChatOperatorRecord{Entries: 1}}, nil)); !r.ok || r.fix != "" {
		t.Fatalf("operator record in use: %+v", r)
	}
	feed := map[string]map[string]uint64{"r1": {broker.FeedMissed: 7, "rate": 2}, "r2": {broker.FeedMissed: 1}}
	if r := checkChatLive(answer(broker.ChatDroppedResponse{On: true, Feed: feed}, nil)); !r.ok ||
		!strings.Contains(r.detail, "by room: r1: 7, r2: 1") || !strings.Contains(r.detail, "not delivered: rate 2") {
		t.Fatalf("missed messages: %+v", r)
	}
	r := checkChatLive(answer(broker.ChatDroppedResponse{On: true, Rooms: map[string]uint64{"room:core": 2, "dm:a:b": 1}}, nil))
	if !r.ok || r.fix == "" || !strings.Contains(r.detail, "3 messages") || !strings.Contains(r.detail, "room:core: 2") {
		t.Fatalf("drops: %+v", r)
	}
}

// The chat server row: local, central with what its operator can do, a
// pinned card that is the instance's own, and a server that changed.
func TestCheckChatServer(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	local := &config.App{}
	if r := checkChatServer(local, st); !r.ok || !strings.Contains(r.detail, "local") || r.fix != "" {
		t.Fatalf("local: %+v", r)
	}
	central := &config.App{Chat: config.Chat{Server: config.ChatServer{URL: "https://relay.example.com:7443", Card: "c",
		Fingerprint: "3f2a 91c0 77de 0b14 5a6e c2d1 08f3 e4b9"}}}
	if r := checkChatServer(central, st); r.ok {
		t.Fatalf("central with no card loaded: %+v", r)
	}
	if err := os.WriteFile(brokerctl.ChatServerUsedPath(st), []byte("local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkChatServer(local, st); !r.ok || r.fix != "" {
		t.Fatalf("local, unchanged: %+v", r)
	}
	if err := os.WriteFile(brokerctl.ChatServerUsedPath(st), []byte("https://old.example.com:7443 0000 0000 0000 0000 0000 0000 0000 0000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkChatServer(local, st); !r.ok || r.fix == "" || !strings.Contains(r.detail, "old.example.com") {
		t.Fatalf("changed: %+v", r)
	}
	// Once the broker has used the new server, the change shows for 7 days.
	recent := "local\nhttps://old.example.com:7443 0000\n" + time.Now().Add(-time.Hour).UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(brokerctl.ChatServerUsedPath(st), []byte(recent), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkChatServer(local, st); r.fix == "" || !strings.Contains(r.detail, "changed on") || !strings.Contains(r.detail, "old.example.com") {
		t.Fatalf("recently changed: %+v", r)
	}
	old := "local\nhttps://old.example.com:7443 0000\n" + time.Now().Add(-8*24*time.Hour).UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(brokerctl.ChatServerUsedPath(st), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkChatServer(local, st); !r.ok || r.fix != "" {
		t.Fatalf("changed long ago: %+v", r)
	}
}
