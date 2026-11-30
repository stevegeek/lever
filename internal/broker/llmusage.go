package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/usageledger"
)

// UsageConfig is where the broker records the tokens agents' Claude API
// calls used (package usageledger).
type UsageConfig struct {
	// Dir is the usage ledger. "" records nothing: the state directory is
	// inside the tree, where an agent could rewrite the record.
	Dir string
	// Retention is how long day files are kept (usageledger.DefaultRetention
	// when zero).
	Retention time.Duration
}

// usageMeter appends one record per Messages API call. A failure to record
// is logged and never fails the call.
type usageMeter struct {
	ledger    *usageledger.Ledger
	retention time.Duration
	log       *slog.Logger
	now       func() time.Time

	mu         sync.Mutex
	prunedDay  string
	warnedOnce bool
}

func newUsageMeter(c UsageConfig, log *slog.Logger) *usageMeter {
	if c.Dir == "" {
		return nil
	}
	l, err := usageledger.Open(c.Dir)
	if err != nil {
		log.Warn("usage ledger: not recording token usage", "err", err)
		return nil
	}
	if c.Retention <= 0 {
		c.Retention = usageledger.DefaultRetention
	}
	return &usageMeter{ledger: l, retention: c.Retention, log: log, now: time.Now}
}

func (m *usageMeter) record(r usageledger.Record) {
	if err := m.ledger.Append(r); err != nil {
		m.mu.Lock()
		warn := !m.warnedOnce
		m.warnedOnce = true
		m.mu.Unlock()
		if warn {
			m.log.Warn("usage ledger: append failed; further failures are not logged", "err", err)
		}
	}
	m.pruneDaily(r.At)
}

// pruneDaily deletes expired day files at most once per UTC day.
func (m *usageMeter) pruneDaily(at time.Time) {
	day := usageledger.DayFile(at)
	m.mu.Lock()
	if m.prunedDay == day {
		m.mu.Unlock()
		return
	}
	m.prunedDay = day
	m.mu.Unlock()
	if _, err := usageledger.Prune(m.ledger.Dir(), at, m.retention); err != nil {
		m.log.Warn("usage ledger: prune failed", "err", err)
	}
}

type usageCallKey struct{}

// usageCall is a metered request's caller, carried on its context from the
// handler to ModifyResponse and ErrorHandler.
type usageCall struct {
	agent string
	at    time.Time
}

// meteredPath is the one Messages API path that uses tokens; count_tokens
// and the model list do not.
func meteredPath(method, path string) bool {
	return method == http.MethodPost && path == "/v1/messages"
}

func (m *usageMeter) withCall(r *http.Request, agent string) *http.Request {
	if m == nil || !meteredPath(r.Method, r.URL.EscapedPath()) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), usageCallKey{}, usageCall{agent: agent, at: m.now()}))
}

func callOf(ctx context.Context) (usageCall, bool) {
	c, ok := ctx.Value(usageCallKey{}).(usageCall)
	return c, ok
}

// failed records a call the upstream never answered.
func (m *usageMeter) failed(r *http.Request) {
	if m == nil {
		return
	}
	if c, ok := callOf(r.Context()); ok {
		m.record(usageledger.Record{At: c.at, Agent: c.agent, Status: http.StatusBadGateway})
	}
}

// meter wraps a metered answer's body so the usage it reports is recorded
// when the proxy has copied it to the agent. An answer that is not 2xx is
// recorded at once, with no counts.
func (m *usageMeter) meter(resp *http.Response) {
	if m == nil || resp.Request == nil {
		return
	}
	c, ok := callOf(resp.Request.Context())
	if !ok {
		return
	}
	rec := usageledger.Record{At: c.at, Agent: c.agent, Status: resp.StatusCode, RequestID: resp.Header.Get("request-id")}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		m.record(rec)
		return
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	rec.Stream = strings.HasPrefix(ct, "text/event-stream")
	if resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity" {
		// The proxy asks for no encoding; one anyway cannot be read.
		m.record(rec)
		return
	}
	resp.Body = &meterBody{rc: resp.Body, rec: rec, done: m.record}
}

