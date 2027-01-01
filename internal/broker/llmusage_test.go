package broker

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stevegeek/lever/v2/internal/usageledger"
)

// usageBroker is a broker with an LLM proxy to up and a usage ledger in a
// temp dir (returned).
func usageBroker(t *testing.T, up string) (*Broker, string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "usage-ledger")
	b, caller := New(testConfig(t, withLLM(t, []byte("sk-REAL-KEY"), up), func(c *Config) { c.Usage = UsageConfig{Dir: dir} })), "worker"
	return b, caller, dir
}

func callLLM(t *testing.T, b *Broker, caller, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := newMTLSRequest(t, b, caller, http.MethodPost, "/llm"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+mintLLM(t, b.keys.Private, caller, b.MinEpoch()))
	req.Header.Set("Accept-Encoding", "gzip, br")
	b.JailHandler().ServeHTTP(rec, req)
	if b.usage != nil {
		b.usage.wait()
	}
	return rec
}

func usageRecords(t *testing.T, dir string) []usageledger.Record {
	t.Helper()
	var out []usageledger.Record
	if err := usageledger.Read(dir, time.Time{}, time.Time{}, func(r usageledger.Record) { out = append(out, r) }); err != nil {
		t.Fatal(err)
	}
	return out
}

const streamBody = "event: message_start\n" +
	`data: {"type":"message_start","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":12,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,"cache_creation":{"ephemeral_5m_input_tokens":100,"ephemeral_1h_input_tokens":200},"output_tokens":1}}}` + "\n\n" +
	"event: content_block_delta\n" +
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\r\n\r\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":57,"server_tool_use":{"web_search_requests":2}}}` + "\n\n" +
	"event: message_stop\n" +
	`data: {"type":"message_stop"}` + "\n\n"

// A streamed answer is passed through unchanged, and its usage is recorded:
// message_start's counts, message_delta's cumulative output, read across
// chunk boundaries; the upstream is asked for no encoding.
func TestLLMUsageRecordsStream(t *testing.T) {
	var gotEncoding string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEncoding = r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_1")
		for i := 0; i < len(streamBody); i += 7 {
			io.WriteString(w, streamBody[i:min(i+7, len(streamBody))])
			w.(http.Flusher).Flush()
		}
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	rec := callLLM(t, b, caller, "/v1/messages", `{"model":"claude-opus-5-5","stream":true}`)
	if rec.Code != 200 || rec.Body.String() != streamBody {
		t.Fatalf("status %d, body changed: %q", rec.Code, rec.Body.String())
	}
	if gotEncoding == "br" || strings.Contains(gotEncoding, "br") {
		t.Fatalf("upstream asked for %q", gotEncoding)
	}
	rs := usageRecords(t, dir)
	if len(rs) != 1 {
		t.Fatalf("records %+v", rs)
	}
	r := rs[0]
	want := usageledger.Record{At: r.At, Agent: caller, Model: "claude-opus-5-5", Status: 200, Stream: true, Complete: true,
		Input: 12, Output: 57, CacheRead: 4000, CacheWrite: 300, CacheWrite1h: 200, WebSearches: 2, RequestID: "req_1"}
	if r != want {
		t.Fatalf("record\n got %+v\nwant %+v", r, want)
	}
}

// A JSON answer is read whole at its end.
func TestLLMUsageRecordsJSON(t *testing.T) {
	body := `{"id":"m2","type":"message","model":"claude-sonnet-5-5","content":[{"type":"text","text":"ok"}],` +
		`"usage":{"input_tokens":5,"output_tokens":9,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	rec := callLLM(t, b, caller, "/v1/messages", `{}`)
	if rec.Code != 200 || rec.Body.String() != body {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	rs := usageRecords(t, dir)
	if len(rs) != 1 || rs[0].Model != "claude-sonnet-5-5" || rs[0].Input != 5 || rs[0].Output != 9 || !rs[0].Complete || rs[0].Stream {
		t.Fatalf("records %+v", rs)
	}
}

// An upstream that compresses when asked (as the API does) is still read:
// the transport asks for gzip and hands the meter, and the agent, the plain
// body.
func TestLLMUsageReadsGzippedUpstream(t *testing.T) {
	body := `{"model":"claude-opus-5-5","usage":{"input_tokens":21,"output_tokens":34}}`
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			io.WriteString(w, body)
			return
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		io.WriteString(gz, body)
		gz.Close()
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	rec := callLLM(t, b, caller, "/v1/messages", `{}`)
	if rec.Code != 200 || rec.Body.String() != body {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	rs := usageRecords(t, dir)
	if len(rs) != 1 || rs[0].Input != 21 || rs[0].Output != 34 || !rs[0].Complete {
		t.Fatalf("records %+v", rs)
	}
}

// count_tokens and the model list use no tokens: nothing is recorded. An
// error answer is recorded with no counts.
func TestLLMUsageSkipsUnmeteredAndRecordsErrors(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"input_tokens":40}`)
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	callLLM(t, b, caller, "/v1/messages/count_tokens", `{}`)
	if rs := usageRecords(t, dir); len(rs) != 0 {
		t.Fatalf("count_tokens recorded: %+v", rs)
	}
	if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d", rec.Code)
	}
	rs := usageRecords(t, dir)
	if len(rs) != 1 || rs[0].Status != 429 || rs[0].Complete || rs[0].Input != 0 {
		t.Fatalf("records %+v", rs)
	}
}

