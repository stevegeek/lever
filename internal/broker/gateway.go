package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/logging"
	"github.com/stevegeek/lever/v2/internal/mcp"
	"github.com/stevegeek/lever/v2/internal/servicehost"
)

// toolSecretHeader must equal captool.ToolSecretHeader; the captool e2e test
// pins the two (an import would cycle through brokertest).
const toolSecretHeader = "X-Lever-Tool-Secret"

// rewriteUpstream routes to target, pins the outbound Host and drops
// client-supplied forwarding/identity headers. Rewrite's Out request already
// lacks inbound Forwarded and X-Forwarded-For/-Host/-Proto (other
// X-Forwarded-* pass), so only Cookie is scrubbed here, and X-Forwarded-For
// is set to the immediate client IP without the inbound chain. Credential
// headers are not touched here: the llm proxy injects the real key after this
// runs.
func rewriteUpstream(pr *httputil.ProxyRequest, target *url.URL) {
	pr.SetURL(target)
	pr.Out.Host = target.Host
	pr.Out.Header.Del("Cookie")
	if ip, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil {
		pr.Out.Header.Set("X-Forwarded-For", ip)
	}
}

func (b *Broker) gatewayHandler(toolName string) (http.Handler, error) {
	t, ok := b.reg.Lookup(toolName)
	if !ok {
		return nil, fmt.Errorf("broker: gateway for unregistered tool %q", toolName)
	}
	target, err := backendURL(t.Backend)
	if err != nil {
		return nil, fmt.Errorf("broker: tool %q bad backend %q: %w", toolName, t.Backend, err)
	}
	rp := newToolProxy(target)
	// The caller headers are set on the outbound request, after the proxy has
	// removed what an agent's Connection header names, so they cannot be
	// dropped that way; and an inbound name that a CGI-style backend would read
	// as one of ours (X_Lever_Agent) goes.
	baseRewrite := rp.Rewrite
	rp.Rewrite = func(pr *httputil.ProxyRequest) {
		baseRewrite(pr)
		for name := range pr.Out.Header {
			if strings.Contains(name, "_") && leverPrefixed(name) {
				pr.Out.Header.Del(name)
			}
		}
		b.setCallerHeaders(pr.Out.Header, callerFrom(pr.In.Context()))
	}
	sh, onServiceHost := b.serviceHosts[toolName]
	var disc *hostDiscovery
	if onServiceHost {
		disc = loadHostDiscovery(sh.DiscoveryCache)
		rp.Transport = sh.Transport
		// Set on the outbound request, after hop-by-hop removal, so an agent's
		// Connection header cannot drop it. For the service host's audit log
		// only; it grants nothing there.
		rewrite := rp.Rewrite
		rp.Rewrite = func(pr *httputil.ProxyRequest) {
			rewrite(pr)
			pr.Out.Header.Set("X-Lever-Caller", callerFrom(pr.In.Context()))
		}
		augment := rp.ModifyResponse
		rp.ModifyResponse = func(resp *http.Response) error {
			// The service host's own ceiling refused a call the broker
			// allowed: the broker's log must show it too.
			if resp.StatusCode == http.StatusForbidden && resp.Request != nil {
				b.audit(toolName, callerFrom(resp.Request.Context()), "deny", "service_host.refused", "host", sh.Host)
			}
			// The host is up but cannot answer (its tool is down or busy):
			// discovery comes from the copy, like when the host is away.
			if resp.Request != nil && isUnavailable(resp.StatusCode) {
				if out, ok := b.discoveryFromCopy(disc, toolName, resp.Request.Context()); ok {
					replaceResponse(resp, out)
					return nil
				}
				if initializedFromCopy(disc, resp.Request.Context()) {
					replaceResponse(resp, nil)
					return nil
				}
			}
			if err := disc.captureDiscovery(resp, func(err error) {
				b.log.Warn("gateway.discovery_copy", "op", toolName, "err", err.Error())
			}); err != nil {
				return err
			}
			return augment(resp)
		}
	}
	rp.ErrorLog = slog.NewLogLogger(b.log.With("op", toolName).Handler(), slog.LevelWarn)
	v, _ := b.backendErrs.LoadOrStore(toolName, &backendErrLimit{every: backendErrEvery})
	limit := v.(*backendErrLimit)
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if onServiceHost {
			b.checkHostAfterFailure(sh.Host)
		}
		if ok, suppressed := limit.allow(time.Now()); ok {
			b.audit(toolName, callerFrom(r.Context()), "error", "gateway.backend_unavailable",
				"backend", target.Host, "err", logging.Redact(err.Error()), "suppressed", suppressed)
		}
		if out, ok := b.discoveryFromCopy(disc, toolName, r.Context()); ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(out)
			return
		}
		if initializedFromCopy(disc, r.Context()) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		// The backend host is operator topology the agent has no use for: it
		// goes to the log only.
		http.Error(w, "tool "+toolName+": backend unavailable; try again later", http.StatusServiceUnavailable)
	}
	route := "/mcp/" + toolName + "/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, err := ca.RequireAgent(r)
		if err != nil {
			b.audit(toolName, "", "deny", err.Error())
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		// Refused only after RequireAgent, so a caller without a leaf gets the
		// same 403 for every path. The outbound path is pinned regardless
		// (newToolProxy); this keeps a probe of other backend routes from
		// looking like a call.
		if r.URL.Path != route {
			b.audit(toolName, caller, "deny", "path not allowed", "path", truncate(r.URL.EscapedPath(), maxAuditPath))
			http.NotFound(w, r)
			return
		}
		// Scrub inbound X-Lever-* so an agent cannot forge broker-internal
		// context such as X-Lever-Caller.
		for name := range r.Header {
			if leverPrefixed(name) {
				r.Header.Del(name)
			}
		}
		// Streamable HTTP lets a server without an SSE stream or session
		// teardown answer GET and DELETE with 405, which the client treats as
		// non-fatal. Only POST carries a message the gateway can authorize.
		if r.Method != http.MethodPost {
			if b.isRevoked(caller) {
				b.audit(toolName, caller, "deny", "revoked: "+r.Method)
			} else {
				b.log.Debug("broker.unsupported", "op", toolName, "caller", caller, "method", r.Method)
			}
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, gatewayBodyLimit))
		if err != nil {
			b.audit(toolName, caller, "deny", "bad body")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		// The token check reads exact map keys; a backend decoding into Go
		// structs matches keys case-insensitively and would read another
		// call out of the same bytes.
		if servicehost.FoldedKeyCollision(body) {
			b.audit(toolName, caller, "deny", "keys equal under case folding")
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !b.authorizeToolCall(w, r, t, caller, body) {
			return
		}
		// The secret proves to a first-party tool that X-Lever-Caller is the
		// broker's word. Never sent to a third-party backend; set AFTER the
		// scrub so an inbound forgery is already gone.
		if t.FirstParty && b.toolSecret != "" {
			r.Header.Set(toolSecretHeader, b.toolSecret)
		}
		// ReverseProxy turns an Upgrade request into a raw tunnel that later
		// messages would cross unauthorized, and fails a malformed one with
		// agent-chosen text before dialing. MCP never upgrades.
		r.Header.Del("Upgrade")
		ctx := context.WithValue(r.Context(), callerKey{}, caller)
		if disc != nil {
			if m := r.Header.Get("X-Lever-Method"); discoveryMethods[m] || m == "notifications/initialized" {
				ctx = context.WithValue(ctx, discoveryKey{}, newDiscoveryRequest(m, body))
			}
		}
		rp.ServeHTTP(w, r.WithContext(ctx))
	}), nil
}

