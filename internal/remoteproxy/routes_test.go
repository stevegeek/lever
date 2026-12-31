package remoteproxy

import (
	"context"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// allActions is every Action. A new one must be added here and given a rule.
var allActions = []Action{ActPage, ActChat, ActLive, ActInfo, ActTerminal, ActFrame, ActLifecycle, ActRoomEdit,
	ActSpawn, ActFiles, ActVoice, ActPush, ActWake, ActAudit}

// operatorOnly are the actions of 4.1's table a contact may not take.
var operatorOnly = []Action{ActLive, ActInfo, ActTerminal, ActFrame, ActLifecycle, ActRoomEdit, ActSpawn, ActAudit}

// stageRoutes are the routes the stage's packages build on: each must be a
// row from the start, so a later package changes one line of the table.
var stageRoutes = []string{
	"GET /lever/api/rooms",
	"GET /lever/api/rooms/{room}/messages",
	"POST /lever/api/rooms/{room}/messages",
	"POST /lever/api/rooms/{room}/read",
	"POST /lever/api/rooms/{room}/files",
	"DELETE /lever/api/rooms/{room}/files/{file}",
	"GET /lever/api/rooms/{room}/messages/{message}/files/{n}",
	"GET /lever/api/rooms/{room}/messages/{message}/files/{n}/view",
	"GET /lever/view/{room}/{message}/{n}",
	"GET /lever/file/{room}/{message}/{n}",
	"GET /lever/api/events",
	"POST /lever/api/rooms",
	"POST /lever/api/rooms/{room}/members",
	"POST /lever/api/rooms/{room}/members/remove",
	"POST /lever/api/rooms/{room}/name",
	"POST /lever/api/rooms/{room}/clear",
	"DELETE /lever/api/rooms/{room}",
	"GET /lever/api/rooms/candidates",
	"GET /lever/api/rooms/instances",
	"GET /lever/api/agents",
	"GET /lever/api/templates",
	"POST /lever/api/agents",
	"GET /lever/api/agents/{agent}/info",
	"GET /lever/api/agents/{agent}/live",
	"POST /lever/api/agents/{agent}/terminal",
	"GET /lever/api/agents/{agent}/terminal/ws",
	"GET /lever/terminal/{agent}",
	"POST /lever/api/agents/{agent}/start",
	"POST /lever/api/agents/{agent}/suspend",
	"POST /lever/api/agents/{agent}/restart",
	"POST /lever/api/agents/{agent}/stop",
	"POST /lever/api/agents/{agent}/new-conversation",
	"POST /lever/api/agents/{agent}/status",
}

// bigBodyRows are the only rows whose JSON body may exceed defaultWriteBody,
// with their caps: a chat post (4.1's second exception, chatPostLimit) and
// a start, whose task may be 96 KiB (4.8, spawnBodyLimit).
var bigBodyRows = map[string]int64{
	"POST /lever/api/rooms/{room}/messages": chatPostLimit,
	"POST /lever/api/agents":                spawnBodyLimit,
}

// TestRouteTable: every row has an action, every action a rule, and every
// row that changes something is a POST or DELETE with a write rule; a GET
// with an effect is only the terminal's socket. The upload and the
// dictation clip are the only rows that take a body other than JSON.
func TestRouteTable(t *testing.T) {
	if len(actionRules) != len(allActions) {
		t.Fatalf("%d action rules for %d actions", len(actionRules), len(allActions))
	}
	for _, a := range allActions {
		r, ok := actionRules[a]
		if !ok {
			t.Errorf("action %q has no rule", a)
		}
		if r.contact == slices.Contains(operatorOnly, a) {
			t.Errorf("action %q: contact %v, want %v", a, r.contact, !slices.Contains(operatorOnly, a))
		}
		if !r.operator {
			t.Errorf("action %q is closed to operators", a)
		}
	}
	seen := map[string]bool{}
	for _, row := range routeRows() {
		key := row.method + " " + row.pattern
		if seen[key] {
			t.Errorf("%s: two rows", key)
		}
		seen[key] = true
		if row.serve == nil {
			t.Errorf("%s: no handler", key)
		}
		if _, ok := actionRules[row.act]; !ok || row.act == "" {
			t.Errorf("%s: action %q has no rule", key, row.act)
		}
		if !strings.HasPrefix(row.pattern, chatPrefix) {
			t.Errorf("%s: outside %s", key, chatPrefix)
		}
		for _, seg := range strings.Split(row.pattern, "/") {
			if name, ok := strings.CutPrefix(seg, "{"); ok && !slices.Contains([]string{"agent}", "name}", "file}", "room}", "message}", "n}", "instance}", "member}"}, name) {
				t.Errorf("%s: wildcard %s has no check", key, seg)
			}
		}
		switch row.method {
		case http.MethodGet:
			if row.rule != ruleRead && row.rule != ruleSocket {
				t.Errorf("%s: a GET with write rule %d", key, row.rule)
			}
			if row.rule == ruleSocket && key != "GET /lever/api/agents/{agent}/terminal/ws" {
				t.Errorf("%s: a socket rule on a route that is not the terminal's", key)
			}
		case http.MethodPost, http.MethodDelete:
			if row.rule == ruleRead || row.rule == ruleSocket {
				t.Errorf("%s: a write with no write rule", key)
			}
			if row.rule == ruleUpload && key != "POST /lever/api/rooms/{room}/files" {
				t.Errorf("%s: the upload rule on a route that is not the upload", key)
			}
			if row.rule == ruleAudio && key != "POST "+voicePath {
				t.Errorf("%s: the audio rule on a route that is not dictation", key)
			}
		default:
			t.Errorf("%s: method %s", key, row.method)
		}
		if want, ok := bigBodyRows[key]; ok {
			if row.maxBody != want {
				t.Errorf("%s: body cap %d, want %d", key, row.maxBody, want)
			}
		} else if row.maxBody != 0 {
			t.Errorf("%s: body cap %d; only a chat post and a start may exceed %d", key, row.maxBody, defaultWriteBody)
		}
		// A contact's listed-agent action is decided on the path's agent.
		if actionRules[row.act].listedAgent && !strings.Contains(row.pattern, "/{agent}") {
			t.Errorf("%s: action %q is decided per agent, the row names none", key, row.act)
		}
	}
	for _, r := range stageRoutes {
		if !seen[r] {
			t.Errorf("%s: no row", r)
		}
	}
}

// openGate is a handler whose every row is reachable: each feature switch
// reads on. Only refusals are asked of it, so no handler behind a switch
// runs.
func openGate(t *testing.T, cfg Config) *gate {
	t.Helper()
	g := newTestHandler(cfg).(*gate)
	for i := range g.routes.rows {
		g.routes.rows[i].on = nil
	}
	return g
}

// rowPath is a concrete path for a row's pattern.
func rowPath(pattern string) string {
	return strings.NewReplacer("{agent}", "w1", "{name}", "w1", "{file}", "0123456789abcdef0123456789abcdef", "{room}", "room-x", "{message}", testMessage, "{n}", "0",
		"{instance}", "22222222-2222-4222-8222-222222222222", "{member}", "w1").Replace(pattern)
}

// writeRequest is a well-formed same-origin request for row by login.
func writeRequest(row route, login string) *http.Request {
	req := proxyRequest(row.method, rowPath(row.pattern), nil)
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	req.Header.Set("Origin", "https://"+testServeHost)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
	defer cancel()
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req.WithContext(ctx))
	return rw
}

