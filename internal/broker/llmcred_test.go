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

	"github.com/stevegeek/lever/internal/agentrt"
)

const revokedBody = `{"type":"error","error":{"type":"permission_error","message":"OAuth token has been revoked."}}`

func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCredWatch(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	other := `{"error":{"type":"permission_error","message":"no access to this model"}}`
	type call struct {
		cred   string
		status int
		body   string
		after  time.Duration // since t0
	}
	for _, c := range []struct {
		name  string
		calls []call
		want  *ModelRefusal
	}{
		{"nothing seen", nil, nil},
		{"a 401", []call{{"a", 401, "", 0}}, &ModelRefusal{Status: 401, Since: t0, Last: t0, Calls: 1}},
		{"a 401 right after a call that worked", []call{{"a", 200, "", 0}, {"a", 401, "", time.Second}},
			&ModelRefusal{Status: 401, Since: t0.Add(time.Second), Last: t0.Add(time.Second), Calls: 1}},
		{"revoked, right after a call that worked", []call{{"a", 200, "", 0}, {"a", 403, revokedBody, time.Second}},
			&ModelRefusal{Status: 403, Revoked: true, Since: t0.Add(time.Second), Last: t0.Add(time.Second), Calls: 1}},
		{"another 403 right after a call that worked", []call{{"a", 200, "", 0}, {"a", 403, other, time.Second}}, nil},
		{"another 403 with no call that worked lately", []call{{"a", 200, "", 0}, {"a", 403, other, credOKFor}},
			&ModelRefusal{Status: 403, Since: t0.Add(credOKFor), Last: t0.Add(credOKFor), Calls: 1}},
		{"counts, and other errors change nothing", []call{{"a", 401, "", 0}, {"a", 529, "", 1}, {"a", 400, "", 2}, {"a", 401, "", time.Minute}},
			&ModelRefusal{Status: 401, Since: t0, Last: t0.Add(time.Minute), Calls: 2}},
		{"works again", []call{{"a", 401, "", 0}, {"a", 200, "", 1}}, nil},
		{"replaced and not tried", []call{{"b", 401, "", 0}}, nil},
		{"a late answer to the old one does not clear the new", []call{{"a", 401, "", 0}, {"b", 200, "", 1}}, &ModelRefusal{Status: 401, Since: t0, Last: t0, Calls: 1}},
	} {
		var w credWatch
		for _, k := range c.calls {
			w.observe(k.cred, answer(k.status, k.body), t0.Add(k.after))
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
