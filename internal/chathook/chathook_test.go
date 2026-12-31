package chathook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// service listens on a private socket and answers with h.
func service(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "hook") // a socket path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	var links []*url.URL
	for _, l := range []string{"https://work.example/t/", "http://10.0.0.1:8080/"} {
		u, err := ParseLink(l)
		if err != nil {
			t.Fatal(err)
		}
		links = append(links, u)
	}
	return &Client{Name: "tickets", Socket: sock, Links: links}
}

func msg(id, text string) Message { return Message{ID: id, From: "w1", Kind: "agent", Text: text} }

// One call, as the guide writes it.
func TestAnnotate(t *testing.T) {
	var got, line string
	c := service(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, line = string(b), r.Method+" "+r.Host+r.URL.String()+" "+r.Header.Get("Content-Type")
		io.WriteString(w, `{"v":1,"ttl":60,"more":true,"notes":[{"id":"m1","match":"T12","href":"https://work.example/t/12","title":"Fix it","x":1}]}`)
	})
	a, err := c.Annotate(context.Background(), Room{ID: "r", Name: "core", Contacts: true}, []Message{msg("m1", "see T12"), {ID: "m2", From: "x", Kind: "user", Instance: "lab", Text: "y"}})
	if err != nil || a.TTL != time.Minute || a.Dropped != 0 || fmt.Sprint(a.Notes) != "[{m1 T12 https://work.example/t/12 Fix it}]" {
		t.Fatalf("%+v %v", a, err)
	}
	if line != "POST lever-hook/v1/annotate application/json" ||
		got != `{"v":1,"hook":"tickets","room":{"id":"r","name":"core","contacts":true},"messages":[{"id":"m1","from":"w1","kind":"agent","text":"see T12"},{"id":"m2","from":"x","kind":"user","instance":"lab","text":"y"}]}` {
		t.Fatalf("%s\n%s", line, got)
	}
}

func TestBadAnswers(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"a status":      func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"no content":    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) },
		"a redirect":    func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/", 302) },
		"no JSON":       func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "hi") },
		"two values":    func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"v":1}{}`) },
		"a wrong shape": func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"v":1,"notes":{}}`) },
		"a version":     func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"v":2,"notes":[]}`) },
		"too long": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"v":1,"x":"`+strings.Repeat("a", MaxAnswer)+`"}`)
		},
	} {
		if a, err := service(t, h).Annotate(context.Background(), Room{}, []Message{msg("m", "x")}); !errors.Is(err, ErrAnswer) || len(a.Notes) > 0 {
			t.Errorf("%s: %+v %v", name, a, err)
		}
	}
	c := service(t, nil)
	if _, err := c.Annotate(context.Background(), Room{}, make([]Message, MaxMessages+1)); err == nil {
		t.Error("51 messages in one call")
	}
}

// What the service sends never gets into an error, however it breaks HTTP.
func TestErrorsQuoteNothing(t *testing.T) {
	for _, raw := range []string{
		"SECRET\r\n\r\n", "HTTP/1.1 200 OK\r\nSECRET words\r\n\r\n", "HTTP/1.1 200 OK\r\nContent-Length: SECRET\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: SECRET\r\n\r\n", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nSECRET\r\n",
		"HTTP/1.1 200 OK\r\nX: " + strings.Repeat("SECRET", 10000) + "\r\n\r\n", "HTTP/1.1 500 SECRET\r\nContent-Length: 0\r\n\r\n", "",
	} {
		c := service(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_, _ = io.WriteString(conn, raw)
				conn.Close()
			}
		})
		_, err := c.Annotate(context.Background(), Room{}, []Message{msg("m", "x")})
		if !errors.Is(err, ErrAnswer) || strings.Contains(err.Error(), "SECRET") || len(err.Error()) > 200 {
			t.Errorf("%.40q: %.200v", raw, err)
		}
	}
	if _, err := (&Client{Socket: "/nonexistent/s"}).Annotate(context.Background(), Room{}, nil); !errors.Is(err, ErrSocket) || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("no socket: %v", err)
	}
}

