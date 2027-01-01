package broker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/broker/rules"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/wire"
)

func TestRequestConstraintMintsNarrowedToken(t *testing.T) {
	// Every requested constraint is baked into the minted token, so it can
	// only be used for that exact param value.
	b := New(restrictedConfig(t))
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst", Constraints: map[string]string{"table": "A"}})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	raw := mintedToken(t, w)
	// Verifies only when the request carries table=A...
	if err := verifyAs(b, raw, "analyst", "db", "read", map[string]string{"table": "A"}); err != nil {
		t.Fatalf("constrained token must verify with table=A: %v", err)
	}
	// ...and is denied when the constrained param is absent.
	if err := verifyAs(b, raw, "analyst", "db", "read", nil); err == nil {
		t.Fatal("constrained token must NOT verify without the baked-in table constraint")
	}
}

func TestRequestDeniesConstraintValueOutsideAllowedSet(t *testing.T) {
	// ValidateConstraints fails closed when a requested value is outside the
	// tool's AllowedValues: no token is minted.
	b := New(restrictedConfig(t))
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst", Constraints: map[string]string{"table": "secrets"}})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (table=secrets is outside AllowedValues {A,B})", w.Code)
	}
}

func reqBody(t *testing.T, cr wire.CapRequest) *bytes.Reader {
	t.Helper()
	body, _ := json.Marshal(cr)
	return bytes.NewReader(body)
}

func postRequest(t *testing.T, b *Broker, cn string, cr wire.CapRequest) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/request", reqBody(t, cr))
	r.TLS = leafFor(t, b, cn)
	w := httptest.NewRecorder()
	b.handleRequest(w, r)
	return w
}

func mintedToken(t *testing.T, w *httptest.ResponseRecorder) []byte {
	t.Helper()
	var resp wire.CapResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	raw, _ := base64.RawURLEncoding.DecodeString(resp.Token)
	return raw
}

func verifyAs(b *Broker, raw []byte, caller, tool, op string, params map[string]string) error {
	if params == nil {
		params = map[string]string{}
	}
	return token.Verify(b.keys.Public, raw, token.Request{
		Caller: caller, Capability: token.Capability{Tool: tool, Operation: op},
		Params: params, Now: time.Now(), MinEpoch: 0,
	})
}

func TestRequestSelfObtainMintsUsableToken(t *testing.T) {
	b := New(testConfig(t))
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst"}) // analyst self-obtains db.read
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	raw := mintedToken(t, w)
	if err := verifyAs(b, raw, "analyst", "db", "read", nil); err != nil {
		t.Fatalf("minted token failed to verify for analyst: %v", err)
	}
}

func TestRequestDelegationMintsTokenBoundToRecipient(t *testing.T) {
	b := New(testConfig(t))
	w := postRequest(t, b, "manager", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "worker"}) // manager delegates db.read to worker
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	raw := mintedToken(t, w)
	// Bound to worker: verifies for worker, NOT for manager.
	if err := verifyAs(b, raw, "worker", "db", "read", nil); err != nil {
		t.Fatalf("token should verify for worker: %v", err)
	}
	if err := verifyAs(b, raw, "manager", "db", "read", nil); err == nil {
		t.Fatal("delegated token must NOT verify for the delegator (manager)")
	}
}

func TestRequestDeniesUngrantedDelegation(t *testing.T) {
	b := New(testConfig(t))
	// analyst may self-obtain db.read but has no delegate grant.
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "worker"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (analyst cannot delegate)", w.Code)
	}
}

func TestRequestDeniesUnregisteredOperation(t *testing.T) {
	b := New(testConfig(t))
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "drop", BoundTo: "analyst"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (db.drop not a registered op)", w.Code)
	}
}

func TestRequestCoarseToolCoercesFineShapedOpToWildcard(t *testing.T) {
	// A dispatched agent cannot know a tool's gate, so a fine-shaped request
	// (op "get_weather") against a coarse tool ("utilities", registry exposes
	// only WildcardOp) must be coerced to "*" before the policy check, and the
	// minted token must carry "*" (what the gateway's coarse path verifies).
	cfg, audit := coarseConfig(t, true)
	b := New(cfg)
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "utilities", Op: "get_weather", BoundTo: "analyst"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s, want 200 (coarse tool + wildcard grant must mint)", w.Code, w.Body.String())
	}
	raw := mintedToken(t, w)
	// The minted token's op is "*", not "get_weather".
	if err := verifyAs(b, raw, "analyst", "utilities", registry.WildcardOp, nil); err != nil {
		t.Fatalf("minted token must verify against the wildcard op: %v", err)
	}
	if err := verifyAs(b, raw, "analyst", "utilities", "get_weather", nil); err == nil {
		t.Fatal("minted token must NOT verify against the originally requested fine op (op must be coerced, not preserved)")
	}
	if !strings.Contains(audit.String(), "get_weather -> *") {
		t.Fatalf("audit log must record the op coercion, got: %s", audit.String())
	}
}

