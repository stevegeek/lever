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

	"github.com/stevegeek/lever/v2/internal/usageledger"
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

// usageMeter appends one record per Messages API call. The records go to
// one writer goroutine, so a slow disk or the daily prune never holds up a
// call; a record that finds the queue full is dropped. A failure to record
// is logged and never fails the call.
type usageMeter struct {
	ledger    *usageledger.Ledger
	retention time.Duration
	log       *slog.Logger
	now       func() time.Time

	// budgets counts the tokens of agents with a budget (llmbudget.go).
	budgets budgetTracker

	queue   chan usageledger.Record
	pending sync.WaitGroup // records queued and not yet written (wait)

	mu          sync.Mutex
	prunedDay   string
	warnedWrite bool
	warnedDrop  bool

	// fails is each agent's failed calls in the current minute: only
	// failedPerMinute of them are written, the rest are counted.
	failMu sync.Mutex
	fails  map[string]*failWindow
}

// usageQueueDepth bounds the records waiting for the writer.
const usageQueueDepth = 4096

// failedPerMinute is how many calls an agent makes that are not answered 2xx
// that the ledger writes each minute; the rest of that minute's are counted
// in one record (usageledger.Record.Suppressed). A failed call is free to
// make, so without a bound an agent could fill the write queue, and with it
// drop other agents' records, or fill the day file.
const failedPerMinute = 10

// failFlushEvery is how often the writer closes the windows that ended.
const failFlushEvery = time.Minute

// failWindow is one agent's failed calls in one minute.
type failWindow struct {
	start      time.Time
	written    int
	suppressed int64
	last       usageledger.Record // the latest failed call, for the aggregate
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
	m := &usageMeter{ledger: l, retention: c.Retention, log: log, now: time.Now, queue: make(chan usageledger.Record, usageQueueDepth)}
	go m.writer()
	return m
}

// record queues r for the writer; it never blocks. A call that was not
// answered 2xx passes through failedPerMinute (an agent's free calls).
func (m *usageMeter) record(r usageledger.Record) {
	m.budgets.add(r)
	// A failed call that carries token counts (a stream that failed after its
	// usage was reported) is always written: it is spend, not noise.
	if (r.Status < 200 || r.Status > 299) && tokensOf(r) == 0 {
		if !m.admitFailure(r) {
			return
		}
	}
	m.enqueue(r)
}

// admitFailure says whether a failed call is written. An agent's first
// failedPerMinute in a minute are; the rest are counted, and written as one
// aggregate record when the minute ends (the next failed call of the agent
// in a later minute, or the writer's tick).
func (m *usageMeter) admitFailure(r usageledger.Record) bool {
	m.failMu.Lock()
	if m.fails == nil {
		m.fails = map[string]*failWindow{}
	}
	w := m.fails[r.Agent]
	var done *usageledger.Record
	if w != nil && !r.At.Before(w.start.Add(failFlushEvery)) {
		done = w.aggregate()
		w = nil
	}
	if w == nil {
		w = &failWindow{start: r.At}
		m.fails[r.Agent] = w
	}
	ok := w.written < failedPerMinute
	if ok {
		w.written++
	} else {
		w.suppressed++
		w.last = r
	}
	m.failMu.Unlock()
	if done != nil {
		m.enqueue(*done)
	}
	return ok
}

// aggregate is the record of a window's suppressed calls, nil when there are
// none.
func (w *failWindow) aggregate() *usageledger.Record {
	if w.suppressed == 0 {
		return nil
	}
	// The record stands for the last of them and says how many came before it.
	return &usageledger.Record{At: w.last.At, Agent: w.last.Agent, Status: w.last.Status, Suppressed: w.suppressed - 1}
}

// flushFailures writes the aggregates of the windows that ended before now
// and forgets them (the writer's tick), so a flood that stops is still
// counted and the table does not grow.
func (m *usageMeter) flushFailures(now time.Time) {
	m.failMu.Lock()
	var done []usageledger.Record
	for agent, w := range m.fails {
		if now.Before(w.start.Add(failFlushEvery)) {
			continue
		}
		if a := w.aggregate(); a != nil {
			done = append(done, *a)
		}
		delete(m.fails, agent)
	}
	m.failMu.Unlock()
	for _, r := range done {
		m.enqueue(r)
	}
}

