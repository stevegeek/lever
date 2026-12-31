package remoteproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// heldChat is a fakeChat whose posts and history reads wait for hold.
type heldChat struct {
	*fakeChat
	in   chan struct{} // one value as each call starts
	hold chan struct{}
}

func (h heldChat) wait(ctx context.Context) error {
	h.in <- struct{}{}
	select {
	case <-h.hold:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h heldChat) Send(ctx context.Context, login, room string, p ChatPost) (ChatSent, bool, error) {
	if err := h.wait(ctx); err != nil {
		return ChatSent{}, false, err
	}
	return h.fakeChat.Send(ctx, login, room, p)
}

func (h heldChat) History(ctx context.Context, login, room string, before uint64, limit int) (ChatPage, error) {
	if err := h.wait(ctx); err != nil {
		return ChatPage{}, err
	}
	return h.fakeChat.History(ctx, login, room, before, limit)
}

// stalled sends a request whose body never comes whole and returns the
// answer's status, and whether the server then closed the connection.
func stalled(t *testing.T, addr, path string, hdr map[string]string) (status int, closed bool) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: 60\r\n", path, testServeHost)
	for k, v := range hdr {
		fmt.Fprintf(c, "%s: %s\r\n", k, v)
	}
	fmt.Fprint(c, "\r\n{\"text\":")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("%s: no answer: %v", path, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	_, err = br.ReadByte()
	return resp.StatusCode, err == io.EOF
}

// A body that stalls is cut off, whoever answers: the JSON routes, a
// refusal before any route, and the dictation clip's own deadline.
func TestStalledBodyIsCutOff(t *testing.T) {
	cfg, _ := voiceCfg(t, nil)
	cfg.Chat = newFakeChat()
	h := newTestHandler(cfg)
	g := h.(*gate)
	g.bodyWait, g.voice.deadline = 100*time.Millisecond, 100*time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()
	page := func(login, ct string) map[string]string {
		return map[string]string{"Tailscale-User-Login": login, "Origin": "https://" + testServeHost, "Content-Type": ct, voiceHeader: "1"}
	}
	for name, tc := range map[string]struct {
		path   string
		hdr    map[string]string
		status int
	}{
		"a post":         {roomPath(roomCore, "messages"), page(chatOp, "application/json"), http.StatusRequestTimeout},
		"a read mark":    {roomPath(roomCore, "read"), page(chatOp, "application/json"), http.StatusRequestTimeout},
		"no such login":  {roomPath(roomCore, "messages"), page("nobody@x", "application/json"), http.StatusForbidden},
		"another type":   {roomPath(roomCore, "messages"), page(chatOp, "text/plain"), http.StatusUnsupportedMediaType},
		"dictation clip": {voicePath, page(chatOp, "audio/wav"), http.StatusRequestTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			if status, closed := stalled(t, srv.Listener.Addr().String(), tc.path, tc.hdr); status != tc.status || !closed {
				t.Fatalf("status %d, closed %v; want %d and a closed connection", status, closed, tc.status)
			}
		})
	}
	g.writes.mu.Lock()
	defer g.writes.mu.Unlock()
	if len(g.writes.n) != 0 {
		t.Fatalf("places still held: %v", g.writes.n)
	}
}

