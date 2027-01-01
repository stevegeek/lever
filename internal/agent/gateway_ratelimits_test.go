package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/cap/ca"
)

// rateUpstream is a fake broker that answers every request with the headers
// of h and the body "ok".
func rateUpstream(t *testing.T, h map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for k, v := range h {
			w.Header().Set(k, v)
		}
		w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rateProxy is the gateway's proxy without TLS: the same ModifyResponse in
// front of upstream.
func rateProxy(t *testing.T, upstream, path string) *httptest.Server {
	t.Helper()
	u, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	p := httputil.NewSingleHostReverseProxy(u)
	p.ModifyResponse = recordRateLimits(path, func() time.Time { return statusNow })
	front := httptest.NewServer(p)
	t.Cleanup(front.Close)
	return front
}

func getBody(t *testing.T, u string) (string, http.Header) {
	t.Helper()
	resp, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), resp.Header
}

func TestGatewayRecordsRateLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rl.json")
	up := rateUpstream(t, map[string]string{
		hdrFiveHourUtil:  "0.18",
		hdrFiveHourReset: "1800003600",
		hdrSevenDayUtil:  "0.63",
		hdrSevenDayReset: "1800500000",
		// Not recorded: another rate-limit header and an unrelated one.
		"Anthropic-Ratelimit-Unified-Status": "allowed",
		"X-Other":                            "x",
	})
	front := rateProxy(t, up.URL, path)

	body, h := getBody(t, front.URL+"/llm/v1/messages")
	if body != "ok" || h.Get(hdrFiveHourUtil) != "0.18" || h.Get("X-Other") != "x" {
		t.Fatalf("response changed: body %q, headers %v", body, h)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"at":1800000000,"five_hour":{"utilization":"0.18","reset":"1800003600"},"seven_day":{"utilization":"0.63","reset":"1800500000"}}`
	if string(b) != want {
		t.Fatalf("file =\n%s\nwant\n%s", b, want)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	// No temporary file is left beside it.
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 1 {
		t.Fatalf("directory holds %d entries, want only the file", len(ents))
	}
	// The status line reads what the gateway wrote.
	if got := StatusLine([]byte(`{}`), StatusLineEnv{Now: statusNow, RateLimitsPath: path}); got != "5h 18% · 7d 63%" {
		t.Fatalf("StatusLine = %q", got)
	}
}

func TestGatewayRateLimitsBoundedAndPartial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rl.json")
	front := rateProxy(t, rateUpstream(t, map[string]string{hdrFiveHourUtil: strings.Repeat("9", 10_000)}).URL, path)
	getBody(t, front.URL+"/llm/v1/messages")
	var f rateLimitsFile
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.FiveHour.Utilization) != rateHeaderMax || f.SevenDay != (rateWindow{}) || len(b) > 512 {
		t.Fatalf("file = %s, want the value cut to %d bytes and no 7d window", b, rateHeaderMax)
	}
}

func TestGatewayRateLimitsNotRecorded(t *testing.T) {
	headers := map[string]string{hdrFiveHourUtil: "0.5"}
	for _, c := range []struct {
		label, path string
		h           map[string]string
	}{
		{"not an /llm path", "/mcp/db/", headers},
		{"/llm without a slash", "/llmx/v1", headers},
		{"no rate-limit headers", "/llm/v1/messages", map[string]string{"X-Other": "x"}},
	} {
		t.Run(c.label, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rl.json")
			front := rateProxy(t, rateUpstream(t, c.h).URL, path)
			if body, _ := getBody(t, front.URL+c.path); body != "ok" {
				t.Fatalf("body = %q", body)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("file written (%v), want none", err)
			}
		})
	}
}

// A write that fails (the directory is gone) never fails the call.
func TestGatewayRateLimitsUnwritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing-dir", "rl.json")
	front := rateProxy(t, rateUpstream(t, map[string]string{hdrFiveHourUtil: "0.5"}).URL, path)
	resp, err := http.Get(front.URL + "/llm/v1/messages")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("status %d body %q, want 200 ok", resp.StatusCode, b)
	}
}

// A directory planted at the path: the write fails silently and the call
// still succeeds.
func TestGatewayRateLimitsDirectoryPlanted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rl.json")
	if err := os.MkdirAll(filepath.Join(path, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	front := rateProxy(t, rateUpstream(t, map[string]string{hdrFiveHourUtil: "0.5"}).URL, path)
	resp, err := http.Get(front.URL + "/llm/v1/messages")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "ok" {
		t.Fatalf("status %d body %q, want 200 ok", resp.StatusCode, b)
	}
	if fi, err := os.Stat(filepath.Join(path, "inside")); err != nil || !fi.IsDir() {
		t.Fatalf("the planted directory was changed (%v)", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".rl.json.*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// A temporary file a gateway that died mid-write left is removed by the next
// write; another file in the directory stays.
func TestGatewayRateLimitsRemovesStaleTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rl.json")
	stale := filepath.Join(dir, ".rl.json.123456")
	other := filepath.Join(dir, "rl.json.keep")
	for _, p := range []string{stale, other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	front := rateProxy(t, rateUpstream(t, map[string]string{hdrFiveHourUtil: "0.5"}).URL, path)
	getBody(t, front.URL+"/llm/v1/messages")
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale temporary file still there (%v)", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("another file was removed: %v", err)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("no record written (%v)", err)
	}
}

// A symbolic link planted at the path is replaced, never written through.
func TestGatewayRateLimitsReplacesLink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rl.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	front := rateProxy(t, rateUpstream(t, map[string]string{hdrFiveHourUtil: "0.5"}).URL, path)
	getBody(t, front.URL+"/llm/v1/messages")
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("link target = %q, want it untouched", b)
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("path is not a regular file after the write (%v)", err)
	}
}

func TestGatewayProxyRecordsOnlyWithAPath(t *testing.T) {
	caInst, err := ca.Generate()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeLeaf(t, dir, caInst, time.Now())
	for _, c := range []struct {
		path string
		want bool
	}{{"", false}, {filepath.Join(dir, "rl.json"), true}} {
		p, err := newGatewayProxy("https://broker.example", caInst.CertPEM(), dir, c.path)
		if err != nil {
			t.Fatal(err)
		}
		if (p.ModifyResponse != nil) != c.want {
			t.Fatalf("path %q: ModifyResponse set = %v, want %v", c.path, p.ModifyResponse != nil, c.want)
		}
	}
}