// enqueue hands r to the writer; it never blocks.
func (m *usageMeter) enqueue(r usageledger.Record) {
	m.pending.Add(1)
	select {
	case m.queue <- r:
	default:
		m.pending.Done()
		if m.warnOnce(&m.warnedDrop) {
			m.log.Warn("usage ledger: write queue full, dropping records; further drops are not logged")
		}
	}
}

func (m *usageMeter) warnOnce(flag *bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	first := !*flag
	*flag = true
	return first
}

func (m *usageMeter) writer() {
	tick := time.NewTicker(failFlushEvery)
	defer tick.Stop()
	for {
		select {
		case r, ok := <-m.queue:
			if !ok {
				return
			}
			if err := m.ledger.Append(r); err != nil && m.warnOnce(&m.warnedWrite) {
				m.log.Warn("usage ledger: append failed; further failures are not logged", "err", err)
			}
			m.pruneDaily(r.At)
			m.pending.Done()
		case <-tick.C:
			m.flushFailures(m.now())
		}
	}
}

// wait returns once every record queued so far is written (tests).
func (m *usageMeter) wait() { m.pending.Wait() }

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

// statusClientClosed is the status a call is recorded with when the agent
// gave up before the upstream answered (nginx's 499).
const statusClientClosed = 499

// failed records a call the upstream never answered: 502, or 499 when the
// agent itself went away.
func (m *usageMeter) failed(r *http.Request, err error) {
	if m == nil {
		return
	}
	if c, ok := callOf(r.Context()); ok {
		status := http.StatusBadGateway
		if errors.Is(err, context.Canceled) {
			status = statusClientClosed
		}
		m.record(usageledger.Record{At: c.at, Agent: c.agent, Status: status})
	}
}

// refused records a metered call the broker refused before the upstream
// saw it.
func (m *usageMeter) refused(r *http.Request, agent string, status int) {
	if m == nil || !meteredPath(r.Method, r.URL.EscapedPath()) {
		return
	}
	m.record(usageledger.Record{At: m.now(), Agent: agent, Status: status})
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
	maxMeteredJSON = 4 << 20
	maxMeteredLine = 1 << 20
)

// meterBody passes the answer through unchanged and reads its usage on the
// way: the JSON body at its end, or each SSE event as it completes.
type meterBody struct {
	rc   io.ReadCloser
	rec  usageledger.Record
	done func(usageledger.Record)

	buf      []byte
	event    []byte // SSE: the current event's data lines, joined by \n
	dropEv   bool   // SSE: the current event's data passed maxMeteredLine
	overflow bool   // JSON: the body passed maxMeteredJSON; SSE: dropping a long line
	sawUsage bool
	seen     int64 // body bytes passed to the agent
	stopped  bool
	errored  bool
	once     sync.Once
}

func (b *meterBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 {
		b.seen += int64(n)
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
		} else {
			b.dropEv = true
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

// sseLine reads one line of the event stream: data lines join the current
// event (an event may split its data over several), and a blank line ends
// it. Only the data matters: it carries its event's type in its JSON.
func (b *meterBody) sseLine(line []byte) {
	if len(line) == 0 {
		b.sseEvent()
		return
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok || b.dropEv {
		return
	}
	data, _ = bytes.CutPrefix(data, []byte(" "))
	if len(b.event)+len(data)+1 > maxMeteredLine {
		b.dropEv, b.event = true, b.event[:0]
		return
	}
	if len(b.event) > 0 {
		b.event = append(b.event, '\n')
	}
	b.event = append(b.event, data...)
}

// sseEvent reads the usage of the event just ended. Content deltas, most of
// the stream, are skipped without decoding.
func (b *meterBody) sseEvent() {
	data, drop := b.event, b.dropEv
	b.event, b.dropEv = b.event[:0], false
	if drop || len(data) == 0 || !bytes.Contains(data, []byte(`"message_`)) && !bytes.Contains(data, []byte(`"error"`)) {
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
	if json.Unmarshal(data, &ev) != nil {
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
		if b.rec.Stream && eof && !b.overflow && len(b.buf) > 0 {
			// A last line with no newline after it.
			b.sseLine(bytes.TrimRight(b.buf, "\r"))
		}
		if b.rec.Stream && eof {
			b.sseEvent() // an event the stream ended without a blank line after
		}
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
		if !b.rec.Complete {
			// The usage was never final (a stream the agent closed before
			// its last event, an answer too large to read): charge what the
			// bytes it received suggest, about four to a token, so closing
			// early never makes output free.
			b.rec.Output = max(b.rec.Output, b.seen/4)
		}
		b.buf = nil
		b.done(b.rec)
	})
}