// A stream cut before message_stop is recorded as incomplete, with the
// counts reported so far; its output is at least what the bytes the agent
// received suggest (about four to a token), so a cut is never free.
func TestLLMUsageIncompleteStream(t *testing.T) {
	cut := streamBody[:strings.Index(streamBody, "event: message_delta")]
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, cut)
	}))
	defer up.Close()
	b, caller, dir := usageBroker(t, up.URL)
	callLLM(t, b, caller, "/v1/messages", `{}`)
	rs := usageRecords(t, dir)
	if len(rs) != 1 || rs[0].Complete || rs[0].Input != 12 || rs[0].Output != int64(len(cut))/4 {
		t.Fatalf("records %+v", rs)
	}
}

// With no ledger configured the proxy works as before and records nothing.
func TestLLMUsageOff(t *testing.T) {
	var key, auth string
	up := fakeAnthropic(t, &key, &auth)
	defer up.Close()
	b, caller := newTestBrokerForLLM(t, []byte("k"), up.URL)
	if b.usage != nil {
		t.Fatal("usage meter on without a ledger")
	}
	if rec := callLLM(t, b, caller, "/v1/messages", `{}`); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
}

// meterBody records once, on EOF or on an early Close, and drops an SSE
// line past its bound without losing the lines after it.
func TestMeterBodyBounds(t *testing.T) {
	long := "data: " + strings.Repeat("x", maxMeteredLine+10) + "\n\n"
	// The second event splits its JSON over two data lines (the SSE spec
	// joins them with a newline); the last has no blank line after it.
	body := long + "event: message_start\ndata: {\"type\":\"message_start\",\n" +
		"data: \"message\":{\"model\":\"m\",\"usage\":{\"input_tokens\":3}}}\r\n\r\n" +
		"data: {\"type\":\"message_stop\"}"
	var got []usageledger.Record
	mb := &meterBody{rc: io.NopCloser(iotest.HalfReader(strings.NewReader(body))), rec: usageledger.Record{Stream: true},
		done: func(r usageledger.Record) { got = append(got, r) }}
	if _, err := io.Copy(io.Discard, mb); err != nil {
		t.Fatal(err)
	}
	mb.Close()
	if len(got) != 1 || got[0].Input != 3 || !got[0].Complete {
		t.Fatalf("records %+v", got)
	}

	got = nil
	mb = &meterBody{rc: io.NopCloser(strings.NewReader(`{"usage":{"input_tokens":1}}`)), done: func(r usageledger.Record) { got = append(got, r) }}
	mb.Close()
	if len(got) != 1 || got[0].Complete || got[0].Input != 0 {
		t.Fatalf("early close: %+v", got)
	}
}

// An agent that goes away mid-stream leaves an incomplete record with the
// counts so far; one that goes away before the answer, a 499.
func TestLLMUsageAgentGoesAway(t *testing.T) {
	var got []usageledger.Record
	mb := &meterBody{rc: io.NopCloser(strings.NewReader(streamBody)), rec: usageledger.Record{Stream: true},
		done: func(r usageledger.Record) { got = append(got, r) }}
	buf := make([]byte, strings.Index(streamBody, "event: content_block_delta"))
	if _, err := io.ReadFull(mb, buf); err != nil {
		t.Fatal(err)
	}
	mb.Close()
	mb.Close()
	if len(got) != 1 || got[0].Complete || got[0].Input != 12 || got[0].Model != "claude-opus-5-5" {
		t.Fatalf("records %+v", got)
	}

	dir := filepath.Join(t.TempDir(), "usage")
	m := newUsageMeter(UsageConfig{Dir: dir}, slogDiscard())
	req := m.withCall(httptest.NewRequest(http.MethodPost, "/v1/messages", nil), "alpha")
	m.failed(req, context.Canceled)
	m.failed(req, errors.New("connection refused"))
	m.wait()
	rs := usageRecords(t, dir)
	if len(rs) != 2 || rs[0].Status != 499 || rs[1].Status != 502 || rs[0].Agent != "alpha" {
		t.Fatalf("records %+v", rs)
	}
}

