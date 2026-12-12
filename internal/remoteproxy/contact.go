package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// The contact fence.
//
// A contact-tier login may only chat, and only through lever's chat page:
// its chats are the broker's (chatapi.go), which decides which agents it
// may reach. Of the hub, a contact gets only the static web assets; a page
// navigation goes to /lever/chat, and everything else is refused before the
// hub sees it and audited as deny-contact.

// DecisionDenyContact audits a request the contact fence refused.
const DecisionDenyContact Decision = "deny-contact"

// fenceContact reports whether a contact's request (one the chat page did
// not claim) may go on to the hub, or answers it itself.
func (g *gate) fenceContact(w http.ResponseWriter, r *http.Request, line *AuditLine) bool {
	p, m := r.URL.Path, r.Method
	read := m == http.MethodGet || m == http.MethodHead
	if read && isStaticAsset(p) {
		return true
	}
	if read && g.chat != nil && !strings.HasPrefix(p, "/api/") && !strings.HasPrefix(p, "/auth/") && p != "/events" {
		// Fixed target: nothing of the request in Location.
		line.Decision, line.Status = DecisionAllow, http.StatusFound
		g.audit(*line)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Location", chatPagePath)
		w.WriteHeader(http.StatusFound)
		return false
	}
	g.deny(w, line, http.StatusForbidden, DecisionDenyContact, "a contact may only chat with its agents")
	return false
}

// contactRootFiles are the web UI's own root files; any other root path would
// get the SPA shell.
var contactRootFiles = []string{
	"/favicon.svg", "/scion-notification-icon.png", "/favicon.ico", "/manifest.webmanifest",
	"/apple-touch-icon.png", "/icon-192.png", "/icon-512.png", "/icon-maskable-512.png",
}

func isStaticAsset(p string) bool {
	return strings.HasPrefix(p, "/assets/") || strings.HasPrefix(p, "/shoelace/") || slices.Contains(contactRootFiles, p)
}

var errNoUserID = errors.New("the hub named no user id")

// errSessionUnknown: the hub answered with a 401 or a redirect to its login.
var errSessionUnknown = errors.New("the hub does not know this session")

func hubWhoAmI(cfg Config) func(ctx context.Context, cookie string) (string, error) {
	// No redirect is followed: the hub answers an unknown session with one.
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
	if cfg.DialContext != nil {
		client.Transport = jailTransport(cfg.DialContext)
	}
	return func(ctx context.Context, cookie string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Target.JoinPath("/api/v1/auth/me").String(), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Cookie", sessionCookieName+"="+cookie)
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return "", errSessionUnknown
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("hub /api/v1/auth/me: HTTP %d", resp.StatusCode)
		}
		var me struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&me); err != nil {
			return "", err
		}
		if me.ID == "" {
			return "", errNoUserID
		}
		return me.ID, nil
	}
}

// HubDoer is a hubapi.Doer over the proxy's route to the hub with the remote
// PAT, the controller's read-only token: it sends GET only, so even a wider
// token could not act through it.
type HubDoer struct {
	Target      *url.URL
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
	Token       func() (string, error)
	client      *http.Client
	once        sync.Once
}

func (d *HubDoer) Do(ctx context.Context, method, p string) (int, []byte, error) {
	if method != http.MethodGet {
		return 0, nil, fmt.Errorf("remoteproxy: the remote PAT is sent with GET only, not %s", method)
	}
	d.once.Do(func() {
		d.client = &http.Client{Timeout: 15 * time.Second}
		if d.DialContext != nil {
			d.client.Transport = jailTransport(d.DialContext)
		}
	})
	u, err := d.Target.Parse(p)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return 0, nil, err
	}
	tok, err := d.Token()
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, b, err
}