// TestEveryWriteRouteChecksItsWrite: each row that changes something
// refuses a request with no Origin, another Origin, and a cross-site
// Sec-Fetch-Site; a JSON row refuses another body type and a body over its
// cap. Each refusal comes before the handler.
func TestEveryWriteRouteChecksItsWrite(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.Audit = lines.add
	g := openGate(t, cfg)
	for _, row := range g.routes.rows {
		if row.rule == ruleRead {
			continue
		}
		key := row.method + " " + row.pattern
		noOrigin := writeRequest(row, chatOp)
		noOrigin.Header.Del("Origin")
		if rw := serve(g, noOrigin); rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyWrite {
			t.Errorf("%s with no Origin: %d %s", key, rw.Code, lines.last().Decision)
		}
		// admit refuses these before the table; checkWrite must refuse them
		// too on its own, so each is asked of it directly.
		for _, hdr := range [][2]string{{"Origin", "https://evil.test"}, {"Sec-Fetch-Site", "cross-site"}, {"Origin", "null"}, {"Origin", "+two"}} {
			req := writeRequest(row, chatOp)
			if hdr[1] == "+two" {
				req.Header.Add(hdr[0], "https://"+testServeHost)
			} else {
				req.Header.Set(hdr[0], hdr[1])
			}
			if rw := serve(g, req); rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyOrigin {
				t.Errorf("%s with %s %s: %d %s, want 403 deny-origin", key, hdr[0], hdr[1], rw.Code, lines.last().Decision)
			}
			r := row
			if status, word := checkWrite(httptest.NewRecorder(), req, &r, testServeHost); status != http.StatusForbidden || word != "origin" {
				t.Errorf("checkWrite %s with %s %s: %d %q, want 403 origin", key, hdr[0], hdr[1], status, word)
			}
		}
		sameSite := writeRequest(row, chatOp)
		sameSite.Header.Set("Sec-Fetch-Site", "same-site")
		r := row
		if status, word := checkWrite(httptest.NewRecorder(), sameSite, &r, testServeHost); status != http.StatusForbidden || word != "origin" {
			t.Errorf("checkWrite %s same-site: %d %q", key, status, word)
		}
		if row.rule != ruleJSON {
			continue
		}
		form := writeRequest(row, chatOp)
		form.Body = http.NoBody
		form.ContentLength = 3
		form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if rw := serve(g, form); rw.Code != http.StatusUnsupportedMediaType || lines.last().Decision != DecisionDenyWrite {
			t.Errorf("%s with a form body: %d %s", key, rw.Code, lines.last().Decision)
		}
		limit := int64(defaultWriteBody)
		if row.maxBody > 0 {
			limit = row.maxBody
		}
		big := writeRequest(row, chatOp)
		big.Body = http.NoBody
		big.ContentLength = limit + 1
		big.Header.Set("Content-Type", "application/json")
		if rw := serve(g, big); rw.Code != http.StatusRequestEntityTooLarge || lines.last().Decision != DecisionDenyWrite {
			t.Errorf("%s with %d bytes: %d %s", key, limit+1, rw.Code, lines.last().Decision)
		}
	}
}

