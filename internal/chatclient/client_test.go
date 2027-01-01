package chatclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

const (
	inst  = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
	other = "1d2e3f40-5a6b-4c7d-8e9f-a0b1c2d3e4f5"
)

var (
	rm    = ids.Room(inst, "room:plans")
	op    = "user:" + inst + "/op@example.com"
	alpha = "agent:" + inst + "/alpha"
	// t0 is now: a live server takes rows dated inside its clock's skew.
	t0 = time.Now().UTC().Truncate(time.Second)
)

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "cc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func message(n int) msgstore.Message {
	return msgstore.Message{ID: fmt.Sprintf("%s.%032x", inst, n), Room: rm, From: op, Kind: msgstore.KindMsg,
		Text: fmt.Sprintf("message %d", n), Time: t0.Add(time.Duration(n) * time.Second), Tier: "operator",
		Sig: "c2lnbmF0dXJl", States: map[string]string{alpha: msgstore.StatePending}}
}

// newPlain is a client that speaks the protocol in plain HTTP on a Unix
// socket: the fake servers' client, and a client a real one refuses.
func newPlain(socket string) *Client {
	d := net.Dialer{Timeout: dialTimeout}
	return newClient("http://chat", &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		},
	})
}

// local starts a real local chat server, writes rm's record (op and alpha
// open since an hour before t0) and answers a client of it and the
// supervisor, whose key signs.
func local(t *testing.T) (*Client, *identity.Identity) {
	t.Helper()
	sock, key, sup := localServer(t)
	c, err := NewUnix(sock, key.Pin(), sup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	since := t0.Add(-time.Hour)
	m := identity.Member{Instance: inst, Span: identity.Span{Since: since},
		Keys:   []identity.KeySpan{{Key: sup.PublicKey(), Span: identity.Span{Since: since}}},
		Agents: []identity.PartySpan{{Name: "alpha", Span: identity.Span{Since: since}}},
		People: []identity.PartySpan{{Name: "op@example.com", Span: identity.Span{Since: since}}}}
	rec, err := sup.SignRoom(identity.Record{ID: rm, Rev: 1, Time: since, Cut: since, Members: []identity.Member{m}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutRecord(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return c, sup
}

// TestRoundTrip: every route against a real local server: hello names the
// supervisor and carries the server's card; a signed post, history, both
// marks, the summary and the status route work.
func TestRoundTrip(t *testing.T) {
	c, sup := local(t)
	ctx := context.Background()
	h, err := c.Hello(ctx)
	if err != nil || h.Protocol != chatserver.Protocol || h.Caller != inst || h.Card == nil {
		t.Fatalf("hello = %+v, %v", h, err)
	}
	if _, err := c.Post(ctx, message(2)); err == nil {
		t.Fatal("an unsigned post was taken")
	}
	m := signedBy(sup, message(1))
	m.Key = "k1"
	for i := 0; i < 2; i++ {
		if seq, err := c.Post(ctx, m); err != nil || seq != 1 {
			t.Fatalf("post %d = %d, %v", i, seq, err)
		}
	}
	reuse := signedBy(sup, message(2))
	reuse.Key = "k1"
	_, err = c.Post(ctx, reuse)
	var e *Error
	if !errors.As(err, &e) || e.Status != 409 || e.Word != chatserver.WordKeyReused || e.Message == nil || e.Message.ID != m.ID {
		t.Fatalf("reused key = %v", err)
	}
	if seq, err := c.Post(ctx, signedBy(sup, message(3))); err != nil || seq != 2 {
		t.Fatalf("second post = %d, %v", seq, err)
	}
	msgs, more, err := c.History(ctx, rm, 0, 0, 1)
	if err != nil || !more || len(msgs) != 1 || msgs[0].Seq != 2 {
		t.Fatalf("history = %+v, %v, %v", msgs, more, err)
	}
	msgs, more, err = c.History(ctx, rm, 0, 1, 0)
	if err != nil || more || len(msgs) != 1 || msgs[0].ID != message(3).ID {
		t.Fatalf("history after 1 = %+v, %v, %v", msgs, more, err)
	}
	if err := c.Mark(ctx, rm, Mark{Kind: chatserver.MarkDelivery, ID: m.ID, Party: alpha, State: msgstore.StateDelivered}); err != nil {
		t.Fatal(err)
	}
	if err := c.Mark(ctx, rm, Mark{Kind: chatserver.MarkRead, Reader: alpha, Upto: m.ID}); err != nil {
		t.Fatal(err)
	}
	sums, err := c.Summary(ctx, alpha, []string{rm})
	if err != nil || sums[rm].Unread != 1 || sums[rm].Read != m.ID || sums[rm].LastOther.ID != message(3).ID {
		t.Fatalf("summary = %+v, %v", sums, err)
	}
	msgs, _, _ = c.History(ctx, rm, 2, 0, 0)
	if msgs[0].States[alpha] != msgstore.StateDelivered {
		t.Fatalf("state = %v", msgs[0].States)
	}
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("status: %v", err)
	}
	if st := c.Stats(); st.Breaches != 0 || st.LastContact.IsZero() {
		t.Fatalf("stats = %+v", st)
	}
}

// TestRefusals: the server's refusals are *Error with the word, and are
// not breaches.
func TestRefusals(t *testing.T) {
	c, sup := local(t)
	ctx := context.Background()
	m := message(1)
	m.Room = ids.Room(other, "room:plans")
	_, err := c.Post(ctx, signedBy(sup, m))
	var e *Error
	if !errors.As(err, &e) || e.Status != 404 || e.Word != chatserver.WordNotFound {
		t.Fatalf("another instance's room = %v", err)
	}
	if _, _, err := c.History(ctx, rm, 0, 0, 201); err == nil {
		t.Fatal("a limit over 200 was sent")
	}
	if _, err := c.Summary(ctx, alpha, make([]string, chatserver.MaxSummaryRooms+1)); err == nil {
		t.Fatal("257 rooms were sent")
	}
	big := message(2)
	big.Text = strings.Repeat("a", chatserver.MaxBody)
	if _, err := c.Post(ctx, big); err == nil || errors.As(err, &e) {
		t.Fatalf("an oversized request = %v; the client must refuse it itself", err)
	}
	if st := c.Stats(); st.Breaches != 0 {
		t.Fatalf("refusals counted as breaches: %+v", st)
	}
}

// fake is a server on a Unix socket that answers what a test tells it, and
// counts the connections it accepted.
type fake struct {
	sock    string
	conns   atomic.Int32
	handler atomic.Value // http.HandlerFunc
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{sock: filepath.Join(shortDir(t), "fake.sock")}
	ln, err := net.Listen("unix", f.sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.handler.Load().(http.HandlerFunc)(w, r)
		}),
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				f.conns.Add(1)
			}
		},
	}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { hs.Close() })
	return f
}