// A full write queue drops the record; the call is never held up.
func TestLLMUsageQueueFullDrops(t *testing.T) {
	m := &usageMeter{queue: make(chan usageledger.Record), log: slogDiscard()}
	done := make(chan struct{})
	go func() { m.record(usageledger.Record{Agent: "a"}); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("record blocked on a full queue")
	}
	m.wait()
}

func slogDiscard() *slog.Logger { return slog.New(slog.DiscardHandler) }

// One agent's free failing calls neither flood the queue (and so drop another
// agent's records) nor fill the day file: failedPerMinute of them are
// written, the rest counted in one record, and a summary still counts them all.
func TestLLMUsageFailedCallsAreBounded(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	m := newUsageMeter(UsageConfig{Dir: dir}, slogDiscard())
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return t0 }
	const flood = 5000
	for i := 0; i < flood; i++ {
		m.record(usageledger.Record{At: t0.Add(time.Duration(i) * time.Millisecond), Agent: "noisy", Status: 400})
	}
	// Another agent's real call goes through while the flood is on.
	m.record(usageledger.Record{At: t0, Agent: "quiet", Status: 200, Complete: true, Input: 7, Output: 3})
	m.wait()
	rs := usageRecords(t, dir)
	var noisy, quiet int
	for _, r := range rs {
		switch r.Agent {
		case "noisy":
			noisy++
		case "quiet":
			quiet++
		}
	}
	if noisy != failedPerMinute || quiet != 1 {
		t.Fatalf("written: noisy %d (want %d), quiet %d (want 1)", noisy, failedPerMinute, quiet)
	}
	// The minute ends: the rest is written as one record, and nothing is lost
	// from the totals.
	m.flushFailures(t0.Add(2 * time.Minute))
	m.wait()
	rs = usageRecords(t, dir)
	var agg *usageledger.Record
	for i := range rs {
		if rs[i].Suppressed > 0 {
			agg = &rs[i]
		}
	}
	if agg == nil || agg.Suppressed != flood-failedPerMinute-1 || agg.Agent != "noisy" || agg.Status != 400 {
		t.Fatalf("aggregate %+v", agg)
	}
	sum, err := usageledger.Summarize(dir, t0.Add(-time.Hour), t0.Add(time.Hour), []string{usageledger.ByAgent})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range sum.Rows {
		if row.Agent == "noisy" && (row.Calls != flood || row.ErrorCalls != flood) {
			t.Fatalf("noisy totals %+v", row)
		}
	}
	// A flush with nothing ended writes nothing more, and the table is empty.
	m.flushFailures(t0.Add(3 * time.Minute))
	m.wait()
	if got := usageRecords(t, dir); len(got) != len(rs) {
		t.Fatalf("a second flush wrote %d more", len(got)-len(rs))
	}
	if len(m.fails) != 0 {
		t.Fatalf("windows kept: %d", len(m.fails))
	}
}

// A failing agent's next minute starts fresh, and the aggregate of the
// minute before is written when its first failed call of the new minute comes.
func TestLLMUsageFailedWindowRollsOver(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "usage")
	m := newUsageMeter(UsageConfig{Dir: dir}, slogDiscard())
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for i := 0; i < failedPerMinute+4; i++ {
		m.record(usageledger.Record{At: t0, Agent: "a", Status: 502})
	}
	for i := 0; i < failedPerMinute; i++ {
		m.record(usageledger.Record{At: t0.Add(61 * time.Second), Agent: "a", Status: 502})
	}
	m.wait()
	rs := usageRecords(t, dir)
	var sup int64
	for _, r := range rs {
		sup += r.Suppressed
	}
	if len(rs) != 2*failedPerMinute+1 || sup != 3 {
		t.Fatalf("%d records, %d suppressed", len(rs), sup)
	}
}