// A slow service costs at most Timeout.
func TestSlowService(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	c := service(t, func(http.ResponseWriter, *http.Request) { <-stop })
	start := time.Now()
	if _, err := c.Annotate(context.Background(), Room{}, []Message{msg("m", "x")}); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > Timeout+3*time.Second {
		t.Fatalf("waited %v", d)
	}
}

// A note that breaks a rule is dropped, and the others stay.
func TestNoteRules(t *testing.T) {
	const good = "https://work.example/t/12"
	text := "see T12 and " + strings.Repeat("a", MaxMatch+1) + " e\u202evil\nx"
	bad := map[string]Note{
		"another message":        {"m2", "T12", good, ""},
		"no words":               {"m1", "", good, ""},
		"words not there":        {"m1", "T13", good, ""},
		"a space beside":         {"m1", "T12 ", good, ""},
		"too many words":         {"m1", strings.Repeat("a", MaxMatch+1), good, ""},
		"a line break":           {"m1", "evil\nx", good, ""},
		"a direction mark":       {"m1", "e\u202evil", good, ""},
		"no link":                {"m1", "T12", "", ""},
		"a long title":           {"m1", "T12", good, strings.Repeat("é", MaxTitle+1)},
		"a title of two lines":   {"m1", "T12", good, "a\nb"},
		"a title with a control": {"m1", "T12", good, "a\x1bb"},
		"a title turned round":   {"m1", "T12", good, "a\u202eb"},
	}
	for _, href := range []string{
		"javascript:alert(1)", "//work.example/t/1", "/t/1", "http://work.example/t/1", "https://work.example/other", "https://work.example/t",
		"https://work.example.evil.test/t/1", "https://work.example:444/t/1", "https://work.example@evil.test/t/1", "https://a@work.example/t/1",
		"https://work.example/t/../x", "https://work.example/t/%2e%2e/x", "https://work.example/t/..%2fx", "https://work.example/t/%252e%252e/x",
		`https://work.example/t/..\x`, "https://work.example/t//evil.test", "https://work.example/t/..;/x", "https://work.example/t/.;a/x", "https://work.example/t/a b", "https://work.example/t/\n1", "https://wörk.example/t/1",
		"https://work.example/t/" + strings.Repeat("a", MaxHref),
	} {
		bad["the link "+href] = Note{"m1", "T12", href, ""}
	}
	c := service(t, nil)
	msgs := []Message{msg("m1", text)}
	for name, n := range bad {
		if a := c.check(answer{V: 1, Notes: []Note{n, {"m1", "see", good, "ok"}}}, msgs); len(a.Notes) != 1 || a.Notes[0].Title != "ok" || a.Dropped != 1 {
			t.Errorf("%s: %+v", name, a)
		}
	}
	for _, href := range []string{good, good + "?a=1&b=..#c/..", "http://10.0.0.1:8080/x", "https://WORK.example/t/1"} {
		if a := c.check(answer{V: 1, Notes: []Note{{"m1", "T12", href, "Título – 完了"}}}, msgs); len(a.Notes) != 1 {
			t.Errorf("%s was dropped", href)
		}
	}
	// The same words twice, and more notes than one message takes.
	many := []Note{{"m1", "T12", good, ""}, {"m1", "T12", good, "again"}}
	words := ""
	for i := range MaxNotes + 5 {
		w := fmt.Sprintf("w%d", i)
		words += w + " "
		many = append(many, Note{"m1", w, good, ""})
	}
	if a := c.check(answer{V: 1, Notes: many}, []Message{msg("m1", text+words)}); len(a.Notes) != MaxNotes || a.Dropped != 7 {
		t.Errorf("%d notes, %d dropped", len(a.Notes), a.Dropped)
	}
	for ttl, want := range map[int64]time.Duration{0: DefaultTTL, -5: MinTTL, 1: MinTTL, 90: 90 * time.Second, 1 << 62: MaxTTL} {
		if a := c.check(answer{V: 1, TTL: ttl}, nil); a.TTL != want {
			t.Errorf("ttl %d: %v", ttl, a.TTL)
		}
	}
}