func TestRequestCoarseToolDeniesFineShapedRequestWithoutWildcardGrant(t *testing.T) {
	// Coercion must not widen the policy check: a caller without the exact
	// {tool, "*"} grant is still denied, even though the tool is coarse.
	cfg, _ := coarseConfig(t, false)
	b := New(cfg)
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "utilities", Op: "get_weather", BoundTo: "analyst"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (no wildcard grant; coercion must not widen access)", w.Code)
	}
}

func TestRequestFineToolExactGrantExactOpStillMints(t *testing.T) {
	// Fine tools are untouched by the coercion: an exact grant + exact op
	// request still mints normally.
	b := New(testConfig(t))
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s, want 200 (fine tool, exact grant, exact op)", w.Code, w.Body.String())
	}
}

func TestRequestDeniesWildcardMintOnFineTool(t *testing.T) {
	cfg := testConfig(t)
	// Simulate a policy misconfiguration that slipped past config validation:
	// the registry gate (HasOperation) must still deny — a fine tool has no "*".
	cfg.Identity.Rules.AllowObtain("analyst", "db", registry.WildcardOp)
	b := New(cfg)
	body := `{"tool":"db","op":"*"}`
	r := httptest.NewRequest("POST", "/request", strings.NewReader(body))
	r.TLS = leafFor(t, b, "analyst")
	w := httptest.NewRecorder()
	b.handleRequest(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (fine tool exposes no wildcard op)", w.Code)
	}
}

func TestRequestPolicyDenyAuditIncludesToolAndOp(t *testing.T) {
	// The /request deny audit carries the requested tool, the original op
	// (pre-coercion) and bound_to, so live denies can be debugged.
	cfg, audit := coarseConfig(t, false) // analyst has no wildcard grant
	b := New(cfg)
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "utilities", Op: "get_weather", BoundTo: "analyst"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (no wildcard grant)", w.Code)
	}
	auditStr := audit.String()
	if !strings.Contains(auditStr, "tool=utilities") {
		t.Fatalf("policy deny audit must include tool name, got: %s", auditStr)
	}
	// The audit detail must include the ORIGINAL op (pre-coercion).
	if !strings.Contains(auditStr, "op=get_weather") {
		t.Fatalf("policy deny audit must include original op, got: %s", auditStr)
	}
}

// TestRequestDenyLeaksReason: a MayObtainRule deny returns its specific,
// leak-safe reason as the HTTP body, not a bare "forbidden", so agents can
// self-correct.
func TestRequestDenyLeaksReason(t *testing.T) {
	cfg, _ := coarseConfig(t, false) // analyst has no wildcard grant
	b := New(cfg)
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "utilities", Op: "get_weather", BoundTo: "analyst"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "policy: may not obtain") {
		t.Fatalf("deny body should carry the resolve reason, got %q", body)
	}
}

func TestRequestPolicyDenyDetailPinsFullSuffixWithCoercionAndDelegation(t *testing.T) {
	// Pins the full deny detail, with both optional segments (coerced_to= for
	// a coarse tool, bound_to= for delegation) and the closing paren, in the
	// HTTP body and the audit line.
	cfg, audit := coarseConfig(t, false) // analyst holds no wildcard grant
	b := New(cfg)
	// A delegation attempt: bound to worker.
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "utilities", Op: "get_weather", BoundTo: "worker"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	want := "policy: may not obtain/delegate (tool=utilities op=get_weather coerced_to=* bound_to=worker)"
	if got := strings.TrimSuffix(w.Body.String(), "\n"); got != want {
		t.Fatalf("deny body = %q, want %q", got, want)
	}
	if !strings.Contains(audit.String(), want) {
		t.Fatalf("deny audit must carry the full detail %q, got: %s", want, audit.String())
	}
}

func TestRequestDeniesRevokedCallerMintingAndDelegation(t *testing.T) {
	b := New(testConfig(t))
	b.Revoke("manager")
	// A revoked manager may not self-obtain...
	w := postRequest(t, b, "manager", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "manager"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("revoked self-obtain: status = %d, want 403", w.Code)
	}
	// ...nor delegate a token bound to a still-valid agent (the channel this closes).
	w2 := postRequest(t, b, "manager", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "worker"})
	if w2.Code != http.StatusForbidden {
		t.Fatalf("revoked delegation: status = %d, want 403", w2.Code)
	}
}