// The body's deadline is not the work's: a slow post outlives it.
func TestSlowPostOutlivesTheBodyDeadline(t *testing.T) {
	hc := heldChat{newFakeChat(), make(chan struct{}, 1), make(chan struct{})}
	cfg := chatAPIConfig(t, nil, hc.fakeChat)
	cfg.Chat = hc
	h := newTestHandler(cfg)
	h.(*gate).bodyWait = 100 * time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("POST", srv.URL+roomPath(roomCore, "messages"), strings.NewReader(`{"text":"hi","key":"k1"}`))
	req.Host = testServeHost
	for k, v := range map[string]string{"Tailscale-User-Login": chatOp, "Origin": "https://" + testServeHost, "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	time.AfterFunc(400*time.Millisecond, func() { close(hc.hold) })
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

// One login's requests under way are bounded, writes and chat reads apart;
// another login's are not touched, and an ended request gives its place back.
func TestRequestsInFlightPerLogin(t *testing.T) {
	for name, tc := range map[string]struct {
		max int
		do  func(h http.Handler, login string) *httptest.ResponseRecorder
	}{
		"writes": {writesAtOnce, func(h http.Handler, login string) *httptest.ResponseRecorder {
			return chatPost(h, login, roomPath(roomCore, "messages"), `{"text":"hi","key":"k1"}`)
		}},
		"reads": {chatReadsAtOnce, func(h http.Handler, login string) *httptest.ResponseRecorder {
			return chatDo(h, login, "GET", roomPath(roomCore, "messages"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			hc := heldChat{newFakeChat(), make(chan struct{}), make(chan struct{})}
			cfg := chatAPIConfig(t, nil, hc.fakeChat)
			cfg.Chat = hc
			h := newTestHandler(cfg)
			codes := make(chan int, tc.max+1)
			for range tc.max {
				go func() { codes <- tc.do(h, chatOp).Code }()
				<-hc.in
			}
			rw := tc.do(h, chatOp)
			if rw.Code != http.StatusTooManyRequests || errorWord(rw) != "rate" || rw.Header().Get("Retry-After") == "" {
				t.Fatalf("one over the cap: %d %s", rw.Code, rw.Body)
			}
			go func() { codes <- tc.do(h, "c@x").Code }()
			<-hc.in // the other login reached the backend
			close(hc.hold)
			for range tc.max + 1 {
				if c := <-codes; c >= 300 {
					t.Fatalf("a request within the cap: %d", c)
				}
			}
			go func() { <-hc.in }()
			if rw := tc.do(h, chatOp); rw.Code >= 300 {
				t.Fatalf("after they ended: %d %s", rw.Code, rw.Body)
			}
		})
	}
}

// The rate counts a login's room lists and histories together, in a sliding
// minute.
func TestChatReadRate(t *testing.T) {
	h := newTestHandler(chatAPIConfig(t, nil, newFakeChat()))
	now := time.Unix(1000, 0)
	h.(*gate).chatReadRate.now = func() time.Time { return now }
	read := func(login string, i int) int {
		p := "/lever/api/rooms"
		if i%2 == 0 {
			p = roomPath(roomCore, "messages")
		}
		return chatDo(h, login, "GET", p).Code
	}
	for i := range chatReadsMinute {
		if c := read(chatOp, i); c != http.StatusOK {
			t.Fatalf("read %d: %d", i, c)
		}
	}
	for i := range 2 {
		if c := read(chatOp, i); c != http.StatusTooManyRequests {
			t.Fatalf("over the rate: %d", c)
		}
	}
	if c := read("c@x", 0); c != http.StatusOK {
		t.Fatalf("another login: %d", c)
	}
	now = now.Add(time.Minute)
	if c := read(chatOp, 0); c != http.StatusOK {
		t.Fatalf("a minute later: %d", c)
	}
}

// The page's own reads fit: 15 tabs, each reading its room and the list as
// often as chat.js ever does.
func TestChatReadRateFitsThePage(t *testing.T) {
	js, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`const REFRESH_GAP_MS = (\d+);`).FindSubmatch(js)
	if m == nil {
		t.Fatal("chat.js has no REFRESH_GAP_MS")
	}
	gap, _ := strconv.Atoi(string(m[1]))
	if need := 15 * 3 * 60000 / gap; need > chatReadsMinute {
		t.Fatalf("15 busy tabs read %d times a minute; the cap is %d", need, chatReadsMinute)
	}
}

// Every answer carries the hardening headers: each route, each refusal
// before the routes, and an open events stream.
func TestEveryAnswerIsHardened(t *testing.T) {
	check := func(name string, h http.Header) {
		t.Helper()
		for k, want := range map[string]string{"Cross-Origin-Resource-Policy": "same-origin", "X-Content-Type-Options": "nosniff",
			"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer"} {
			if want == "DENY" && name == "GET "+ownTerminalPrefix+"{agent}" {
				want = "SAMEORIGIN" // the terminal beside a chat
			}
			if got := h.Values(k); !slices.Equal(got, []string{want}) {
				t.Errorf("%s: %s = %q, want %q", name, k, got, want)
			}
		}
		if h.Get("Content-Security-Policy") == "" || h.Get("Cache-Control") == "" {
			t.Errorf("%s: no CSP or no Cache-Control: %v", name, h)
		}
	}
	cfg := chatAPIConfig(t, nil, newFakeChat())
	g := newTestHandler(cfg).(*gate)
	for _, row := range g.routes.rows {
		req := writeRequest(row, chatOp)
		ctx, cancel := context.WithTimeout(req.Context(), 50*time.Millisecond)
		rw := httptest.NewRecorder()
		g.ServeHTTP(rw, req.WithContext(ctx))
		cancel()
		check(row.method+" "+row.pattern, rw.Header())
	}
	for name, mut := range map[string]func(r *http.Request){
		"path":   func(r *http.Request) { r.URL.Path = "/lever/../x" },
		"host":   func(r *http.Request) { r.Host = "evil.test" },
		"origin": func(r *http.Request) { r.Header.Set("Origin", "https://evil.test") },
		"user":   func(r *http.Request) { r.Header.Set("Tailscale-User-Login", "nobody@x") },
	} {
		req := proxyRequest("GET", chatPagePath, nil)
		req.Header.Set("Tailscale-User-Login", chatOp)
		mut(req)
		rw := httptest.NewRecorder()
		g.ServeHTTP(rw, req)
		if rw.Code < 400 || rw.Header().Get("Content-Security-Policy") != inertCSP || rw.Header().Get("Cache-Control") != "no-store" ||
			rw.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("deny %s: %d %v", name, rw.Code, rw.Header())
		}
		check("deny "+name, rw.Header())
	}
}

// Every script the pages load or import is named by its page's policy, and
// the policy names nothing else; the worker's file likewise.
func TestScriptSourcesAreThePagesScripts(t *testing.T) {
	srcRE := regexp.MustCompile(`<script[^>]* src="([^"]+)"`)
	importRE := regexp.MustCompile(`(?m)(?:^|\s)(?:import|export)\s[^;'"]*?from\s*['"]([^'"]+)['"]|import\(\s*['"]([^'"]+)['"]|^import\s*['"]([^'"]+)['"]`)
	for doc, tc := range map[string]struct {
		csp    string
		dir    string
		assets map[string]pageAsset
	}{
		"chatui/chat.html":          {chatCSPFor("mac.ts.net", "", true), "/lever", chatAssets},
		"chatui/terminal.html":      {terminalCSPFor("mac.ts.net", ""), "/lever/terminal", terminalAssets},
		"chatui/embedterminal.html": {documentCSP("mac.ts.net", "", embedDocs["terminal"], "https://hub.example", true), "/lever/embed/terminal", terminalAssets},
		"chatui/embedpanel.html":    {documentCSP("mac.ts.net", "", embedDocs["panel"], "https://hub.example", false), "/lever/embed/panel", embedAssets},
	} {
		b, err := chatUI.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		var todo, want []string
		for _, m := range srcRE.FindAllSubmatch(b, -1) {
			todo = append(todo, filepath.Join(tc.dir, string(m[1]))) // relative to the document
		}
		for len(todo) > 0 {
			p := todo[0]
			todo = todo[1:]
			if slices.Contains(want, "mac.ts.net"+p) {
				continue
			}
			want = append(want, "mac.ts.net"+p)
			a, ok := tc.assets[p]
			if p == "/lever/base.js" {
				a, ok = chatAssets[p] // shared by both documents
			}
			if !ok {
				t.Fatalf("%s loads %s, which is no asset of it", doc, p)
			}
			js, err := chatUI.ReadFile(a.name)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(p, "/vendor/") {
				continue // a classic script: it imports nothing
			}
			for _, m := range importRE.FindAllSubmatch(js, -1) {
				rel := string(m[1]) + string(m[2]) + string(m[3])
				todo = append(todo, "/"+filepath.Join(filepath.Dir(p), rel)[1:])
			}
		}
		slices.Sort(want)
		_, after, _ := strings.Cut(tc.csp, "script-src ")
		got, _, _ := strings.Cut(after, ";")
		if got != strings.Join(want, " ") {
			t.Errorf("%s: script-src %s\nthe page loads %s", doc, got, strings.Join(want, " "))
		}
	}
	if csp := chatCSPFor("mac.ts.net", "", true); !strings.Contains(csp, "worker-src mac.ts.net/lever/sw.js;") {
		t.Errorf("worker-src: %s", csp)
	}
}

// The sink cuts every string field of a line, one added later included.
func TestAuditSinkBoundsEveryField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, c, err := OpenAudit(path)
	if err != nil {
		t.Fatal(err)
	}
	var line AuditLine
	v := reflect.ValueOf(&line).Elem()
	fields := 0
	for i := range v.NumField() {
		if v.Field(i).Kind() == reflect.String {
			v.Field(i).SetString(strings.Repeat("x", 64<<10))
			fields++
		}
	}
	audit(line)
	_ = c.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	n := 0
	for k, x := range got {
		if s, ok := x.(string); ok && k != "time" {
			n++
			if len(s) > maxAuditFieldLen+len("…") {
				t.Errorf("%s is %d bytes", k, len(s))
			}
		}
	}
	if n != fields {
		t.Errorf("%d string fields written of %d", n, fields)
	}
}