// A JSON body sent without its length is still capped while it is read.
func TestJSONBodyCappedWhileRead(t *testing.T) {
	row := route{method: "POST", pattern: "/lever/api/rooms", rule: ruleJSON}
	req := writeRequest(row, chatOp)
	req.Body = http.NoBody
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Content-Type", "application/json")
	req.Body = readCloser{strings.NewReader(strings.Repeat("x", defaultWriteBody+10))}
	rw := httptest.NewRecorder()
	if status, word := checkWrite(rw, req, &row, testServeHost); status != 0 {
		t.Fatalf("%d %s", status, word)
	}
	buf := make([]byte, defaultWriteBody+10)
	n, err := readFull(req.Body, buf)
	if err == nil || n > defaultWriteBody {
		t.Fatalf("read %d bytes, err %v; want the cap", n, err)
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

func readFull(r interface{ Read([]byte) (int, error) }, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// TestEmptyAllowedUsersRefusesEveryRoute: with no allowed user every row,
// "/" and any other path is refused before any route is looked at, whatever
// the identity header says. There is no unnamed operator.
func TestEmptyAllowedUsersRefusesEveryRoute(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.AllowedUsers = nil
	cfg.Audit = lines.add
	g := openGate(t, cfg)
	paths := []route{{method: "GET", pattern: "/"}, {method: "GET", pattern: "/api/v1/agents"}}
	for _, row := range append(paths, g.routes.rows...) {
		for _, login := range []string{"", chatOp, "c@x", "lever-operator@lever.local"} {
			rw := serve(g, writeRequest(row, login))
			if rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyUser {
				t.Errorf("%s %s as %q: %d %s, want 403 deny-user", row.method, row.pattern, login, rw.Code, lines.last().Decision)
			}
		}
	}
}

// A login removed from lever.yaml is not in the list the restarted proxy
// holds: refused on every row, as a login never listed is.
func TestRemovedLoginRefusedEveryRoute(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.AllowedUsers = []string{chatOp}
	cfg.Audit = lines.add
	g := openGate(t, cfg)
	for _, row := range g.routes.rows {
		if rw := serve(g, writeRequest(row, "c@x")); rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyUser {
			t.Errorf("%s %s by a removed login: %d %s", row.method, row.pattern, rw.Code, lines.last().Decision)
		}
	}
}

// TestContactRefusedOperatorRoutes: a contact gets 403 on every row of an
// operator-only action, before its handler and before its write checks.
func TestContactRefusedOperatorRoutes(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.Audit = lines.add
	g := openGate(t, cfg)
	n := 0
	for _, row := range g.routes.rows {
		if !slices.Contains(operatorOnly, row.act) {
			continue
		}
		n++
		for _, req := range []*http.Request{writeRequest(row, "c@x"), func() *http.Request {
			r := writeRequest(row, "c@x")
			r.Header.Del("Origin")
			return r
		}()} {
			rw := serve(g, req)
			if rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyAction {
				t.Errorf("%s %s as a contact: %d %s, want 403 deny-action", row.method, row.pattern, rw.Code, lines.last().Decision)
			}
		}
	}
	if n < len(stageRoutes)/2 {
		t.Fatalf("only %d operator rows", n)
	}
}

// TestEveryRouteIsBuilt: with every stage 4 package in, no row is left
// without a handler (an unbuilt row would answer 501).
func TestEveryRouteIsBuilt(t *testing.T) {
	for _, row := range newRouteTable(false).rows {
		if row.serve == nil {
			t.Errorf("%s %s has no handler", row.method, row.pattern)
		}
	}
}

// TestEveryRouteAnswersWithNoHub: the proxy has no hub to reach, and every
// row answers for an operator and a contact (no 502, no hang).
func TestEveryRouteAnswersWithNoHub(t *testing.T) {
	cfg := chatConfig(t, nil)
	h := newTestHandler(cfg)
	for _, row := range newRouteTable(false).rows {
		for _, login := range []string{chatOp, "c@x"} {
			req := writeRequest(row, login)
			if row.rule == ruleJSON {
				req.Header.Set("Content-Type", "application/json")
			}
			rw := serve(h, req)
			if rw.Code == http.StatusBadGateway || rw.Code == 0 {
				t.Errorf("%s %s as %s: %d", row.method, row.pattern, login, rw.Code)
			}
		}
	}
}

func TestRouteMatch(t *testing.T) {
	tbl := newRouteTable(false)
	for _, tc := range []struct {
		method, path, want string
		allow              []string
	}{
		{"GET", "/lever/api/rooms/candidates", "GET /lever/api/rooms/candidates", nil},
		{"DELETE", "/lever/api/rooms/candidates", "", []string{"GET", "HEAD"}},
		{"POST", "/lever/api/rooms/candidates/read", "", nil},
		{"GET", "/lever/api/rooms/instances", "GET /lever/api/rooms/instances", nil},
		// Reserved as candidates is: never a room, so no room's route.
		{"POST", "/lever/api/rooms/instances", "", []string{"GET", "HEAD"}},
		{"DELETE", "/lever/api/rooms/instances", "", []string{"GET", "HEAD"}},
		{"HEAD", chatPagePath, "GET " + chatPagePath, nil},
		{"POST", "/lever/api/agents", "POST /lever/api/agents", nil},
		{"POST", "/lever/api/agents/w1/stop", "POST /lever/api/agents/{agent}/stop", nil},
		{"PUT", "/lever/api/rooms", "", []string{"GET", "HEAD", "POST"}},
		{"GET", "/lever/api/agents/W1/live", "", nil},
		{"GET", "/lever/api/agents/../live", "", nil},
		{"GET", "/lever/api/agents//live", "", nil},
		{"GET", "/lever/api/rooms//messages", "", nil},
		{"GET", "/lever/api/rooms/" + strings.Repeat("r", maxRoomSegment+1) + "/messages", "", nil},
		{"GET", "/lever/api/rooms/dm:w1:op@x/messages", "GET /lever/api/rooms/{room}/messages", nil},
		{"GET", "/lever/api/rooms/a?b/messages", "", nil},
		{"GET", "/lever/api/rooms/a b/messages", "", nil},
		{"GET", "/lever/api/rooms/a\x01b/messages", "", nil},
		{"GET", "/lever/api/rooms/caf\xc3\xa9/messages", "", nil},
		{"GET", "/lever/chat/", "", nil},
		{"GET", "/lever", "", nil},
	} {
		row, _, allow := tbl.match(tc.method, tc.path, nil)
		got := ""
		if row != nil {
			got = row.method + " " + row.pattern
		}
		if got != tc.want || !slices.Equal(allow, tc.allow) {
			t.Errorf("%s %s: %q %v, want %q %v", tc.method, tc.path, got, allow, tc.want, tc.allow)
		}
	}
}

// TestAuthorize: one function, deny by default.
func TestAuthorize(t *testing.T) {
	g := newTestHandler(chatConfig(t, nil)).(*gate) // operator op@x; contact c@x agents [w1]
	for _, tc := range []struct {
		login string
		act   Action
		agent string
		want  bool
	}{
		{chatOp, ActTerminal, "w1", true},
		{chatOp, ActLifecycle, "boss", true},
		{chatOp, ActFrame, "", true},
		{"c@x", ActFrame, "", false},
		{chatOp, ActAudit, "", true},
		{chatOp, Action("nope"), "", false},
		{chatOp, "", "", false},
		{"", ActPage, "", false},
		{"stranger@x", ActPage, "", false},
		{"OP@X", ActPage, "", false},
		{"c@x", ActPage, "", true},
		{"c@x", ActChat, "w2", true}, // the broker decides
		{"c@x", ActWake, "w1", true},
		{"c@x", ActWake, "w2", false},
		{"c@x", ActFiles, "", true}, // the broker decides
		{"c@x", ActWake, "", false},
		{"c@x", ActLive, "w1", false},
		{"c@x", ActInfo, "w1", false},
		{"c@x", ActTerminal, "w1", false},
		{"c@x", ActLifecycle, "w1", false},
		{"c@x", ActRoomEdit, "", false},
		{"c@x", ActSpawn, "", false},
		{"c@x", ActAudit, "", false},
	} {
		if got := g.authorize(tc.login, tc.act, tc.agent); got != tc.want {
			t.Errorf("authorize(%q, %q, %q) = %v, want %v", tc.login, tc.act, tc.agent, got, tc.want)
		}
	}
	// An empty list authorizes nothing.
	cfg := chatConfig(t, nil)
	cfg.AllowedUsers = nil
	g = newTestHandler(cfg).(*gate)
	for _, a := range allActions {
		if g.authorize(chatOp, a, "") || g.authorize("", a, "") {
			t.Errorf("empty list authorizes %q", a)
		}
	}
}

// TestNoHubInTheWebPath: remoteproxy cannot reach the hub. Its own files
// import no hub client, no hub signer, no reverse proxy and not the import.
// (It checks direct imports: internal/config still links hubauth for its
// reserved-address rule, and nothing here calls it.)
func TestNoHubInTheWebPath(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("%v %d", err, len(files))
	}
	banned := []string{"github.com/stevegeek/lever/internal/hubapi", "github.com/stevegeek/lever/internal/hubauth",
		"github.com/stevegeek/lever/internal/upgrade1x", "net/http/httputil"}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if slices.Contains(banned, p) {
				t.Errorf("%s imports %s", f, p)
			}
		}
	}
}