func (f *fake) answer(body string) {
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
}

// clock is a client's clock a test moves.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func pageOf(n int) string {
	var b strings.Builder
	b.WriteString(`{"messages":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"id":"%s.%032x","room":"%s","from":"%s","seq":%d,"text":"x","time":"2026-12-13T10:00:00Z"}`, inst, i, rm, op, i+1)
	}
	b.WriteString(`],"more":false}`)
	return b.String()
}

// TestBreaches: each kind of bad answer is a breach: counted, the
// connection dropped, and calls refused while the client backs off.
func TestBreaches(t *testing.T) {
	huge := `{"protocol":3,"caller":"` + inst + `","pad":"` + strings.Repeat("a", chatserver.MaxResponse) + `"}`
	cases := []struct {
		name string
		body string
		call func(*Client) error
	}{
		{"over the size cap", huge, func(c *Client) error { _, err := c.Hello(context.Background()); return err }},
		{"201 messages", pageOf(201), func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 0); return err }},
		{"more than asked for", pageOf(3), func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 2); return err }},
		{"a page out of the range asked for", pageOf(3), func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 2, 0); return err }},
		{"a page before the cursor", pageOf(3), func(c *Client) error { _, _, err := c.History(context.Background(), rm, 3, 0, 0); return err }},
		{"an unnumbered message", `{"messages":[{"id":"` + inst + `.` + strings.Repeat("0", 32) + `","room":"` + rm + `","from":"` + op + `","text":"x","time":"2026-12-13T10:00:00Z"}],"more":false}`,
			func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 0); return err }},
		{"no messages field", `{"more":false}`, func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 0); return err }},
		{"an unknown field", `{"seq":1,"extra":true}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"trailing data", `{"seq":1}{}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"not JSON", `seq=1`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"a room not asked for", `{"rooms":{"` + ids.Room(inst, "room:other") + `":{"unread":1}}}`,
			func(c *Client) error { _, err := c.Summary(context.Background(), alpha, []string{rm}); return err }},
		{"an unread count out of bounds", `{"rooms":{"` + rm + `":{"unread":100}}}`,
			func(c *Client) error { _, err := c.Summary(context.Background(), alpha, []string{rm}); return err }},
		{"a bad card", `{"protocol":3,"caller":"` + inst + `","card":{"v":1}}`,
			func(c *Client) error { _, err := c.Hello(context.Background()); return err }},
		{"a post with no number", `{"seq":0}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"an empty page with more", `{"messages":[],"more":true}`,
			func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 0); return err }},
		{"a repeated key", `{"seq":1,"seq":2}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"a key in another case", `{"seq":1,"SEQ":2}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"a miscased key alone", `{"Seq":1}`, func(c *Client) error { _, err := c.Post(context.Background(), message(1)); return err }},
		{"a repeated nested key", `{"messages":[{"id":"` + inst + `.` + strings.Repeat("0", 31) + `1","room":"` + rm + `","from":"` + op + `","seq":1,"text":"x","TEXT":"y","time":"2026-12-13T10:00:00Z"}],"more":false}`,
			func(c *Client) error { _, _, err := c.History(context.Background(), rm, 0, 0, 0); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.answer(`{"protocol":3,"caller":"` + inst + `"}`)
			c := newPlain(f.sock)
			t.Cleanup(c.Close)
			clk := &clock{t: t0}
			c.now = clk.now
			if _, err := c.Hello(context.Background()); err != nil {
				t.Fatal(err)
			}
			f.answer(tc.body)
			if err := tc.call(c); !errors.Is(err, ErrBreach) {
				t.Fatalf("call = %v, want ErrBreach", err)
			}
			if st := c.Stats(); st.Breaches != 1 {
				t.Fatalf("breaches = %d", st.Breaches)
			}
			f.answer(`{"protocol":3,"caller":"` + inst + `"}`)
			if _, err := c.Hello(context.Background()); !errors.Is(err, ErrBackoff) {
				t.Fatalf("during the back-off = %v", err)
			}
			clk.t = clk.t.Add(time.Second)
			if _, err := c.Hello(context.Background()); err != nil {
				t.Fatalf("after the back-off = %v", err)
			}
		})
	}
}

// TestBackoffDoubles: consecutive breaches double the back-off to 30 s; a
// good answer resets it.
func TestBackoffDoubles(t *testing.T) {
	f := newFake(t)
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	clk := &clock{t: t0}
	c.now = clk.now
	for _, want := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		f.answer(`nope`)
		if _, err := c.Post(context.Background(), message(1)); !errors.Is(err, ErrBreach) {
			t.Fatalf("breach = %v", err)
		}
		clk.t = clk.t.Add(want*time.Second - time.Millisecond)
		if _, err := c.Post(context.Background(), message(1)); !errors.Is(err, ErrBackoff) {
			t.Fatalf("before %ds = %v", want, err)
		}
		clk.t = clk.t.Add(time.Millisecond)
	}
	f.answer(`{"seq":1}`)
	if _, err := c.Post(context.Background(), message(1)); err != nil {
		t.Fatal(err)
	}
	f.answer(`nope`)
	_, _ = c.Post(context.Background(), message(1))
	clk.t = clk.t.Add(time.Second)
	f.answer(`{"seq":1}`)
	if _, err := c.Post(context.Background(), message(1)); err != nil {
		t.Fatalf("the back-off did not reset: %v", err)
	}
	if st := c.Stats(); st.Breaches != 8 {
		t.Fatalf("breaches = %d", st.Breaches)
	}
}

// TestChunkedOverCap: an answer with no length that runs past the cap is a
// breach too.
func TestChunkedOverCap(t *testing.T) {
	f := newFake(t)
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := []byte(strings.Repeat(" ", 64<<10))
		for i := 0; i < 32; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrBreach) {
		t.Fatalf("an endless answer = %v", err)
	}
}

// TestNotJSONRefusal: a refusal that is not the protocol's JSON is still
// an *Error with its status, and not a breach.
func TestNotJSONRefusal(t *testing.T) {
	f := newFake(t)
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}))
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	_, err := c.Hello(context.Background())
	var e *Error
	if !errors.As(err, &e) || e.Status != 405 || e.Word != "http-405" || c.Stats().Breaches != 0 {
		t.Fatalf("405 = %v", err)
	}
}

// TestVersion: a server of another protocol version is refused, naming the
// side to upgrade.
func TestVersion(t *testing.T) {
	f := newFake(t)
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	words := "run the chat server on a hub of this version, and upgrade every instance of that hub together"
	f.answer(`{"protocol":4,"caller":"` + inst + `"}`)
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrVersion) || !strings.Contains(err.Error(), "speaks protocol 4 and the caller 3: "+words) {
		t.Fatalf("newer server = %v", err)
	}
	f.answer(`{"protocol":1,"caller":"` + inst + `"}`)
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrVersion) || !strings.Contains(err.Error(), "speaks protocol 1 and the caller 3: "+words) {
		t.Fatalf("older server = %v", err)
	}
	// A server that refuses this caller's version (426) is ErrVersion with
	// the server's words.
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(chatserver.ProtocolHeader) != "3" {
			t.Errorf("the call carries protocol %q", r.Header.Get(chatserver.ProtocolHeader))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUpgradeRequired)
		_, _ = w.Write([]byte(`{"error":"protocol","detail":"` + chatserver.VersionText(4, 3) + `"}`))
	}))
	if _, err := c.Hello(context.Background()); !errors.Is(err, ErrVersion) || !strings.Contains(err.Error(), "speaks protocol 4 and the caller 3: "+words) {
		t.Fatalf("426 = %v", err)
	}
}

// TestManyCallsAtOnce: more calls at once than the local server takes
// connections all succeed: the client queues them on its own limit.
func TestManyCallsAtOnce(t *testing.T) {
	c, _ := local(t)
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		go func() { _, err := c.Hello(context.Background()); errs <- err }()
	}
	for i := 0; i < 40; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

// TestKeyReusedOtherRoom: a key-reused refusal that carries a message of
// another room than the one posted to is a breach.
func TestKeyReusedOtherRoom(t *testing.T) {
	held := message(9)
	held.Room = ids.Room(inst, "room:other")
	held.Seq = 1
	body, _ := json.Marshal(chatserver.ErrorAnswer{Error: chatserver.WordKeyReused, Message: &held})
	f := newFake(t)
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write(body)
	}))
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	if _, err := c.Post(context.Background(), message(1)); !errors.Is(err, ErrBreach) || c.Stats().Breaches != 1 {
		t.Fatalf("a message of another room = %v, stats %+v", err, c.Stats())
	}
	// The same refusal carrying a message of the room posted to is a plain
	// refusal.
	held.Room = rm
	body, _ = json.Marshal(chatserver.ErrorAnswer{Error: chatserver.WordKeyReused, Message: &held})
	clk := &clock{t: time.Now().Add(time.Hour)}
	c.now = clk.now
	_, err := c.Post(context.Background(), message(1))
	var e *Error
	if !errors.As(err, &e) || e.Message == nil || e.Message.ID != held.ID || c.Stats().Breaches != 1 {
		t.Fatalf("a message of the room = %v", err)
	}
}

// TestDetailCapped: a refusal's detail is cut to 1 KiB before anyone can
// log it.
func TestDetailCapped(t *testing.T) {
	body, _ := json.Marshal(chatserver.ErrorAnswer{Error: chatserver.WordBadRequest, Detail: strings.Repeat("\u00e9", 4000)})
	f := newFake(t)
	f.handler.Store(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(body)
	}))
	c := newPlain(f.sock)
	t.Cleanup(c.Close)
	_, err := c.Hello(context.Background())
	var e *Error
	if !errors.As(err, &e) || len(e.Detail) > maxDetail+3 || !utf8.ValidString(e.Detail) || !strings.HasSuffix(e.Detail, "...") {
		t.Fatalf("detail of %d bytes: %v", len(e.Detail), err)
	}
}
