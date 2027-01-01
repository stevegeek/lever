package chatclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// The file routes. Their bytes are streamed, outside the answer cap of the
// other calls, and take at most half of the client's connections, so files
// never hold up messages: a call over that waits until one ends or its ctx
// does.

// filePath checks what a file route is asked for and answers its path.
func filePath(room, sha string) (string, error) {
	if !ids.ValidRoom(room) || !msgstore.ValidSHA256(sha) {
		return "", errors.New("chatclient: a file needs a room id and a sha256 of 64 lower-case hex digits")
	}
	return "/v1/rooms/" + url.PathEscape(room) + "/files/" + sha, nil
}

// slot takes a transfer slot; the caller calls release once.
func (c *Client) slot(ctx context.Context) (release func(), err error) {
	if err := c.waiting(); err != nil {
		return nil, err
	}
	select {
	case c.slots <- struct{}{}:
		return func() { <-c.slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("chatclient: %w", ctx.Err())
	}
}

// PutFile stores the size bytes of r, whose SHA-256 is sha, as a file of
// this instance in room, for a message it posts next (the server drops a
// file no message names after an hour). The server refuses bytes with
// another size or hash, and does not ask for the bytes of a file it holds.
// r is not read once PutFile has returned.
func (c *Client) PutFile(ctx context.Context, room, sha string, size int64, r io.Reader) error {
	path, err := filePath(room, sha)
	if err != nil {
		return err
	}
	if size < 1 || size > msgstore.MaxFile {
		return fmt.Errorf("chatclient: a file is 1 to %d bytes", msgstore.MaxFile)
	}
	release, err := c.slot(ctx)
	if err != nil {
		return err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, chatserver.TransferTime(size))
	defer cancel()
	body := &putBody{r: r}
	defer body.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+path, body)
	if err != nil {
		return fmt.Errorf("chatclient: %w", err)
	}
	req.ContentLength = size
	req.Header.Set(chatserver.ProtocolHeader, strconv.Itoa(chatserver.Protocol))
	req.Header.Set("Content-Type", "application/octet-stream")
	// The bytes are sent only when the server asks for them, so a refusal
	// is read as one, and not lost to a connection closed under the body.
	req.Header.Set("Expect", "100-continue")
	resp, err := c.files.Do(req)
	if err != nil {
		return fmt.Errorf("chatclient: %w", err)
	}
	defer resp.Body.Close()
	raw, err := c.answer(resp)
	if err != nil {
		return err
	}
	var ans struct{}
	if err := decodeStrict(raw, &ans); err != nil {
		return c.breach(fmt.Errorf("%w: %v", ErrBreach, err))
	}
	c.ok()
	return nil
}

// putBody is a request body the transport does not read after Close: it may
// still be sending when it answers the call.
type putBody struct {
	mu     sync.Mutex
	r      io.Reader
	closed bool
}

func (b *putBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return 0, errors.New("chatclient: the call has ended")
	}
	return b.r.Read(p)
}

func (b *putBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

// GetFile is the file sha of the message in room, and its size as the
// server says it; the caller compares that with the size the message
// signs. The server serves only a file of a message this instance may read:
// an *Error with status 404, or 410 once the file is no longer kept.
//
// The reader checks the bytes: it ends with an error in place of io.EOF,
// and holds back the last bytes, when they do not have the size and the
// SHA-256. What it gave before that is not checked, so a caller copies it
// to a private file and uses that only after the end. The caller closes the
// reader, which holds a connection until then.
func (c *Client) GetFile(ctx context.Context, room, sha, message string) (io.ReadCloser, int64, error) {
	path, err := filePath(room, sha)
	if err != nil {
		return nil, 0, err
	}
	if !ids.ValidMessage(message) {
		return nil, 0, fmt.Errorf("chatclient: %q is not a message id", message)
	}
	release, err := c.slot(ctx)
	if err != nil {
		return nil, 0, err
	}
	ctx, cancel := context.WithCancel(ctx)
	f := &fileReader{c: c, want: sha, h: sha256.New()}
	f.end = func() { cancel(); release() }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+url.Values{"message": {message}}.Encode(), nil)
	if err != nil {
		f.end()
		return nil, 0, fmt.Errorf("chatclient: %w", err)
	}
	req.Header.Set(chatserver.ProtocolHeader, strconv.Itoa(chatserver.Protocol))
	// The time to connect and to read the answer's head or a refusal, then
	// (below) the time of the bytes.
	timer := time.AfterFunc(callTimeout, cancel)
	f.end = func() { timer.Stop(); cancel(); release() }
	resp, err := c.files.Do(req)
	if err != nil {
		f.end()
		return nil, 0, fmt.Errorf("chatclient: %w", err)
	}
	f.body = resp.Body
	if resp.StatusCode != http.StatusOK {
		defer f.Close()
		_, err := c.answer(resp)
		return nil, 0, err
	}
	if resp.ContentLength < 1 || resp.ContentLength > msgstore.MaxFile {
		defer f.Close()
		return nil, 0, c.breach(fmt.Errorf("%w: a file of %d bytes", ErrBreach, resp.ContentLength))
	}
	f.left = resp.ContentLength
	timer.Reset(chatserver.TransferTime(resp.ContentLength))
	c.ok()
	return f, resp.ContentLength, nil
}

// fileReader is the body of one GetFile.
type fileReader struct {
	c    *Client
	body io.ReadCloser
	want string
	h    hash.Hash
	left int64 // bytes still to come
	err  error // what every Read answers from now on
	once sync.Once
	end  func() // stops the call and gives its slot back
}

func (f *fileReader) Read(p []byte) (int, error) {
	if f.err != nil || len(p) == 0 {
		return 0, f.err
	}
	n, err := f.body.Read(p)
	f.h.Write(p[:n])
	f.left -= int64(n)
	switch {
	case f.left == 0:
		// Checked with the last bytes, for a caller that reads exactly the
		// size and never sees the end.
		f.err = io.EOF
		if hex.EncodeToString(f.h.Sum(nil)) != f.want {
			f.err = f.c.badFile()
			return 0, f.err
		}
		return n, nil
	case err == io.EOF:
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		f.err = fmt.Errorf("chatclient: %w", err)
	}
	return n, f.err
}

func (f *fileReader) Close() error {
	f.once.Do(func() {
		f.end()
		_ = f.body.Close()
	})
	return nil
}

// badFile counts a file whose bytes are not the ones asked for. It is a
// breach with no back-off: one bad file must not stop the messages.
func (c *Client) badFile() error {
	c.mu.Lock()
	c.breaches++
	c.mu.Unlock()
	return fmt.Errorf("%w: a file with another sha256", ErrBreach)
}