func (l *lockedLines) last() AuditLine {
	all := l.all()
	if len(all) == 0 {
		return AuditLine{}
	}
	return all[len(all)-1]
}

// TestTierFailsClosed: a login of AllowedUsers that is in neither Operators
// nor Contacts has no tier. It is refused before any route, "/" included,
// and authorize gives it nothing; no login is an operator by default.
func TestTierFailsClosed(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil)
	cfg.AllowedUsers = append(cfg.AllowedUsers, "lost@x")
	cfg.Operators = []string{chatOp}
	cfg.Audit = lines.add
	g := NewHandler(cfg).(*gate)
	if got := g.tierFor("lost@x"); got != "" {
		t.Fatalf("tierFor(lost@x) = %q", got)
	}
	if g.tierFor(chatOp) != "operator" || g.tierFor("c@x") != "contact" {
		t.Fatalf("tiers %q %q", g.tierFor(chatOp), g.tierFor("c@x"))
	}
	for _, a := range allActions {
		if g.authorize("lost@x", a, "w1") {
			t.Errorf("a login of no tier may take %q", a)
		}
	}
	for _, row := range append([]route{{method: "GET", pattern: "/"}}, g.routes.rows...) {
		if rw := serve(g, writeRequest(row, "lost@x")); rw.Code != http.StatusForbidden || lines.last().Decision != DecisionDenyUser {
			t.Errorf("%s %s by a login of no tier: %d %s", row.method, row.pattern, rw.Code, lines.last().Decision)
		}
	}
	// With no Operators at all, the operator's login is refused too.
	cfg.Operators = nil
	g = NewHandler(cfg).(*gate)
	if rw := chatDo(g, chatOp, "GET", chatPagePath); rw.Code != http.StatusForbidden {
		t.Fatalf("no Operators: %d", rw.Code)
	}
	if rw := chatDo(g, "c@x", "GET", chatPagePath); rw.Code != http.StatusOK {
		t.Fatalf("contact with no Operators: %d", rw.Code)
	}
}

