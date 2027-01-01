package chatclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// noise is n bytes that do not repeat.
func noise(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(b)
	return b
}

// TestFilesCentral: a member puts a file of many times MaxBody through a
// central server and posts it; the owner reads the message and the bytes,
// and an instance outside the room gets neither.
func TestFilesCentral(t *testing.T) {
	srvID, a, b, x := newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	addr := central(t, srvID, a.Pin(), b.Pin(), x.Pin())
	dial := func(id *identity.Identity) *Client {
		c, err := NewCentral(addr, srvID.Pin(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	ca, cb, cx := dial(a), dial(b), dial(x)
	ctx := context.Background()
	now := time.Now().UTC()
	room := ids.Room(a.ID(), "room:plans")
	if _, err := ca.PutRecord(ctx, signRoom(t, a, room, 1, now, member(a, now, "alpha"), member(b, now, "beta"))); err != nil {
		t.Fatal(err)
	}
	data := noise(20 << 20)
	sha := shaOf(data)
	var e *Error
	if err := cx.PutFile(ctx, room, sha, int64(len(data)), bytes.NewReader(data)); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("a stranger's put = %v", err)
	}
	if err := cb.PutFile(ctx, room, shaOf([]byte("other")), int64(len(data)), bytes.NewReader(data)); !errors.As(err, &e) || e.Status != 400 {
		t.Fatalf("a put of other bytes = %v", err)
	}
	if err := cb.PutFile(ctx, room, sha, int64(len(data)), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	// Again: the server does not ask for the bytes.
	again := &countReader{r: bytes.NewReader(data)}
	if err := cb.PutFile(ctx, room, sha, int64(len(data)), again); err != nil || again.n != 0 {
		t.Fatalf("a second put sent %d bytes, %v", again.n, err)
	}
	mid, err := ids.NewMessage(b.ID())
	if err != nil {
		t.Fatal(err)
	}
	m := msgstore.Message{ID: mid, Room: room, From: "agent:" + b.ID() + "/beta", Kind: msgstore.KindMsg, Time: now,
		Files: []msgstore.File{{Name: "data.bin", Size: int64(len(data)), SHA256: sha, NoPreview: true}}}
	m.Sig = b.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Files: m.Files})
	if _, err := cb.Post(ctx, m); err != nil {
		t.Fatal(err)
	}
	msgs, _, err := ca.History(ctx, room, 0, 0, 0)
	if err != nil || len(msgs) != 1 || len(msgs[0].Files) != 1 || msgs[0].Files[0] != m.Files[0] {
		t.Fatalf("history = %+v, %v", msgs, err)
	}
	r, size, err := ca.GetFile(ctx, room, sha, m.ID)
	if err != nil || size != int64(len(data)) {
		t.Fatalf("get = %d, %v", size, err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d bytes, %v", len(got), err)
	}
	_ = r.Close()
	if _, _, err := cx.GetFile(ctx, room, sha, m.ID); !errors.As(err, &e) || e.Status != 404 {
		t.Fatalf("a stranger's get = %v", err)
	}
	// Readers left unread hold the client's slots, and only those: messages
	// go on, one more get waits for its ctx.
	var open []io.Closer
	for range centralConns / 2 {
		r, _, err := ca.GetFile(ctx, room, sha, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, r)
	}
	if _, _, err := ca.History(ctx, room, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, _, err := ca.GetFile(short, room, sha, m.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a get over the slots = %v", err)
	}
	for _, r := range open {
		_, _ = r.Close(), r.Close()
	}
	if r, _, err := ca.GetFile(ctx, room, sha, m.ID); err != nil {
		t.Fatal(err)
	} else {
		_ = r.Close()
	}
	for _, c := range []*Client{ca, cb, cx} {
		if n := c.Stats().Breaches; n != 0 {
			t.Fatalf("%d breaches", n)
		}
	}
}

type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// TestGetFileChecksBytes: a server that sends other bytes, too few of them,
// or an answer that is no file, is found out by the reader or before it.
func TestGetFileChecksBytes(t *testing.T) {
	data := noise(100 << 10)
	bad := bytes.Clone(data)
	bad[len(bad)-1] ^= 1
	mid := inst + "." + strings.Repeat("0", 31) + "1"
	send := func(b []byte, length int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("message") != mid {
				t.Errorf("query %q", r.URL.RawQuery)
			}
			if length > 0 {
				w.Header().Set("Content-Length", strconv.Itoa(length))
			}
			_, _ = w.Write(b)
		}
	}
	get := func(t *testing.T, h http.HandlerFunc) (*Client, io.ReadCloser, int64, error) {
		f := newFake(t)
		f.handler.Store(h)
		c := newPlain(f.sock)
		t.Cleanup(c.Close)
		r, n, err := c.GetFile(context.Background(), rm, shaOf(data), mid)
		return c, r, n, err
	}
	t.Run("good", func(t *testing.T) {
		c, r, n, err := get(t, send(data, len(data)))
		if err != nil || n != int64(len(data)) {
			t.Fatal(n, err)
		}
		defer r.Close()
		if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) || c.Stats().Breaches != 0 {
			t.Fatal(len(got), err)
		}
	})
	t.Run("other bytes", func(t *testing.T) {
		c, r, _, err := get(t, send(bad, len(bad)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if got, err := io.ReadAll(r); !errors.Is(err, ErrBreach) || len(got) >= len(bad) {
			t.Fatalf("read %d bytes, %v", len(got), err)
		}
		if _, err := r.Read(make([]byte, 1)); !errors.Is(err, ErrBreach) {
			t.Fatalf("a read after the end = %v", err)
		}
		// Counted, with no back-off: messages go on.
		if c.Stats().Breaches != 1 || c.waiting() != nil {
			t.Fatalf("stats %+v, %v", c.Stats(), c.waiting())
		}
	})
	t.Run("other bytes, read to the exact size", func(t *testing.T) {
		_, r, n, err := get(t, send(bad, len(bad)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := io.CopyN(io.Discard, r, n); !errors.Is(err, ErrBreach) {
			t.Fatalf("read = %v", err)
		}
	})
	t.Run("too few", func(t *testing.T) {
		_, r, _, err := get(t, send(data[:1000], len(data)))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, err := io.ReadAll(r); err == nil {
			t.Fatal("a file cut short was taken whole")
		}
	})
	t.Run("no size", func(t *testing.T) {
		if _, _, _, err := get(t, send(data, 0)); !errors.Is(err, ErrBreach) {
			t.Fatal(err)
		}
	})
	t.Run("over the bound", func(t *testing.T) {
		if _, _, _, err := get(t, send(nil, msgstore.MaxFile+1)); !errors.Is(err, ErrBreach) {
			t.Fatal(err)
		}
	})
}

// TestFileArguments: a call with a value the routes cannot take is refused
// here, so no such value becomes part of a path.
func TestFileArguments(t *testing.T) {
	c := newPlain("/nonexistent")
	sha, mid := strings.Repeat("a", 64), inst+"."+strings.Repeat("0", 32)
	ctx := context.Background()
	for name, err := range map[string]error{
		"room":  c.PutFile(ctx, "../x", sha, 1, nil),
		"hash":  c.PutFile(ctx, rm, "../x", 1, nil),
		"empty": c.PutFile(ctx, rm, sha, 0, nil),
		"large": c.PutFile(ctx, rm, sha, msgstore.MaxFile+1, nil),
	} {
		if err == nil || strings.Contains(err.Error(), "dial") {
			t.Errorf("put, %s: %v", name, err)
		}
	}
	for _, a := range [][3]string{{"../x", sha, mid}, {rm, "../x", mid}, {rm, sha, "../x"}} {
		if _, _, err := c.GetFile(ctx, a[0], a[1], a[2]); err == nil || strings.Contains(err.Error(), "dial") {
			t.Errorf("get %v: %v", a, err)
		}
	}
	if d := chatserver.TransferTime(msgstore.MaxFile); d < time.Minute || d > time.Hour {
		t.Errorf("the largest file may take %v", d)
	}
}