func TestRequestAllowAuditCarriesMintLedger(t *testing.T) {
	// The allow line is the mint ledger: it must carry the token id (for
	// correlation with later gateway/llm use), the matched policy rule (the
	// "why"), and the minted claims (expiry, epoch, baked constraints).
	cfg := restrictedConfig(t)
	var buf bytes.Buffer
	cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
	b := New(cfg)
	w := postRequest(t, b, "analyst", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst", Constraints: map[string]string{"table": "A"}})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	raw := mintedToken(t, w)
	id := token.ID(raw)
	if id == "" {
		t.Fatal("minted token must carry a token id")
	}
	audit := buf.String()
	for _, want := range []string{
		"id=" + id,
		"rule=obtain:analyst:db.read",
		"epoch=0",
		`constraints="{\"table\":\"A\"}"`,
		"exp=",
	} {
		if !strings.Contains(audit, want) {
			t.Fatalf("mint allow audit missing %q, got: %s", want, audit)
		}
	}
}

func TestRequestDelegationAuditNamesDelegateRule(t *testing.T) {
	cfg := restrictedConfig(t)
	cfg.Identity.Rules.AllowDelegate("manager", "db", "read", "analyst")
	var buf bytes.Buffer
	cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
	b := New(cfg)
	w := postRequest(t, b, "manager", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "analyst"})
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if !strings.Contains(buf.String(), "rule=delegate:manager->analyst:db.read") {
		t.Fatalf("delegation allow audit must name the delegate rule, got: %s", buf.String())
	}
}

// A grant that lists values (T2057) limits every token its holder mints: the
// token must carry the key, with one of the values. One tool then serves
// several agents, each held to its own repos.
func TestRequestHoldsAGrantToItsValues(t *testing.T) {
	cfg := testConfig(t,
		withPolicy(func(p *rules.Policy) {
			p.AllowObtainValues("a", "db", "read", map[string][]string{"table": {"A"}})
			p.AllowObtainValues("b", "db", "read", map[string][]string{"table": {"B", "C"}})
			p.AllowObtain("free", "db", "read")
			p.AllowDelegate("free", "db", "read", "a")
		}),
		withTools(t, registry.Tool{Name: "db", Backend: "http://127.0.0.1:3201",
			Operations: map[string]registry.Operation{"read": {Name: "read"}}}))
	b := New(cfg)
	ask := func(who, bound string, cons map[string]string) int {
		return postRequest(t, b, who, wire.CapRequest{Tool: "db", Op: "read", BoundTo: bound, Constraints: cons}).Code
	}
	for _, c := range []struct {
		who    string
		cons   map[string]string
		status int
	}{
		{"a", map[string]string{"table": "A"}, 200},
		{"a", map[string]string{"table": "B"}, 403}, // b's value, not a's
		{"a", nil, 403}, // a token with no limit would allow any
		{"a", map[string]string{"other": "x"}, 403}, // the limited key is missing
		{"a", map[string]string{"table": "A", "other": "x"}, 200},
		{"b", map[string]string{"table": "C"}, 200},
		{"b", map[string]string{"table": "A"}, 403},
		{"free", nil, 200}, // a grant with no values is as free as before
		{"free", map[string]string{"table": "Z"}, 200},
	} {
		if got := ask(c.who, c.who, c.cons); got != c.status {
			t.Errorf("%s %v: %d, want %d", c.who, c.cons, got, c.status)
		}
	}
	// A delegation is limited by the recipient's own grant too: free may
	// delegate to a, but not past a's values.
	if got := ask("free", "a", map[string]string{"table": "A"}); got != 200 {
		t.Errorf("delegation within the recipient's values: %d", got)
	}
	if got := ask("free", "a", map[string]string{"table": "B"}); got != 403 {
		t.Errorf("delegation outside the recipient's values: %d", got)
	}
	if got := ask("free", "a", nil); got != 403 {
		t.Errorf("delegation with no limit to a limited recipient: %d", got)
	}
	// A delegator is not told the recipient's values.
	if w := postRequest(t, b, "free", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "a", Constraints: map[string]string{"table": "B"}}); strings.Contains(w.Body.String(), "allowed:") {
		t.Errorf("the recipient's values reached the delegator: %s", w.Body.String())
	}
	// The refusal says what is allowed (the agent's own grant).
	w := postRequest(t, b, "a", wire.CapRequest{Tool: "db", Op: "read", BoundTo: "a", Constraints: map[string]string{"table": "B"}})
	if !strings.Contains(w.Body.String(), "allowed: A") {
		t.Errorf("refusal text: %s", w.Body.String())
	}
}
