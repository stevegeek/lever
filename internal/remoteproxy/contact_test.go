package remoteproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

const (
	contactUID = "u-contact"
	agentW1    = "id-w1"
	agentW2    = "id-w2"
	agentMgr   = "id-mgr"
)

type contactHub struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newContactHub(t *testing.T) *contactHub {
	h := &contactHub{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			_, _ = io.WriteString(w, `{"id":"`+contactUID+`"}`)
			return
		}
		h.mu.Lock()
		h.seen = append(h.seen, r.Method+" "+r.URL.RequestURI())
		h.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *contactHub) reached() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

// contactHandler: operator op@x and contact c@x (agents [w1]), no chat page.
func contactHandler(t *testing.T, hub *contactHub) http.Handler {
	t.Helper()
	return NewHandler(Config{Target: mustURL(t, hub.URL), Session: testSession(), ServeHost: testServeHost,
		AllowedUsers: []string{"op@x", "c@x"}, Contacts: map[string][]string{"c@x": {"w1"}},
		ContactSession: func(string) error { return nil }})
}

func contactDo(h http.Handler, login, method, target, body string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := proxyRequest(method, target, rd)
	req.Header.Set("Tailscale-User-Login", login)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	return rw
}

func dmPath(agent, user, rest string) string {
	return "/api/v1/chat/conversations/" + url.PathEscape("dm:agent:"+agent+":user:"+user) + rest
}

// A contact reaches the hub only for its static web assets.
func TestContactFenceAllowsOnlyStaticAssets(t *testing.T) {
	hub := newContactHub(t)
	h := contactHandler(t, hub)
	for _, p := range []string{"/assets/app.js", "/shoelace/assets/icons/x.svg", "/favicon.svg", "/manifest.webmanifest"} {
		for _, m := range []string{"GET", "HEAD"} {
			if rw := contactDo(h, "c@x", m, p, ""); rw.Code != http.StatusOK {
				t.Errorf("%s %s: %d, want forwarded", m, p, rw.Code)
			}
		}
	}
	if got := len(hub.reached()); got != 8 {
		t.Fatalf("hub saw %v", hub.reached())
	}
}

// Everything else a contact sends to the hub is refused before the hub sees
// it: its chats are the broker's.
func TestContactFenceRefuses(t *testing.T) {
	hub := newContactHub(t)
	h := contactHandler(t, hub)
	for _, c := range []struct{ method, path, body string }{
		{"GET", dmPath(agentW1, contactUID, "/messages"), ""},
		{"POST", dmPath(agentW1, contactUID, "/messages"), `{"content":"hi"}`},
		{"GET", "/api/v1/chat/dms", ""},
		{"GET", "/api/v1/auth/me", ""},
		{"GET", "/api/v1/agents", ""},
		{"GET", "/events?sub=user." + contactUID + ".notification", ""},
		{"POST", "/api/v1/agents/" + agentW1 + "/message", `{"message":"x"}`},
		{"POST", "/assets/app.js", ""},
		{"GET", "/chat/dm/" + url.PathEscape("dm:agent:"+agentW1+":user:"+contactUID), ""},
		{"POST", "/auth/logout", ""},
	} {
		if rw := contactDo(h, "c@x", c.method, c.path, c.body); rw.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", c.method, c.path, rw.Code)
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was reached: %v", got)
	}
}

// With the chat page on, a contact's page navigation goes to it, with
// nothing of the request in Location.
func TestContactNavigationGoesToTheChatPage(t *testing.T) {
	hub := newPageHub(t)
	h := NewHandler(chatConfig(t, hub))
	for _, p := range []string{"/agents", "/chat/dm/x?y=https://evil.test", "/settings"} {
		rw := chatDo(h, "c@x", "GET", p)
		if rw.Code != http.StatusFound || rw.Header().Get("Location") != chatPagePath {
			t.Errorf("GET %s: %d %q", p, rw.Code, rw.Header().Get("Location"))
		}
	}
	for _, p := range []string{"/api/v1/auth/me", "/auth/me", "/events?sub=x"} {
		if rw := chatDo(h, "c@x", "GET", p); rw.Code != http.StatusForbidden {
			t.Errorf("GET %s: %d, want 403", p, rw.Code)
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was reached: %v", got)
	}
}

func TestContactFenceLeavesOperatorsAlone(t *testing.T) {
	hub := newContactHub(t)
	h := contactHandler(t, hub)
	if rw := contactDo(h, "op@x", "GET", "/api/v1/agents/"+agentW2+"/pty", ""); rw.Code != 200 {
		t.Fatalf("operator request: %d", rw.Code)
	}
}

type rotatingSession struct {
	mu          sync.Mutex
	invalidated bool
}

func (s *rotatingSession) Cookie(context.Context, string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return "new", nil
	}
	return "old", nil
}

func (s *rotatingSession) Invalidate(string, string) {
	s.mu.Lock()
	s.invalidated = true
	s.mu.Unlock()
}

// TestHubWhoAmIRedirectIsAnUnknownSession: a redirect to the hub's login page
// reads as errSessionUnknown, like a 401, and is not followed.
func TestHubWhoAmIRedirectIsAnUnknownSession(t *testing.T) {
	followed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			followed = true
			_, _ = io.WriteString(w, `{"id":"u-login"}`)
		case "/api/v1/auth/me":
			if c, _ := r.Cookie(sessionCookieName); c != nil && c.Value == "ok" {
				_, _ = io.WriteString(w, `{"id":"u-1"}`)
				return
			}
			if c, _ := r.Cookie(sessionCookieName); c != nil && c.Value == "401" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	who := hubWhoAmI(Config{Target: mustURL(t, srv.URL)})
	for _, c := range []string{"401", "302"} {
		if _, err := who(context.Background(), c); !errors.Is(err, errSessionUnknown) {
			t.Fatalf("%s: %v, want errSessionUnknown", c, err)
		}
	}
	if followed {
		t.Fatal("the redirect was followed")
	}
	if id, err := who(context.Background(), "ok"); err != nil || id != "u-1" {
		t.Fatalf("ok: %q %v", id, err)
	}
}
