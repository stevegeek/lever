package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"unicode/utf8"
)

// maxClosedLLMBody bounds a closed agent's request body, read whole for its
// check: the Messages API's own request limit (a variable for tests).
var maxClosedLLMBody int64 = 32 << 20

// closedLLMKeys are the top-level Messages API fields a closed agent may
// send: none makes Anthropic's side reach anywhere. Left out, among others:
// mcp_servers (the API dials the servers) and container (code execution).
var closedLLMKeys = []string{
	"model", "messages", "system", "max_tokens", "metadata", "stop_sequences", "stream",
	"temperature", "top_k", "top_p", "tools", "tool_choice", "thinking", "service_tier",
	"context_management", "output_config", "output_format",
}

// maxClosedLLMDepth bounds the nesting the check walks.
const maxClosedLLMDepth = 256

// llmEgressClosed reports whether caller's calls to the model API are held
// to what reaches nowhere else: the jail is closed, its config is, or its
// runtime record is (which stays closed when the config opens). A record
// that cannot be read counts as closed.
func (b *Broker) llmEgressClosed(caller string) bool {
	if b.jailClosed {
		return true
	}
	if spec, ok := b.workers.get(caller); ok && spec.EgressClosed {
		return true
	}
	sr, ok := b.runtime.(ShapedRuntime)
	if !ok {
		return false
	}
	// The manager's record has its agent name, not its certificate's.
	if caller == b.manager {
		caller = b.managerSlug
	}
	closed, _, err := sr.EgressState(caller, "")
	return closed || err != nil
}

// closedLLMRequest reads r's body for a closed agent and checks it. It
// returns the request to send on, or the status and reason to refuse with.
func closedLLMRequest(r *http.Request) (*http.Request, int, error) {
	if ce := r.Header.Get("Content-Encoding"); ce != "" && ce != "identity" {
		return nil, http.StatusBadRequest, errors.New("an encoded request body cannot be checked")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxClosedLLMBody+1))
	if err != nil {
		return nil, http.StatusBadRequest, errors.New("the request body could not be read")
	}
	if int64(len(body)) > maxClosedLLMBody {
		return nil, http.StatusRequestEntityTooLarge, fmt.Errorf("the request body is over %d MiB", maxClosedLLMBody>>20)
	}
	if err := checkClosedLLMBody(r.Method, body); err != nil {
		return nil, http.StatusBadRequest, err
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	r2.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	return r2, 0, nil
}

// checkClosedLLMBody refuses a body that would have the model API reach
// out for a closed agent: a server-side or other typed tool (only "custom",
// or no type, which is a client tool), a top-level field not in
// closedLLMKeys, or a source the API would fetch by URL. A body it cannot
// read the way the API would (not JSON, not UTF-8, a key twice, more than
// one document) is refused too. A GET carries none.
func checkClosedLLMBody(method string, body []byte) error {
	if method == http.MethodGet {
		if len(body) != 0 {
			return errors.New("a GET request carries no body")
		}
		return nil
	}
	if !utf8.Valid(body) {
		return errors.New("the request body is not UTF-8")
	}
	if err := noDuplicateKeys(body); err != nil {
		return err
	}
	var top map[string]any
	if err := json.Unmarshal(body, &top); err != nil || top == nil {
		return errors.New("the request body is not a JSON object")
	}
	for k := range top {
		if !slices.Contains(closedLLMKeys, k) {
			return fmt.Errorf("the request field %q is not allowed with closed egress", k)
		}
	}
	if tools, ok := top["tools"]; ok {
		list, ok := tools.([]any)
		if !ok {
			return errors.New("tools is not a list")
		}
		for _, t := range list {
			tool, ok := t.(map[string]any)
			if !ok {
				return errors.New("a tool is not an object")
			}
			if typ, ok := tool["type"]; ok && typ != "custom" {
				return fmt.Errorf("the tool type %s runs on the model API's side, which closed egress does not allow", quoted(typ))
			}
		}
	}
	return noURLSource(top)
}

// quoted is v for a message: a string quoted, anything else as JSON.
func quoted(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// noURLSource refuses a content block whose source the API would fetch.
func noURLSource(v any) error {
	switch x := v.(type) {
	case map[string]any:
		if src, ok := x["source"].(map[string]any); ok && src["type"] == "url" {
			return errors.New("a source by URL has the model API fetch it, which closed egress does not allow")
		}
		for _, e := range x {
			if err := noURLSource(e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := noURLSource(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// noDuplicateKeys refuses a JSON value with a key twice in one object, or
// nesting past maxClosedLLMDepth: a parser that keeps
// the first of two keys would read another request than the check did.
func noDuplicateKeys(body []byte) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	var walk func(depth int) error
	walk = func(depth int) error {
		if depth > maxClosedLLMDepth {
			return errors.New("the request body is nested too deep")
		}
		tok, err := dec.Token()
		if err != nil {
			return errors.New("the request body is not JSON")
		}
		d, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch d {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				key, ok := k.(string)
				if err != nil || !ok {
					return errors.New("the request body is not JSON")
				}
				if seen[key] {
					return fmt.Errorf("the request body has the key %q twice in one object", key)
				}
				seen[key] = true
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		}
		if _, err := dec.Token(); err != nil {
			return errors.New("the request body is not JSON")
		}
		return nil
	}
	// What follows the first value, json.Unmarshal refuses.
	return walk(0)
}
