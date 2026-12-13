package broker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// The chat fixture (chatroutes_test.go): the manager (CN "manager", slug
// "assistant"), the workers "scratch" and "worker", the operator opLogin,
// the contact contactLogin listing scratch, and otherContact listing worker.

func agentMessagesOn(c *Config) {
	c.AgentMessages = AgentMessagesConfig{Enabled: true, FollowUpAfter: time.Hour, MaxChars: 50}
}

func chatSendAs(t *testing.T, b *Broker, cn, to, text string) wire.ChatSendResponse {
	t.Helper()
	raw, _ := json.Marshal(wire.ChatSendRequest{To: to, Text: text})
	rec := callWorker(t, b, wire.PathChatSend, string(raw), cn)
	if rec.Code != http.StatusOK {
		t.Fatalf("chat_send %s->%s = %d %s", cn, to, rec.Code, rec.Body)
	}
	var out wire.ChatSendResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return out
}

func (f *chatFixture) chatSend(t *testing.T, cn, to, text string) wire.ChatSendResponse {
	t.Helper()
	return chatSendAs(t, f.b, cn, to, text)
}

// seed stores a message in room from from, at time at.
func (f *chatFixture) seed(t *testing.T, room, from string, at time.Time) {
	t.Helper()
	if _, err := f.storeOf(t).Add(msgstore.Message{Room: room, From: from, Text: "seeded", Time: at}); err != nil {
		t.Fatal(err)
	}
}

