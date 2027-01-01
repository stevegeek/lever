package broker

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
)

const revokedBody = `{"type":"error","error":{"type":"permission_error","message":"OAuth token has been revoked."}}`

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCredWatch(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	msg := func(m string) string {
		return `{"type":"error","error":{"type":"permission_error","message":"` + m + `"}}`
	}
	type call struct {
		cred       string
		status     int
		body       string
		sent, back int // seconds since t0
	}
	for _, c := range []struct {
		name  string
		calls []call
		want  *ModelRefusal
	}{
		{"nothing seen", nil, nil},
		{"a 401", []call{{"a", 401, "", 0, 1}}, &ModelRefusal{Status: 401, Since: at(1), Last: at(1), Calls: 1}},
		{"revoked, right after a call that worked", []call{{"a", 200, "", 0, 1}, {"a", 403, revokedBody, 2, 3}},
			&ModelRefusal{Status: 403, Revoked: true, Since: at(3), Last: at(3), Calls: 1}},
		{"not allowed for the organization", []call{{"a", 403, msg("OAuth authentication is currently not allowed for this organization."), 0, 1}},
			&ModelRefusal{Status: 403, Since: at(1), Last: at(1), Calls: 1}},
		{"a 403 about a model", []call{{"a", 403, msg("no access to model oauth token has been revoked"), 0, 1}}, nil},
		{"a 403 that is no JSON", []call{{"a", 403, "<html>revoked</html>", 0, 1}}, nil},
		{"counts, and other errors change nothing", []call{{"a", 401, "", 0, 1}, {"a", 529, "", 2, 3}, {"a", 400, "", 4, 5}, {"a", 401, "", 6, 7}},
			&ModelRefusal{Status: 401, Since: at(1), Last: at(7), Calls: 2}},
		{"works again", []call{{"a", 401, "", 0, 1}, {"a", 200, "", 2, 3}}, nil},
		{"a call sent before the refusal does not clear it", []call{{"a", 401, "", 1, 2}, {"a", 200, "", 0, 3}},
			&ModelRefusal{Status: 401, Since: at(2), Last: at(2), Calls: 1}},
		{"replaced and not tried", []call{{"b", 401, "", 0, 1}}, nil},
		{"another credential's success does not clear it", []call{{"a", 401, "", 0, 1}, {"b", 200, "", 2, 3}},
			&ModelRefusal{Status: 401, Since: at(1), Last: at(1), Calls: 1}},
		{"a late refusal of the old one does not hide it", []call{{"a", 401, "", 1, 2}, {"b", 401, "", 0, 3}},
			&ModelRefusal{Status: 401, Since: at(2), Last: at(2), Calls: 1}},
		{"the new one is refused too", []call{{"b", 401, "", 0, 1}, {"a", 401, "", 2, 3}},
			&ModelRefusal{Status: 401, Since: at(3), Last: at(3), Calls: 1}},
	} {
		var w credWatch
		for _, k := range c.calls {
			w.observe(k.cred, at(k.sent), answer(k.status, k.body), at(k.back))
		}
		got := w.current("a")
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// A refused call reaches the agent whole, the first one is audited, health is
// not OK, and a new token in the file clears it.
func TestHealthSaysTheCredentialIsRefused(t *testing.T) {
	long := strings.Repeat("x", 2*maxRefusalBody)
	good := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if good {
			io.WriteString(w, `{}`)
			return
		}
		var out io.Writer = w
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			z := gzip.NewWriter(w)
			defer z.Close()
			out = z
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(out, revokedBody+long)
	}))
	defer up.Close()
	b, rt, buf, _ := recycleBroker(t, "", true)
	rt.agents[testInstanceProject] = []agentrt.Agent{{Slug: "appname", Phase: "running", ContainerStatus: "Up 2 minutes"}}
	ob, _, f := oauthBroker(t, up.URL)
	b.oauthFile, b.llmUpstream = f, ob.llmUpstream
	send := func(path string) *httptest.ResponseRecorder {
		req := newMTLSRequest(t, b, "worker", http.MethodPost, path, strings.NewReader(`{"model":"x"}`))
		req.Header.Set("Authorization", "Bearer "+mintLLM(t, b.keys.Private, "worker", b.MinEpoch()))
		req.Header.Set("Accept-Encoding", "gzip, br")
		rec := httptest.NewRecorder()
		b.JailHandler().ServeHTTP(rec, req)
		return rec
	}
	send("/llm/v1/messages/count_tokens")
	if h := healthOf(t, b); !h.OK || h.ModelRefused != nil {
		t.Fatalf("a refused token count is not a model call: %+v", h)
	}
	for range 2 {
		if rec := send("/llm/v1/messages"); rec.Code != http.StatusForbidden || rec.Body.String() != revokedBody+long {
			t.Fatalf("the agent got %d and %d bytes", rec.Code, rec.Body.Len())
		}
	}
	h := healthOf(t, b)
	if h.OK || h.Manager != "running" || h.ModelRefused == nil || !h.ModelRefused.Revoked || h.ModelRefused.Calls != 2 {
		t.Fatalf("%+v %+v", h, h.ModelRefused)
	}
	if n := strings.Count(buf.String(), "refuses the instance's credential"); n != 1 {
		t.Fatalf("audited %d times: %s", n, buf)
	}
	if strings.Contains(buf.String(), "sk-ant") {
		t.Fatal("the log holds the token")
	}
	if err := os.WriteFile(f, []byte("sk-ant-oat01-NEW"), 0o600); err != nil {
		t.Fatal(err)
	}
	if h := healthOf(t, b); !h.OK {
		t.Fatalf("a new token is still refused: %+v", h)
	}
	good = true
	send("/llm/v1/messages")
	if h := healthOf(t, b); !h.OK {
		t.Fatalf("%+v", h)
	}
}