// Bounds on what a meterBody holds: a whole JSON answer, or one SSE line.
const (
	maxMeteredJSON = 16 << 20
	maxMeteredLine = 1 << 20
)

// meterBody passes the answer through unchanged and reads its usage on the
// way: the JSON body at its end, or each SSE data line as it completes.
type meterBody struct {
	rc   io.ReadCloser
	rec  usageledger.Record
	done func(usageledger.Record)

	buf      []byte
	overflow bool // JSON: the body passed maxMeteredJSON; SSE: dropping a long line
	sawUsage bool
	stopped  bool
	errored  bool
	once     sync.Once
}

func (b *meterBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.feed(p[:n])
	}
	if errors.Is(err, io.EOF) {
		b.finish(true)
	}
	return n, err
}

func (b *meterBody) Close() error {
	b.finish(false)
	return b.rc.Close()
}

func (b *meterBody) feed(p []byte) {
	if !b.rec.Stream {
		if b.overflow {
			return
		}
		if len(b.buf)+len(p) > maxMeteredJSON {
			b.overflow, b.buf = true, nil
			return
		}
		b.buf = append(b.buf, p...)
		return
	}
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if !b.overflow {
				if len(b.buf)+len(p) > maxMeteredLine {
					b.overflow, b.buf = true, nil
				} else {
					b.buf = append(b.buf, p...)
				}
			}
			return
		}
		if !b.overflow && len(b.buf)+i <= maxMeteredLine {
			b.buf = append(b.buf, p[:i]...)
			b.sseLine(bytes.TrimRight(b.buf, "\r"))
		}
		b.buf, b.overflow = b.buf[:0], false
		p = p[i+1:]
	}
}

// apiUsage is the Messages API usage block. Pointers tell a field that is
// absent (a message_delta that repeats only output_tokens) from a zero.
type apiUsage struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheWrite    *int64 `json:"cache_creation_input_tokens"`
	CacheCreation *struct {
		OneHour *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	ServerToolUse *struct {
		WebSearches *int64 `json:"web_search_requests"`
	} `json:"server_tool_use"`
}

func (b *meterBody) apply(u *apiUsage) {
	if u == nil {
		return
	}
	b.sawUsage = true
	set := func(dst *int64, v *int64) {
		if v != nil {
			*dst = *v
		}
	}
	set(&b.rec.Input, u.Input)
	set(&b.rec.Output, u.Output)
	set(&b.rec.CacheRead, u.CacheRead)
	set(&b.rec.CacheWrite, u.CacheWrite)
	if u.CacheCreation != nil {
		set(&b.rec.CacheWrite1h, u.CacheCreation.OneHour)
	}
	if u.ServerToolUse != nil {
		set(&b.rec.WebSearches, u.ServerToolUse.WebSearches)
	}
}

// sseLine reads one line of the event stream. Only data lines matter: each
// carries its event's type in its JSON.
func (b *meterBody) sseLine(line []byte) {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Message *struct {
			Model string    `json:"model"`
			Usage *apiUsage `json:"usage"`
		} `json:"message"`
		Usage *apiUsage `json:"usage"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &ev) != nil {
		return
	}
	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			b.rec.Model = ev.Message.Model
			b.apply(ev.Message.Usage)
		}
	case "message_delta":
		// Its usage is cumulative: the counts so far, not an increment.
		b.apply(ev.Usage)
	case "message_stop":
		b.stopped = true
	case "error":
		b.errored = true
	}
}

// finish records the call once: at the end of the body (eof) or when the
// proxy closes it early.
func (b *meterBody) finish(eof bool) {
	b.once.Do(func() {
		if b.rec.Stream {
			b.rec.Complete = eof && b.stopped && !b.errored && b.sawUsage
		} else if eof && !b.overflow {
			var msg struct {
				Model string    `json:"model"`
				Usage *apiUsage `json:"usage"`
			}
			if json.Unmarshal(b.buf, &msg) == nil {
				b.rec.Model = msg.Model
				b.apply(msg.Usage)
				b.rec.Complete = msg.Usage != nil
			}
		}
		b.buf = nil
		b.done(b.rec)
	})
}
