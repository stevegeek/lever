package captool

import (
	"context"
	"net/http"

	"github.com/stevegeek/lever/v2/internal/mcp"
)

// serveHTTP: every request must first present the broker's tool secret;
// without it the caller did not come through the broker and X-Lever-Caller
// is worthless. Only tools/call is token-gated (verify.go).
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.secretOK(r.Header.Get(ToolSecretHeader)) {
		s.audit("", "", "deny", "missing or wrong tool secret (request did not come through the broker)")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	caller := r.Header.Get("X-Lever-Caller")
	who := callerInfo{template: r.Header.Get("X-Lever-Template"), workspace: r.Header.Get("X-Lever-Workspace")}
	mcp.ServeHTTP(w, r, func(ctx context.Context, body []byte) []byte {
		return mcp.Dispatch(ctx, body, mcp.Service{
			Name:    s.name,
			Version: s.version,
			Tools:   s.toolSchemas,
			Call: func(ctx context.Context, id any, msg map[string]any) []byte {
				return s.handleToolsCall(ctx, id, msg, caller, who)
			},
		})
	})
}

// callerInfo is what the broker said about the caller besides its name.
type callerInfo struct{ template, workspace string }

func (s *Server) toolSchemas() []any {
	tools := make([]any, 0, len(s.ops))
	for _, o := range s.ops {
		props := map[string]any{mcp.CapabilityArg: mcp.CapabilityProperty()}
		for _, p := range o.Params {
			typ := p.Type
			if typ == "" {
				typ = "string"
			}
			props[p.Name] = map[string]any{"type": typ, "description": p.Description}
		}
		tools = append(tools, map[string]any{
			"name": o.Name, "description": o.Description,
			"inputSchema": map[string]any{"type": "object", "properties": props},
		})
	}
	return tools
}
