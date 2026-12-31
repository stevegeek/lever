package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
	sent    time.Time         // when the call that started the refusal was sent
}

// ModelRefusal is the run of refused model calls since the last that worked.
type ModelRefusal struct {
	Status  int       `json:"status"` // the last answer: 401 or 403
	Revoked bool      `json:"revoked,omitempty"`
	Since   time.Time `json:"since"`
	Last    time.Time `json:"last"`
	Calls   int       `json:"calls"`
}

// maxRefusalBody bounds what is read of a refusal to find its cause.
const maxRefusalBody = 4 << 10

// observe takes one answer of the Messages API to a call sent with cred at
// sent. It returns the refusal the answer starts, nil when it starts none.
//
// Any 401 counts. A 403 counts only when its message is about the
// credential: a model the account may not use gives one too, and one agent
// asking for it must not mark the credential refused.
func (c *credWatch) observe(cred string, sent time.Time, resp *http.Response, now time.Time) *ModelRefusal {
	revoked := false
	switch s := resp.StatusCode; {
	case s >= 200 && s < 300:
	case s == http.StatusUnauthorized, s == http.StatusForbidden:
		msg := refusalMessage(resp)
		revoked = strings.HasPrefix(msg, "oauth token has been revoked")
		if s == http.StatusForbidden && !revoked && !strings.HasPrefix(msg, "oauth authentication is currently not allowed") {
			return nil
		}
	default: // overload, a rate limit or a bad request says nothing of it
		return nil
	}
	sum := sha256.Sum256([]byte(cred))
	c.mu.Lock()
	defer c.mu.Unlock()
	same := c.refused != nil && c.cred == sum
	if resp.StatusCode < 300 {
		// One sent before the last refusal can have passed before the
		// credential was revoked.
		if same && sent.After(c.refused.Last) {
			c.refused = nil
		}
		return nil
	}
	if !same {
		if c.refused != nil && sent.Before(c.sent) {
			return nil // a late answer to the credential used before this one
		}
		c.refused, c.cred, c.sent = &ModelRefusal{Since: now}, sum, sent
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

// refusalMessage is the message of an error answer in lower case, "" when it
// has none. It reads the start of the body and puts it back.
func refusalMessage(resp *http.Response) string {
	head, err := io.ReadAll(io.LimitReader(resp.Body, maxRefusalBody))
	rest := io.Reader(resp.Body)
	if err != nil {
		rest = errReader{err}
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), rest), resp.Body}
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.NewDecoder(bytes.NewReader(head)).Decode(&e) != nil {
		return ""
	}
	return strings.ToLower(e.Error.Message)
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// credCallKey carries a model call's caller, credential and time from the
// handler to ModifyResponse.
type credCallKey struct{}

type credCall struct {
	agent, cred string
	sent        time.Time
}

// withCredCall marks a call to the Messages API. The other paths the proxy
// lets through (the model list) are left out: a subscription token may not
// have their scope.
func withCredCall(r *http.Request, agent, cred string) *http.Request {
	if !meteredPath(r.Method, r.URL.EscapedPath()) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), credCallKey{}, credCall{agent, cred, time.Now()}))
}

func (b *Broker) observeCredential(resp *http.Response) {
	c, ok := resp.Request.Context().Value(credCallKey{}).(credCall)
	if !ok {
		return
	}
	if r := b.cred.observe(c.cred, c.sent, resp, time.Now()); r != nil {
		b.audit("llm", c.agent, "error", "the model API refuses the instance's credential (HTTP "+strconv.Itoa(r.Status)+")")
	}
}

// showsRefusal reports whether agent stands for the instance's refused
// credential on the page and in notifications: the manager alone does, so
// one refusal is told of once.
func (b *Broker) showsRefusal(agent string) bool {
	return agent == b.managerSlug && b.modelRefusal() != nil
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
