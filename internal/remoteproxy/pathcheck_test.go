package remoteproxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// unsafePathSpellings could resolve to another route than the prefix checks
// see; the first ones escape a contact's allowed static prefix.
var unsafePathSpellings = []string{
	"/assets/../lever/api/chat",
	"/assets/%2e%2e/lever/api/chat",
	"/assets/%2E%2E/lever/api/chat",
	"/assets/.%2e/lever/api/chat",
	"/assets/..%2flever/api/chat",
	"/assets/..%2Flever/api/chat",
	"/assets%2f..%2flever/api/chat",
	`/assets/..\lever`,
	"/assets/..%5clever",
	"/assets/..%5Clever",
	"/shoelace/../api/v1/agents",
	"/assets/./app.js",
	"/assets/.",
	"/assets/..",
	"//lever/api",
	"/assets//app.js",
	"//api/v1/auth/tokens",
	"/api/v1/auth/./cli",
	"/api%2fv1/auth/tokens",
	"/assets/app.js%00",
	"/chat/dm/x/../../api/v1/agents",
}

func TestUnsafePathRefusedForEveryTier(t *testing.T) {
	h := newTestHandler(chatConfig(t, nil))
	for _, login := range []string{"c@x", chatOp} {
		for _, p := range unsafePathSpellings {
			for _, m := range []string{http.MethodGet, http.MethodPost} {
				rw := chatDo(h, login, m, p)
				if rw.Code != http.StatusBadRequest {
					t.Errorf("%s %s %s: %d %s, want 400", login, m, p, rw.Code, rw.Body)
				}
			}
		}
	}
}

// A path unsafePath leaves alone goes on to the route table: a page route
// is answered, anything else is the table's own 404.
func TestSafePathsStillPass(t *testing.T) {
	h := newTestHandler(chatConfig(t, nil))
	for p, want := range map[string]int{
		chatPagePath:             http.StatusOK,
		"/lever/chat.js":         http.StatusOK,
		"/":                      http.StatusFound,
		"/assets/app.js":         http.StatusNotFound,
		"/assets/..app.js":       http.StatusNotFound,
		"/favicon.svg":           http.StatusNotFound,
		"/api/v1/auth/%74okens":  http.StatusNotFound,
		"/lever/api/agents/x..y": http.StatusNotFound,
		"/lever/chat.js/":        http.StatusNotFound,
	} {
		for _, login := range []string{"c@x", chatOp} {
			if rw := chatDo(h, login, http.MethodGet, p); rw.Code != want {
				t.Errorf("%s GET %s: %d %s, want %d", login, p, rw.Code, rw.Body, want)
			}
		}
	}
}

func TestUnsafePathAuditDecision(t *testing.T) {
	var lines []AuditLine
	cfg := chatConfig(t, nil)
	cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
	h := newTestHandler(cfg)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, proxyRequest(http.MethodGet, "/assets/%2e%2e/api/v1/agents", nil))
	if rw.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rw.Code)
	}
	if len(lines) != 1 || lines[0].Decision != DecisionDenyPath || lines[0].Status != http.StatusBadRequest {
		t.Fatalf("audit %+v, want one %s/400 line", lines, DecisionDenyPath)
	}
}
