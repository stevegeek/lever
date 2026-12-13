package hubimport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"
)

const (
	contactUID = "u-contact"
	agentW1    = "id-w1"
	agentW2    = "id-w2"
	agentMgr   = "id-mgr"
)

var t0 = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

type viewAudit struct {
	mu    sync.Mutex
	lines []AuditLine
}

func (a *viewAudit) add(l AuditLine) { a.mu.Lock(); a.lines = append(a.lines, l); a.mu.Unlock() }

func (a *viewAudit) last() AuditLine {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.lines) == 0 {
		return AuditLine{}
	}
	return a.lines[len(a.lines)-1]
}

func (a *viewAudit) all() []AuditLine { a.mu.Lock(); defer a.mu.Unlock(); return slices.Clone(a.lines) }

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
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
	who := hubWhoAmI(Hub{Target: mustURL(t, srv.URL)})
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
