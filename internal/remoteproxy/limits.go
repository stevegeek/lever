package remoteproxy

import (
	"bytes"
	"io"
	"net/http"
	"sync"
	"time"
)

// The per-login limits of the JSON writes and the chat reads, and the time a
// request's body has. Files, dictation and read-aloud have their own beside
// these.
//
// The page's own reads (chatui/chat.js): a tab reads its open room and the
// room list each at most once every 1.5 s (REFRESH_GAP_MS), however many
// events arrive, and one of each at a time; with nothing happening, a
// visible tab reads each once every 15 s. So a tab makes 80 chat reads a
// minute at the most, and 8 when quiet, and holds two at once, three while
// it loads earlier messages. In a room a chat hook reads it also asks for the
// links after a read with a new message (readNotes): 120 a minute at the
// most, and one or two more at once. chatReadsMinute is 15 tabs at that most, or 150
// quiet ones; chatReadsAtOnce is 12 tabs loading earlier messages together.
// The unread signal in another site's page (chatui/embedunread.js) reads the
// list alone: 40 a minute at the most, and 2 when quiet.
const (
	chatReadsMinute = 1800
	chatReadsAtOnce = 64
	// writesAtOnce is one login's JSON writes under way, whatever they wait
	// for. A tab has a few at the most: a send, a read mark, a verb.
	writesAtOnce = 32
	// requestBodyWait is how long a request's body may take to arrive. The
	// upload and the dictation clip, which are large, set their own.
	requestBodyWait = 30 * time.Second
)

// inFlight bounds the requests of each login under way at once.
type inFlight struct {
	mu sync.Mutex
	n  map[string]int
}

// begin takes one of login's max places; done gives it back.
func (f *inFlight) begin(login string, max int) (done func(), ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.n[login] >= max {
		return nil, false
	}
	if f.n == nil {
		f.n = map[string]int{}
	}
	f.n[login]++
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.n[login]--; f.n[login] <= 0 {
			delete(f.n, login)
		}
	}, true
}

// limitRow applies the per-login limits of row to c, and reads a JSON body
// into memory. ok is false after a refusal; done, never nil, ends the
// request's place.
func (g *gate) limitRow(c *call, row *route) (done func(), ok bool) {
	refuse := func(status int, word, retryAfter string) {
		if retryAfter != "" {
			c.w.Header().Set("Retry-After", retryAfter)
		}
		c.line.Reason = word
		d := DecisionDenyWrite
		if row.chatRead {
			d = DecisionDenyChat
		}
		g.answerPlain(c.w, c.r, c.line, d, status, word)
	}
	switch {
	case row.chatRead:
		done, ok = g.chatReads.begin(c.login, chatReadsAtOnce)
		if !ok {
			refuse(http.StatusTooManyRequests, "rate", "2")
			return func() {}, false
		}
		if ok, _ := g.chatReadRate.take(c.login); !ok {
			refuse(http.StatusTooManyRequests, "rate", "15")
			return done, false
		}
	case row.rule == ruleJSON:
		done, ok = g.writes.begin(c.login, writesAtOnce)
		if !ok {
			refuse(http.StatusTooManyRequests, "rate", "2")
			return func() {}, false
		}
		// Read here, under ServeHTTP's deadline, so no handler waits for a
		// body. At its end net/http lifts the deadline, which is not for the
		// work that follows; a body that failed keeps it, or net/http would
		// wait for the rest of it before it answers.
		body, err := io.ReadAll(c.r.Body)
		switch {
		case tooLarge(err):
			refuse(http.StatusRequestEntityTooLarge, "too-long", "")
			return done, false
		case timedOut(err):
			refuse(http.StatusRequestTimeout, "timeout", "")
			return done, false
		case err != nil:
			refuse(http.StatusBadRequest, "bad-request", "")
			return done, false
		}
		c.r.Body = io.NopCloser(bytes.NewReader(body))
	default:
		return func() {}, true
	}
	return done, true
}

// boundBody gives a request with a body bodyWait to send it, whatever
// answers: the server has no ReadTimeout (serve.go), and net/http reads the
// rest of a refused request's body before it answers.
func (g *gate) boundBody(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		return
	}
	wait := g.bodyWait
	if wait <= 0 {
		wait = requestBodyWait
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(wait))
}
