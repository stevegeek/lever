package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// credWatch remembers whether the upstream refuses the credential every
// agent's model calls are paid with. The agents only show the refusal in
// their own terminals; this is how health and doctor learn of it.
//
// It lives in memory: after a broker start the next refused call sets it.
type credWatch struct {
	mu      sync.Mutex
	refused *ModelRefusal
	cred    [sha256.Size]byte // the credential refused
	okCred  [sha256.Size]byte // the last one that worked, at okAt
	okAt    time.Time
}

// ModelRefusal is the run of refused model calls since the last that worked.
type ModelRefusal struct {
	Status  int       `json:"status"` // the last answer: 401 or 403
	Revoked bool      `json:"revoked,omitempty"`
	Since   time.Time `json:"since"`
	Last    time.Time `json:"last"`
	Calls   int       `json:"calls"`
}

// credOKFor is how long after a call that worked a 403 is taken as the
// answer to that request and not to the credential: a model the account may
// not use gives one too, and one agent asking for it must not mark the
// credential refused.
const credOKFor = 5 * time.Minute

// maxRefusalBody bounds what is read of a refusal to find its cause.
const maxRefusalBody = 4 << 10

// observe takes one answer of the Messages API to a call sent with cred. It
// returns the refusal the answer starts, nil when it starts none.
func (c *credWatch) observe(cred string, resp *http.Response, now time.Time) *ModelRefusal {
	revoked := false
	switch s := resp.StatusCode; {
	case s >= 200 && s < 300:
	case s == http.StatusUnauthorized, s == http.StatusForbidden:
		revoked = saysRevoked(resp)
	default: // overload, a rate limit or a bad request says nothing of it
		return nil
	}
	sum := sha256.Sum256([]byte(cred))
	c.mu.Lock()
	defer c.mu.Unlock()
	if resp.StatusCode < 300 {
		c.okCred, c.okAt = sum, now
		if c.cred == sum {
			c.refused = nil
		}
		return nil
	}
	same := c.refused != nil && c.cred == sum
	if !same && resp.StatusCode == http.StatusForbidden && !revoked && c.okCred == sum && now.Sub(c.okAt) < credOKFor {
		return nil
	}
	if !same {
		c.refused, c.cred = &ModelRefusal{Since: now}, sum
	}
	c.refused.Status, c.refused.Revoked, c.refused.Last = resp.StatusCode, revoked, now
	c.refused.Calls++
	if same {
		return nil
	}
	r := *c.refused
	return &r
}

// current is the refusal of cred, nil when it is not refused. A credential
// replaced since the refusal has not been tried yet.
func (c *credWatch) current(cred string) *ModelRefusal {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refused == nil || c.cred != sha256.Sum256([]byte(cred)) {
		return nil
	}
	r := *c.refused
	return &r
}

// saysRevoked reads the start of the answer's body and puts it back.
func saysRevoked(resp *http.Response) bool {
	head, err := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody))
	rest := io.Reader(resp.Body)
	if err != nil {
		rest = errReader{err}
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), rest), resp.Body}
	return strings.Contains(strings.ToLower(string(head)), "revoked")
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// credCallKey carries a model call's caller and credential from the handler
// to ModifyResponse.
type credCallKey struct{}

type credCall struct{ agent, cred string }

// withCredCall marks a call to the Messages API. The other paths the proxy
// lets through (the model list) are left out: a subscription token may not
// have their scope.
func withCredCall(r *http.Request, agent, cred string) *http.Request {
	if !meteredPath(r.Method, r.URL.EscapedPath()) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), credCallKey{}, credCall{agent, cred}))
}

func (b *Broker) observeCredential(resp *http.Response) {
	c, ok := resp.Request.Context().Value(credCallKey{}).(credCall)
	if !ok {
		return
	}
	if r := b.cred.observe(c.cred, resp, time.Now()); r != nil {
		b.audit("llm", c.agent, "error", "the model API refuses the instance's credential (HTTP "+strconv.Itoa(r.Status)+")")
	}
}

// modelRefusal is what the upstream says of the credential in use now.
func (b *Broker) modelRefusal() *ModelRefusal {
	cred := string(b.apiKey)
	if b.oauthFile != "" {
		tok, err := ReadOAuthToken(b.oauthFile)
		if err != nil {
			return nil // the file is the fault, which its own check names
		}
		cred = tok
	}
	return b.cred.current(cred)
}
