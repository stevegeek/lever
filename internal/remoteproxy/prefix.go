package remoteproxy

import (
	"net/http"
	"strings"
)

// A front may publish an instance under a path (https://<host>/s/lab/) and
// strip it before it forwards. It then names the prefix in this header, so
// that lever can write its paths, above all the policy's, exactly. The page
// finds the prefix in its own address (chatui/base.js); when the two differ,
// the policy blocks the page's files and the document says so.
//
// The header is a hint about the sender's own page, never an identity or a
// permission: a forged one only breaks the page of whoever forged it.
const prefixHeader = "X-Forwarded-Prefix"

const maxPrefixLen = 200

// frontPrefix is the prefix r's front stripped, with no final slash, or ""
// for none (no header, an empty one, "/"). ok is false for a repeated or a
// malformed header, which ServeHTTP refuses. The grammar is base.js's: whole
// segments of [A-Za-z0-9._~-], none of them "." or "..". So prefix + "/lever/"
// is always a path, never another host, and cannot end a policy's source.
func frontPrefix(r *http.Request) (prefix string, ok bool) {
	vs := r.Header.Values(prefixHeader)
	if len(vs) == 0 {
		return "", true
	}
	if len(vs) > 1 || len(vs[0]) > maxPrefixLen {
		return "", false
	}
	p := strings.TrimSuffix(vs[0], "/")
	if p == "" {
		return "", true
	}
	rest, rooted := strings.CutPrefix(p, "/")
	if !rooted {
		return "", false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
		for _, c := range []byte(seg) {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '~', c == '-':
			default:
				return "", false
			}
		}
	}
	return p, true
}