// TestAuthorizeBeforeMethodAndFeature: a login that may take no row of a
// path is refused before the method (405) or a feature that is off (404)
// tells it anything; an unknown path is still a 404.
func TestAuthorizeBeforeMethodAndFeature(t *testing.T) {
	var lines lockedLines
	cfg := chatConfig(t, nil) // files, voice and push off
	cfg.Audit = lines.add
	g := newTestHandler(cfg)
	for _, tc := range []struct {
		login, method, path string
		status              int
		decision            Decision
	}{
		{"c@x", "PUT", "/lever/api/agents/w1/terminal", http.StatusForbidden, DecisionDenyAction},
		{"c@x", "GET", "/lever/api/agents/w1/stop", http.StatusForbidden, DecisionDenyAction},
		{"c@x", "GET", filePath(roomCW1, "0"), http.StatusNotFound, DecisionDenyFile},
		{"c@x", "PUT", "/lever/api/rooms", http.StatusMethodNotAllowed, DecisionDenyWrite},
		{"c@x", "GET", "/lever/api/nothing", http.StatusNotFound, DecisionNotFound},
		{chatOp, "PUT", "/lever/api/agents/w1/terminal", http.StatusMethodNotAllowed, DecisionDenyWrite},
		{chatOp, "GET", "/lever/api/nothing", http.StatusNotFound, DecisionNotFound},
	} {
		rw := chatDo(g, tc.login, tc.method, tc.path)
		if rw.Code != tc.status || lines.last().Decision != tc.decision {
			t.Errorf("%s %s as %s: %d %s, want %d %s", tc.method, tc.path, tc.login, rw.Code, lines.last().Decision, tc.status, tc.decision)
		}
	}
}