// leverPrefixed reports whether a header name is X-Lever-* once underscores
// are read as dashes, as a CGI-style backend reads it.
func leverPrefixed(name string) bool {
	return strings.HasPrefix(strings.ToLower(strings.ReplaceAll(name, "_", "-")), "x-lever-")
}

type callerKey struct{}

func callerFrom(ctx context.Context) string {
	s, _ := ctx.Value(callerKey{}).(string)
	return s
}

// backendErrEvery bounds the audit lines a down backend writes: an agent
// retrying in a loop must not flood the log.
const backendErrEvery = time.Minute

// backendErrLimit lets one failure through per interval and counts the rest.
type backendErrLimit struct {
	every      time.Duration
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// allow reports whether to log a failure at now, and how many were
// suppressed since the last one logged.
func (l *backendErrLimit) allow(now time.Time) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.last.IsZero() && now.Sub(l.last) < l.every {
		l.suppressed++
		return false, 0
	}
	n := l.suppressed
	l.last, l.suppressed = now, 0
	return true, n
}

// backendURL adds http:// to a bare host:port backend, which url.Parse would
// read as scheme:opaque.
func backendURL(backend string) (*url.URL, error) {
	if !strings.Contains(backend, "://") {
		backend = "http://" + backend
	}
	return url.Parse(backend)
}

// maxToolsListBytes bounds the tools/list answer the gateway reads whole to
// add the capability argument: a backend, a remote one above all, must not
// be able to exhaust the broker's memory.
const maxToolsListBytes = 16 << 20

// maxAuditPath bounds the agent-chosen path an audit line carries.
const maxAuditPath = 256

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// routingHeaders are honoured by some frameworks and front ends as the
// request's real path or method, which would undo the path pin.
var routingHeaders = []string{
	"X-Original-Url", "X-Rewrite-Url", "X-Original-Method",
	"X-Http-Method-Override", "X-Http-Method", "X-Method-Override",
}