// An operator login is in a room with every agent: the manager and a worker
// may both write to it, and the message is stored from the agent, with one
// event.
func TestChatSendToAnOperator(t *testing.T) {
	f := chatBroker(t)
	events, cancel := f.storeOf(t).Subscribe()
	defer cancel()
	for _, cn := range []string{"manager", "scratch"} {
		slug := map[string]string{"manager": "assistant", "scratch": "scratch"}[cn]
		out := f.chatSend(t, cn, opLogin, "the build is green")
		if !out.OK || !msgstore.ValidID(out.ID) || out.Reason != "" {
			t.Fatalf("%s: %+v", cn, out)
		}
		msgs, _, err := f.storeOf(t).History(rooms.DM(slug, opLogin), "", 0)
		if err != nil || len(msgs) != 1 || msgs[0].ID != out.ID || msgs[0].From != "agent:"+slug ||
			msgs[0].Text != "the build is green" || msgs[0].Delivery != "" {
			t.Fatalf("%s: history %+v %v", cn, msgs, err)
		}
		select {
		case e := <-events:
			if e.Kind != "message" || e.ID != out.ID || e.From != "agent:"+slug || e.Room != rooms.DM(slug, opLogin) {
				t.Fatalf("%s: event %+v", cn, e)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: no event", cn)
		}
		select {
		case e := <-events:
			t.Fatalf("%s: a second event %+v", cn, e)
		default:
		}
	}
	// The login is the same party in any case.
	if out := f.chatSend(t, "scratch", strings.ToUpper(opLogin), "again"); !out.OK {
		t.Fatalf("upper case login: %+v", out)
	}
}

// Every room refusal reads the same and stores nothing: a contact that
// does not list the caller, an unknown login, a malformed login, and no
// login at all.
func TestChatSendNotAllowed(t *testing.T) {
	audit := &bytes.Buffer{}
	f := chatBroker(t, withAudit(audit))
	for _, tc := range []struct{ cn, to string }{
		{"scratch", otherContact},
		{"manager", contactLogin},
		{"scratch", "nobody@example.org"},
		{"scratch", ""},
		{"scratch", " " + contactLogin},
		{"scratch", contactLogin + ",x"},
	} {
		out := f.chatSend(t, tc.cn, tc.to, "hello")
		if out.OK || out.Reason != refuseNotAllowed || out.Note != notAllowedNote || out.ID != "" {
			t.Errorf("%s->%q: %+v", tc.cn, tc.to, out)
		}
	}
	for _, room := range []string{rooms.DM("scratch", otherContact), rooms.DM("assistant", contactLogin), rooms.DM("scratch", "nobody@example.org")} {
		if n := f.roomLen(t, room); n != 0 {
			t.Errorf("%s holds %d", room, n)
		}
	}
	if strings.Contains(audit.String(), "hello") {
		t.Fatal("the audit log holds the text")
	}
}

// A sealed agent is in no room: chat_send answers not-allowed with the same
// note, where an unsealed agent of the same template may write.
func TestChatSendSealedCaller(t *testing.T) {
	e := roomsFixture(t)
	c := rooms.Config{Manager: e.b.managerSlug, Operators: []string{opLogin}, Named: []rooms.Named{{Name: "pool"}}}
	for _, n := range e.b.workers.names() {
		if !e.b.workers.spawned(n) {
			c.Workers = append(c.Workers, n)
		}
	}
	tbl, err := rooms.New(c, spawnedRegistry{e.b}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.b.rooms = tbl
	e.b.store = &chatStore{dir: filepath.Join(t.TempDir(), "msgstore")}
	if out := chatSendAs(t, e.b, "s-mine", opLogin, "hi"); !out.OK {
		t.Fatalf("unsealed: %+v", out)
	}
	if out := chatSendAs(t, e.b, "s-sealed", opLogin, "hi"); out.OK || out.Reason != refuseNotAllowed || out.Note != notAllowedNote {
		t.Fatalf("sealed: %+v", out)
	}
	st, _ := e.b.store.get()
	if msgs, _, _ := st.History(rooms.DM("s-sealed", opLogin), "", 0); len(msgs) != 0 {
		t.Fatalf("sealed stored %d", len(msgs))
	}
}

// A contact that wrote an hour ago gets three answers, then limit until it
// writes again; its new post opens three more.
func TestChatSendRepliesToAContact(t *testing.T) {
	for _, on := range []bool{false, true} {
		var opts []configOpt
		if on {
			opts = append(opts, agentMessagesOn)
		}
		f := chatBroker(t, opts...)
		room := rooms.DM("scratch", contactLogin)
		f.seed(t, room, "user:"+contactLogin, time.Now().Add(-time.Hour))
		for i := range 3 {
			if out := f.chatSend(t, "scratch", contactLogin, "answer"); !out.OK {
				t.Fatalf("on=%v answer %d: %+v", on, i, out)
			}
		}
		if out := f.chatSend(t, "scratch", contactLogin, "a fourth"); out.OK || out.Reason != refuseLimit || out.NextAllowedAt != "" {
			t.Fatalf("on=%v fourth: %+v", on, out)
		}
		f.seed(t, room, "user:"+contactLogin, time.Now())
		if out := f.chatSend(t, "scratch", contactLogin, "after their post"); !out.OK {
			t.Fatalf("on=%v after a new post: %+v", on, out)
		}
		if n := f.roomLen(t, room); n != 6 {
			t.Fatalf("on=%v room holds %d", on, n)
		}
	}
}

// A contact that wrote 25 hours ago, or never, falls to the start rule:
// refused with agent messages off; with them on, max_open and
// follow_up_after decide.
func TestChatSendStartRule(t *testing.T) {
	for _, wrote := range []bool{false, true} {
		off := chatBroker(t)
		room := rooms.DM("scratch", contactLogin)
		if wrote {
			off.seed(t, room, "user:"+contactLogin, time.Now().Add(-25*time.Hour))
		}
		if out := off.chatSend(t, "scratch", contactLogin, "news"); out.OK || out.Reason != refuseLimit || !strings.Contains(out.Note, "24 hours") {
			t.Fatalf("wrote=%v off: %+v", wrote, out)
		}
		on := chatBroker(t, agentMessagesOn)
		if wrote {
			on.seed(t, room, "user:"+contactLogin, time.Now().Add(-25*time.Hour))
		}
		if out := on.chatSend(t, "scratch", contactLogin, "news"); !out.OK {
			t.Fatalf("wrote=%v on, first: %+v", wrote, out)
		}
		out := on.chatSend(t, "scratch", contactLogin, "more news")
		if out.OK || out.Reason != refuseLimit || out.NextAllowedAt == "" {
			t.Fatalf("wrote=%v on, second: %+v, want limit with next_allowed_at", wrote, out)
		}
	}
	// Spacing and max_open, from the store's summary.
	f := chatBroker(t, agentMessagesOn)
	now := time.Now()
	last := &msgstore.Stamp{Time: now.Add(-30 * time.Hour)}
	for name, tc := range map[string]struct {
		sum    msgstore.Summary
		reason string
		next   bool
	}{
		"never wrote, none":          {msgstore.Summary{}, "", false},
		"never wrote, one fresh":     {msgstore.Summary{OtherSinceOwn: []time.Time{now.Add(-time.Minute)}}, refuseLimit, true},
		"never wrote, one spaced":    {msgstore.Summary{OtherSinceOwn: []time.Time{now.Add(-2 * time.Hour)}}, "", false},
		"never wrote, max_open":      {msgstore.Summary{OtherSinceOwn: []time.Time{now.Add(-3 * time.Hour), now.Add(-2 * time.Hour)}}, refuseLimit, false},
		"replies do not count":       {msgstore.Summary{LastOwn: last, OtherSinceOwn: []time.Time{now.Add(-29 * time.Hour), now.Add(-28 * time.Hour), now.Add(-27 * time.Hour)}}, "", false},
		"started after the window":   {msgstore.Summary{LastOwn: last, OtherSinceOwn: []time.Time{now.Add(-29 * time.Hour), now.Add(-5 * time.Hour), now.Add(-2 * time.Hour)}}, refuseLimit, false},
		"one started after a window": {msgstore.Summary{LastOwn: last, OtherSinceOwn: []time.Time{now.Add(-5 * time.Hour)}}, "", false},
	} {
		reason, next := f.b.chatSendAllowed("scratch", rooms.TierContact, tc.sum, now)
		if reason != tc.reason || next.IsZero() == tc.next {
			t.Errorf("%s: %q next=%v, want %q next=%v", name, reason, next, tc.reason, tc.next)
		}
	}
	if reason, _ := f.b.chatSendAllowed("scratch", "", msgstore.Summary{}, now); reason != refuseNotAllowed {
		t.Fatalf("an unknown tier: %q", reason)
	}
}

// The hourly limits answer rate: 120 to operators, 30 to all contacts.
func TestChatSendHourlyRate(t *testing.T) {
	f := chatBroker(t)
	now := time.Now()
	for range operatorSendsPerHour {
		f.b.sendHour.take(sendKey(rooms.TierOperator, "scratch"), now, 0, 0, 0)
	}
	if out := f.chatSend(t, "scratch", opLogin, "one more"); out.OK || out.Reason != refuseRate {
		t.Fatalf("operator: %+v", out)
	}
	if out := f.chatSend(t, "worker", opLogin, "another agent"); !out.OK {
		t.Fatalf("the limit is per agent: %+v", out)
	}
	f.seed(t, rooms.DM("scratch", contactLogin), "user:"+contactLogin, now.Add(-time.Minute))
	for range contactSendsPerHour {
		f.b.sendHour.take(sendKey(rooms.TierContact, "scratch"), now, 0, 0, 0)
	}
	if out := f.chatSend(t, "scratch", contactLogin, "one more"); out.OK || out.Reason != refuseRate {
		t.Fatalf("contact: %+v", out)
	}
	var h hourBudget
	h.take("k", now.Add(-61*time.Minute), 0, 0, 0)
	h.take("k", now.Add(-59*time.Minute), 0, 0, 0)
	if !h.fits("k", now, 0, 2, 0) || h.fits("k", now, 0, 1, 0) {
		t.Fatal("the hour does not hold exactly one")
	}
}

// Text over the limit (max_chars for a contact, the store's for an
// operator), empty text and control or hidden characters are refused, and
// nothing is stored.
func TestChatSendRefusesText(t *testing.T) {
	f := chatBroker(t, agentMessagesOn)
	contactRoom := rooms.DM("scratch", contactLogin)
	f.seed(t, contactRoom, "user:"+contactLogin, time.Now().Add(-time.Minute))
	for _, tc := range []struct{ to, text, reason string }{
		{contactLogin, strings.Repeat("x", 51), refuseTooLong},
		{opLogin, strings.Repeat("x", msgstore.MaxText+1), refuseTooLong},
		{opLogin, " \n\t", refuseEmpty},
		{opLogin, "bell\x07", refuseBadText},
		{opLogin, "esc\x1b[2J", refuseBadText},
		{opLogin, "flip‮here", refuseBadText},
	} {
		if out := f.chatSend(t, "scratch", tc.to, tc.text); out.OK || out.Reason != tc.reason {
			t.Errorf("%.12q to %s: %+v, want %s", tc.text, tc.to, out, tc.reason)
		}
	}
	if n := f.roomLen(t, contactRoom); n != 1 {
		t.Fatalf("contact room holds %d", n)
	}
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != 0 {
		t.Fatalf("operator room holds %d", n)
	}
	if out := f.chatSend(t, "scratch", contactLogin, strings.Repeat("x", 50)); !out.OK {
		t.Fatalf("at max_chars: %+v", out)
	}
	if out := f.chatSend(t, "scratch", opLogin, "tabs\tand\nlines"); !out.OK {
		t.Fatalf("tab and newline: %+v", out)
	}
}

// A store that is not safe, or none at all, answers unavailable and
// stores nothing.
func TestChatSendUnavailable(t *testing.T) {
	f := chatBroker(t)
	f.storeOf(t)
	if err := os.Chmod(f.store, 0o777); err != nil {
		t.Fatal(err)
	}
	if out := f.chatSend(t, "scratch", opLogin, "hi"); out.OK || out.Reason != refuseUnavailable {
		t.Fatalf("unsafe store: %+v", out)
	}
	if err := os.Chmod(f.store, 0o700); err != nil {
		t.Fatal(err)
	}
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != 0 {
		t.Fatalf("stored %d", n)
	}
	none := chatBroker(t, func(c *Config) { c.Chat.StoreDir = "" })
	if out := none.chatSend(t, "scratch", opLogin, "hi"); out.OK || out.Reason != refuseUnavailable {
		t.Fatalf("no store: %+v", out)
	}
}

// The audit line of an allowed send names the login, the id and the
// length, never the text.
func TestChatSendAuditHoldsNoText(t *testing.T) {
	audit := &bytes.Buffer{}
	f := chatBroker(t, withAudit(audit))
	out := f.chatSend(t, "scratch", opLogin, "the secret plan")
	if !out.OK {
		t.Fatalf("%+v", out)
	}
	log := audit.String()
	if strings.Contains(log, "secret plan") || !strings.Contains(log, out.ID) || !strings.Contains(log, "chars=15") {
		t.Fatalf("audit: %s", log)
	}
}

func contactsOf(t *testing.T, b *Broker, cn string) wire.ContactsResponse {
	t.Helper()
	rec := callWorker(t, b, wire.PathContacts, `{}`, cn)
	var out wire.ContactsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("contacts %s = %d %s", cn, rec.Code, rec.Body)
	}
	return out
}

// contacts lists exactly the user half of Peers, with each tier, and
// can_send as chat_send would decide.
func TestContactsIsTheUserHalfOfPeers(t *testing.T) {
	f := chatBroker(t, agentMessagesOn)
	for cn, slug := range map[string]string{"manager": "assistant", "scratch": "scratch", "worker": "worker"} {
		var want []string
		for _, p := range f.b.rooms.Peers(rooms.Agent(slug)) {
			if p.Kind == rooms.KindUser {
				want = append(want, p.Name)
			}
		}
		out := contactsOf(t, f.b, cn)
		var got []string
		for _, c := range out.Contacts {
			got = append(got, c.Login)
			if c.Tier != f.b.rooms.Tier(c.Login) || !c.CanSend {
				t.Errorf("%s: %+v", cn, c)
			}
		}
		if !slices.Equal(got, want) || len(want) == 0 || out.Note != "" {
			t.Errorf("%s: contacts %v, peers %v, note %q", cn, got, want, out.Note)
		}
	}
	// The limits show: after one message started, the contact waits.
	if out := f.chatSend(t, "scratch", contactLogin, "news"); !out.OK {
		t.Fatalf("%+v", out)
	}
	for _, c := range contactsOf(t, f.b, "scratch").Contacts {
		switch c.Login {
		case contactLogin:
			if c.CanSend || c.NextAllowedAt == "" || c.Open != 1 || c.MaxOpen != 2 || c.Tier != rooms.TierContact {
				t.Errorf("contact: %+v", c)
			}
		case opLogin:
			if !c.CanSend || c.MaxOpen != 0 || c.Tier != rooms.TierOperator {
				t.Errorf("operator: %+v", c)
			}
		}
	}
	f.seed(t, rooms.DM("scratch", contactLogin), "user:"+contactLogin, time.Now())
	for _, c := range contactsOf(t, f.b, "scratch").Contacts {
		if c.Login == contactLogin && (!c.CanSend || c.LastFromContact == "" || c.Open != 0) {
			t.Errorf("after their post: %+v", c)
		}
	}
	// No store: the people are listed, none can be sent to.
	none := chatBroker(t, func(c *Config) { c.Chat.StoreDir = "" })
	out := contactsOf(t, none.b, "scratch")
	if out.Note != refuseUnavailable || len(out.Contacts) != 2 {
		t.Fatalf("no store: %+v", out)
	}
	for _, c := range out.Contacts {
		if c.CanSend {
			t.Fatalf("no store: %+v", c)
		}
	}
}

// Security check 3: an agent's text to one room is bounded per hour, so it
// cannot rotate the room's history out of the store; the budget is per
// agent and room.
func TestChatSendRoomByteBudget(t *testing.T) {
	f := chatBroker(t)
	long := strings.Repeat("<", msgstore.MaxText) // 6 bytes each as JSON
	want := chatSendOperatorBytesPerHour / jsonSize(long)
	for i := range want {
		if out := f.chatSend(t, "scratch", opLogin, long); !out.OK {
			t.Fatalf("send %d: %+v", i, out)
		}
	}
	if out := f.chatSend(t, "scratch", opLogin, long); out.OK || out.Reason != refuseRate {
		t.Fatalf("past the budget: %+v", out)
	}
	if n := f.roomLen(t, rooms.DM("scratch", opLogin)); n != want {
		t.Fatalf("room holds %d, want %d", n, want)
	}
	if out := f.chatSend(t, "worker", opLogin, long); !out.OK {
		t.Fatalf("another agent's room: %+v", out)
	}
}