func TestParseLink(t *testing.T) {
	for _, s := range []string{"", "work.example/", "ftp://work.example/", "https://work.example", "https://work.example/t", "https://work.example/?a", "https://work.example/#", "https:///t/", "https://u@work.example/"} {
		if _, err := ParseLink(s); err == nil {
			t.Errorf("%q was taken", s)
		}
	}
}

func TestCheckSocket(t *testing.T) {
	c := service(t, nil)
	if err := CheckSocket(c.Socket); err != nil {
		t.Fatal(err)
	}
	if err := c.Reach(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(c.Socket)
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")
	if os.WriteFile(file, nil, 0o600) != nil || os.Symlink(c.Socket, link) != nil {
		t.Fatal("setup")
	}
	for _, p := range []string{file, link, filepath.Join(dir, "none")} {
		if CheckSocket(p) == nil {
			t.Errorf("%s was taken", p)
		}
	}
	for _, m := range []os.FileMode{0o770, 0o707} {
		if os.Chmod(dir, m) != nil {
			t.Fatal("chmod")
		}
		if CheckSocket(c.Socket) == nil || c.Reach(context.Background()) == nil {
			t.Errorf("a directory of mode %v was taken", m)
		}
	}
	if os.Chmod(dir, 0o755) != nil || CheckSocket(c.Socket) != nil {
		t.Error("a directory others may read was refused")
	}
}

// bookOf is a Book over a service that notes every "T1", with a clock.
func bookOf(t *testing.T) (b *Book, calls, status *atomic.Int32, now *time.Time, sizes *[]int, reports *[]string) {
	calls, status = &atomic.Int32{}, &atomic.Int32{}
	status.Store(200)
	n := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sizes, reports = &[]int{}, &[]string{}
	c := service(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var in request
		_ = json.NewDecoder(r.Body).Decode(&in)
		*sizes = append(*sizes, len(in.Messages))
		out := answer{V: 1, TTL: 60}
		for _, m := range in.Messages {
			if strings.Contains(m.Text, "T1") {
				out.Notes = append(out.Notes, Note{m.ID, "T1", "https://work.example/t/1", ""})
			}
		}
		w.WriteHeader(int(status.Load()))
		_ = json.NewEncoder(w).Encode(out)
	})
	b = &Book{Client: c, Now: func() time.Time { return n }, Report: func(err error, dropped int) {
		*reports = append(*reports, fmt.Sprint(err != nil, dropped))
	}}
	return b, calls, status, &n, sizes, reports
}

// The answers are kept for their ttl, also for a message with no note.
func TestBookKeeps(t *testing.T) {
	b, calls, _, now, sizes, _ := bookOf(t)
	ctx := context.Background()
	msgs := []Message{msg("a", "T1"), msg("b", "nothing")}
	for range 3 {
		notes, again := b.Notes(ctx, Room{ID: "r"}, msgs)
		if len(notes) != 2 || len(notes["a"]) != 1 || len(notes["b"]) != 0 || again != time.Minute {
			t.Fatalf("%v, again in %v", notes, again)
		}
	}
	b.Notes(ctx, Room{ID: "r"}, append(msgs, msg("c", "T1")))
	if calls.Load() != 2 || (*sizes)[1] != 1 {
		t.Fatalf("%d calls of %v messages: want one more, for the new message alone", calls.Load(), *sizes)
	}
	// Another room, and the same room once a contact is in it, are asked anew.
	b.Notes(ctx, Room{ID: "r2"}, msgs)
	b.Notes(ctx, Room{ID: "r", Contacts: true}, msgs)
	if calls.Load() != 4 {
		t.Fatalf("%d calls", calls.Load())
	}
	*now = now.Add(time.Minute)
	b.Notes(ctx, Room{ID: "r"}, msgs)
	if calls.Load() != 5 {
		t.Fatalf("%d calls after the ttl", calls.Load())
	}
}