// newToolProxy sends every request to the backend's configured path and
// query, whatever the inbound URL: the backend host may serve other routes
// (admin, metrics) that a capability for its MCP endpoint must not reach.
// The inbound query is dropped because it is agent-chosen and streamable
// HTTP carries nothing in it.
func newToolProxy(target *url.URL) *httputil.ReverseProxy {
	path, rawPath := target.Path, target.RawPath
	if path == "" {
		path, rawPath = "/", ""
	}
	rp := &httputil.ReverseProxy{}
	rp.Rewrite = func(pr *httputil.ProxyRequest) {
		rewriteUpstream(pr, target)
		pr.Out.URL.Path = path
		pr.Out.URL.RawPath = rawPath
		pr.Out.URL.RawQuery = target.RawQuery
		pr.Out.URL.ForceQuery = false
		pr.Out.URL.Fragment, pr.Out.URL.RawFragment = "", ""
		for _, h := range routingHeaders {
			pr.Out.Header.Del(h)
		}
		for name := range pr.Out.Header {
			if strings.HasPrefix(name, "X-Forwarded-") && name != "X-Forwarded-For" {
				pr.Out.Header.Del(name)
			}
		}
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		if resp.Request == nil || resp.Request.Header.Get("X-Lever-Method") != "tools/list" {
			return nil
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxToolsListBytes+1))
		resp.Body.Close()
		if err != nil {
			return err
		}
		if len(body) > maxToolsListBytes {
			return errors.New("tools/list answer too large")
		}
		out := mcp.AugmentToolsListSchema(body)
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Set("Content-Length", fmt.Sprintf("%d", len(out)))
		return nil
	}
	return rp
}

// answerNotFound answers an MCP discovery probe with JSON-RPC "method not
// found" so a client moves on quietly. It is never forwarded: the backend's
// resources and prompts stay out of reach. A notification gets only a 202.
func answerNotFound(w http.ResponseWriter, msg map[string]any) {
	id, ok := msg["id"]
	if !ok {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(mcp.Error(id, mcp.CodeMethodNotFound, "method not found"))
}

func setBody(r *http.Request, b []byte) {
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
}

// authorizeToolCall authorizes one MCP message on tool t. tools/call needs a
// verified capability token; the token is forwarded only to a first-party
// tool. Allowlisted methods pass unchanged, discovery probes are answered
// here, and anything else is denied. On false the response is written.
func (b *Broker) authorizeToolCall(w http.ResponseWriter, r *http.Request, t registry.Tool, caller string, body []byte) bool {
	toolName := t.Name
	method, msg, ok := mcp.Parse(body)
	if !ok {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	switch method {
	case "tools/call":
		op, args, capB64, ok := mcp.ToolsCall(msg)
		if !ok || capB64 == "" {
			b.audit(toolName, caller, "deny", "missing capability")
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		rawTok, err := base64.RawURLEncoding.DecodeString(capB64)
		if err != nil {
			b.audit(toolName, caller, "deny", "bad capability encoding")
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		// A coarse tool requires {tool, "*"} whatever MCP tool is invoked.
		// The broker CHOOSES the required op, so a "*" token can never
		// satisfy a fine tool: the wildcard cannot cross grains.
		requiredOp := op
		if t.Coarse {
			requiredOp = registry.WildcardOp
		}
		// The token id ties this use, denials included, to its /request mint
		// line. On deny paths it is the CLAIMED id: the signature is not
		// checked yet.
		tokID := token.ID(rawTok)
		params, err := b.reg.MapParams(toolName, requiredOp, args)
		if errors.Is(err, registry.ErrRenamedKeyArg) {
			b.audit(toolName, caller, "deny", err.Error(), "id", tokID)
			http.Error(w, "bad request", http.StatusBadRequest)
			return false
		}
		if err != nil {
			b.audit(toolName, caller, "deny", err.Error(), "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		if b.isRevoked(caller) {
			b.audit(toolName, caller, "deny", "revoked", "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		if err := token.Verify(b.keys.Public, rawTok, token.Request{
			Caller: caller, Capability: token.Capability{Tool: toolName, Operation: requiredOp},
			Params: params, Now: time.Now(), MinEpoch: b.MinEpoch(),
		}); err != nil {
			b.audit(toolName, caller, "deny", err.Error(), "id", tokID)
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
		if t.FirstParty {
			// The first-party tool re-verifies the token independently.
			// Unconstrained args are forwarded: pinning every dangerous arg
			// is the minter's job.
			setBody(r, body)
			r.Header.Set("X-Lever-Caller", caller)
		} else {
			setBody(r, mcp.StripCapability(msg))
		}
		r.Header.Set("X-Lever-Method", "tools/call")
		// The real MCP tool name, even on the coarse path.
		b.audit(toolName, caller, "allow", op, "id", tokID)
	case "initialize", "tools/list", "notifications/initialized", "ping":
		setBody(r, body)
		r.Header.Set("X-Lever-Method", method)
	case "server/discover", "resources/list", "resources/templates/list", "prompts/list":
		// Revocation must leave a trace of every later attempt.
		if b.isRevoked(caller) {
			b.audit(toolName, caller, "deny", "revoked: "+method)
		} else {
			b.log.Debug("broker.unsupported", "op", toolName, "caller", caller, "method", method)
		}
		answerNotFound(w, msg)
		return false
	default:
		// Fail closed.
		b.audit(toolName, caller, "deny", "method not allowlisted: "+method)
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}
