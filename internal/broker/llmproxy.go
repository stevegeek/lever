package broker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/state"
)

// llmProxyHandler verifies an llm capability token, swaps it for the real
// key, and proxies the allowlisted Messages-API paths to the FIXED upstream
// (never client-controlled, so no SSRF). Fails closed; never logs key or
// token bytes.
func (b *Broker) llmProxyHandler() http.Handler {
	rp := &httputil.ReverseProxy{}
	rp.Rewrite = func(pr *httputil.ProxyRequest) {
		rewriteUpstream(pr, b.llmUpstream)
		// NEVER forward the capability token upstream.
		pr.Out.Header.Del("Authorization")
		pr.Out.Header.Del("x-api-key")
		if b.oauthFile != "" {
			// The handler put the token there; with none, nothing is sent
			// with a credential (the upstream refuses it).
			tok, _ := pr.In.Context().Value(oauthTokenKey{}).(string)
			oauthHeaders(pr.Out.Header, pr.In.Header, tok)
		} else {
			pr.Out.Header.Set("x-api-key", string(b.apiKey))
		}
		if pr.Out.Header.Get("anthropic-version") == "" {
			pr.Out.Header.Set("anthropic-version", "2023-06-01")
		}
		if pr.In.Context().Value(credCallKey{}) != nil {
			// No encoding the meter or the credential watch cannot read: with none asked for, the
			// transport asks for gzip itself and hands back the plain body.
			pr.Out.Header.Del("Accept-Encoding")
		}
	}
	// Do not echo upstream auth headers back to the jail.
	rp.ModifyResponse = func(resp *http.Response) error {
		resp.Header.Del("WWW-Authenticate")
		resp.Header.Del("x-api-key")
		if b.oauthFile != "" {
			keepOAuthResponseHeaders(resp.Header)
			// Trailers are copied after the body, past this allowlist.
			resp.Trailer = nil
		}
		b.observeCredential(resp)
		b.usage.meter(resp)
		return nil
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		b.audit("llm", "", "error", "upstream: "+err.Error())
		b.usage.failed(r, err)
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := ca.RequireAgent(r)
		if err != nil {
			b.audit("llm", "", "deny", "no client cert")
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		raw, ok := bearerToken(r)
		if !ok {
			b.audit("llm", caller, "deny", "missing capability")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Parsed before the revoked check so a replay after revocation still
		// ties to its mint. On deny paths it is the CLAIMED id.
		tokID := token.ID(raw)
		if b.isRevoked(caller) {
			b.audit("llm", caller, "deny", "revoked", "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if err := token.Verify(b.keys.Public, raw, token.Request{
			Caller:     caller,
			Capability: token.Capability{Tool: ReservedLLMTool, Operation: ReservedLLMOp},
			Now:        time.Now(),
			MinEpoch:   b.MinEpoch(),
		}); err != nil {
			b.audit("llm", caller, "deny", "token: "+err.Error(), "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// The Messages API only, never the rest of what the key permits.
		if !llmPathAllowed(r.Method, r.URL.EscapedPath()) {
			b.audit("llm", caller, "deny", "path not allowlisted: "+r.Method+" "+r.URL.EscapedPath(), "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// A closed agent reaches nothing through the model API either:
		// no server-side tool, remote MCP server or source by URL.
		if b.llmEgressClosed(caller) {
			r2, status, err := closedLLMRequest(r)
			if err != nil {
				b.audit("llm", caller, "deny", "closed egress: "+err.Error(), "id", tokID)
				b.usage.refused(r, caller, status)
				writeLLMError(w, status, "lever: closed egress: "+err.Error())
				return
			}
			r = r2
		}
		cred := string(b.apiKey)
		if b.oauthFile != "" {
			tok, err := ReadOAuthToken(b.oauthFile)
			if err != nil {
				// The error names the path and the mode, never content.
				b.audit("llm", caller, "error", "oauth_token_file: "+err.Error(), "id", tokID)
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), oauthTokenKey{}, tok))
			cred = tok
		}
		if meteredPath(r.Method, r.URL.EscapedPath()) && b.budgetSpent(caller) {
			b.audit("llm", caller, "deny", "token budget spent", "id", tokID)
			refuseBudgetSpent(w)
			return
		}
		b.audit("llm", caller, "allow", "", "id", tokID)
		rp.ServeHTTP(w, b.usage.withCall(withCredCall(r, caller, cred), caller))
	})
}

// writeLLMError answers in the Messages API's error shape, so the agent's
// client shows the message.
func writeLLMError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": "invalid_request_error", "message": msg}})
	w.Write(b)
}

// llmPathAllowed matches the escaped path exactly against the endpoints
// Claude Code calls through ANTHROPIC_BASE_URL. The model id is
// charset-checked because the upstream decodes the path, so `..%2F..` would
// become a different path there.
func llmPathAllowed(method, path string) bool {
	switch method {
	case http.MethodPost:
		return path == "/v1/messages" || path == "/v1/messages/count_tokens"
	case http.MethodGet:
		if path == "/v1/models" {
			return true
		}
		id, ok := strings.CutPrefix(path, "/v1/models/")
		return ok && validModelID(id)
	}
	return false
}

// validModelID allows no percent sign, so no encoded byte reaches the
// upstream's decoder, and no bare `.`/`..` segment.
func validModelID(id string) bool {
	if id == "" || id == "." || id == ".." {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

// bearerToken decodes the token Claude Code sends as a bearer credential
// (ANTHROPIC_AUTH_TOKEN, base64url).
func bearerToken(r *http.Request) ([]byte, bool) {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if !strings.HasPrefix(h, p) {
		return nil, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(h[len(p):]))
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// oauthTokenKey carries the subscription token from the handler, which read
// it, to the proxy's Rewrite.
type oauthTokenKey struct{}

// oauthBeta is the beta the Messages API requires with a subscription OAuth
// token.
const oauthBeta = "oauth-2025-04-20"

// oauthRequestHeaders are the only request headers sent upstream with the
// subscription token: whatever else the agent sets stays here.
var oauthRequestHeaders = []string{"Anthropic-Beta", "Anthropic-Version", "Content-Type", "Accept", "User-Agent", "X-App"}

// oauthHeaders rebuilds out from in's allowlisted headers, with the token as
// the bearer and the OAuth beta added to the agent's own betas.
func oauthHeaders(out, in http.Header, tok string) {
	for k := range out {
		delete(out, k)
	}
	for _, k := range oauthRequestHeaders {
		if v := in.Values(k); len(v) > 0 {
			out[k] = append([]string(nil), v...)
		}
	}
	out.Set("Authorization", "Bearer "+tok)
	betas := []string{}
	for _, v := range out.Values("Anthropic-Beta") {
		for _, b := range strings.Split(v, ",") {
			if b = strings.TrimSpace(b); b != "" && b != oauthBeta {
				betas = append(betas, b)
			}
		}
	}
	out.Set("Anthropic-Beta", strings.Join(append(betas, oauthBeta), ","))
	if out.Get("Anthropic-Version") == "" {
		out.Set("Anthropic-Version", "2023-06-01")
	}
}

// keepOAuthResponseHeaders drops every response header but the ones Claude
// Code reads: no cookie, organization id or other account detail of the
// subscription reaches the jail. The rate-limit headers pass, so an agent
// sees how close the subscription is to its limits, as Claude Code shows.
func keepOAuthResponseHeaders(h http.Header) {
	for k := range h {
		ck := http.CanonicalHeaderKey(k)
		switch {
		case ck == "Content-Type", ck == "Content-Length", ck == "Request-Id", ck == "Retry-After", ck == "Retry-After-Ms", ck == "X-Should-Retry",
			strings.HasPrefix(ck, "Anthropic-Ratelimit-"):
		default:
			delete(h, k)
		}
	}
}

// ReadOAuthToken reads the subscription token from path: a 0600 file
// holding one line of header-safe text. Its error never quotes the content.
func ReadOAuthToken(path string) (string, error) {
	tok, err := state.ReadRequiredSecret(path, "oauth_token_file")
	if err != nil {
		return "", err
	}
	if tok == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	for i := 0; i < len(tok); i++ {
		if c := tok[i]; c <= ' ' || c >= 0x7f {
			return "", fmt.Errorf("%s holds more than one token (whitespace or a control character in it): write the token alone, as claude setup-token prints it", path)
		}
	}
	return tok, nil
}