// After a failure it waits longer each time, and says so once.
func TestBookBacksOff(t *testing.T) {
	b, calls, status, now, _, reports := bookOf(t)
	ctx := context.Background()
	msgs := []Message{msg("a", "T1")}
	status.Store(500)
	var waits []time.Duration
	for range 9 {
		notes, again := b.Notes(ctx, Room{ID: "r"}, msgs)
		if len(notes) != 0 {
			t.Fatalf("notes %v of a failed call", notes)
		}
		b.Notes(ctx, Room{ID: "r"}, msgs) // held: no call
		waits = append(waits, again)
		*now = now.Add(again)
	}
	if calls.Load() != 9 || fmt.Sprint(waits) != "[5s 10s 20s 40s 1m20s 2m40s 5m0s 5m0s 5m0s]" {
		t.Fatalf("%d calls, waits %v", calls.Load(), waits)
	}
	status.Store(200)
	if notes, _ := b.Notes(ctx, Room{ID: "r"}, msgs); len(notes["a"]) != 1 {
		t.Fatalf("%v", notes)
	}
	if fmt.Sprint(*reports) != "[true 0 false 0]" {
		t.Fatalf("reports %q", *reports)
	}
	// A reader that leaves is no failure of the service.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	b.Notes(gone, Room{ID: "r"}, []Message{msg("z", "T1")})
	if b.failing("r") {
		t.Fatal("a cancelled request counts as a failure")
	}
}

// A message the service cannot take costs its own room the links, not the
// others; a service that is gone is not asked for any room.
func TestBookHoldsOneRoom(t *testing.T) {
	b, calls, status, now, _, _ := bookOf(t)
	ctx := context.Background()
	for range 5 {
		status.Store(500)
		b.Notes(ctx, Room{ID: "bad"}, []Message{msg("a", "T1")})
		status.Store(200)
		if notes, _ := b.Notes(ctx, Room{ID: "good"}, []Message{msg("b", "T1")}); len(notes["b"]) != 1 {
			t.Fatal("no links in the other room")
		}
		*now = now.Add(time.Minute)
	}
	n := calls.Load()
	b.Client.Socket += "x"
	for _, r := range []string{"bad", "good", "third"} {
		b.Notes(ctx, Room{ID: r}, []Message{msg("c", "T1")})
	}
	if calls.Load() != n || len(b.holds) != 2 || b.holds[""].fails != 1 {
		t.Fatalf("%d calls, holds %+v", calls.Load()-n, b.holds)
	}
}

func TestBookBounds(t *testing.T) {
	b, _, _, _, sizes, _ := bookOf(t)
	ctx := context.Background()
	var msgs []Message
	for i := range 120 {
		msgs = append(msgs, msg(fmt.Sprint(i), "x"))
	}
	b.Notes(ctx, Room{ID: "r"}, msgs)
	if fmt.Sprint(*sizes) != "[50 50 20]" {
		t.Fatalf("calls of %v messages", *sizes)
	}
	// Large messages, all of characters JSON writes as six bytes each.
	*sizes = nil
	msgs = nil
	for i := range 20 {
		msgs = append(msgs, msg(fmt.Sprint("big", i), strings.Repeat("\x01", 16000)))
	}
	if notes, _ := b.Notes(ctx, Room{ID: "r"}, msgs); len(notes) != 20 || len(*sizes) < 4 {
		t.Fatalf("%d answered, calls of %v", len(notes), *sizes)
	}
	for i := range 100 {
		var page []Message
		for j := range MaxMessages {
			page = append(page, msg(fmt.Sprint(i, "-", j), "x"))
		}
		b.Notes(ctx, Room{ID: "r"}, page)
	}
	size := func() (n int) {
		for k, p := range b.kept {
			n += k.size(p)
		}
		return n
	}
	if len(b.kept) > maxKept || b.size != size() {
		t.Fatalf("%d messages kept, size %d of %d", len(b.kept), b.size, size())
	}
	// The largest answers.
	for i := range 40 {
		var part []Message
		a := Answer{TTL: MaxTTL}
		for j := range 20 {
			id := fmt.Sprint("huge", i, "-", j)
			part = append(part, msg(id, "x"))
			for range MaxNotes {
				a.Notes = append(a.Notes, Note{id, "x", strings.Repeat("h", MaxHref), strings.Repeat("t", MaxTitle)})
			}
		}
		b.keep(Room{ID: "r"}, part, a, nil)
		if b.size > maxKeptBytes || b.size != size() {
			t.Fatalf("%d bytes kept, counted %d", size(), b.size)
		}
	}
}
