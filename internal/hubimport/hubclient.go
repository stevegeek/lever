package hubimport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// Hub is where the import reads the hub: its base URL as dialled from the
// host, and the dial that reaches it (JailDial; nil uses the default dialer).
type Hub struct {
	Target      *url.URL
	DialContext func(ctx context.Context, network, addr string) (net.Conn, error)
}

// jailTransport is http.Transport with the dial replaced.
func jailTransport(dial func(ctx context.Context, network, addr string) (net.Conn, error)) *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dial
	// An HTTP_PROXY must never send hub traffic, with the session, off the host.
	t.Proxy = nil
	t.ResponseHeaderTimeout = 45 * time.Second
	return t
}

var errNoUserID = errors.New("the hub named no user id")

// errSessionUnknown: the hub answered with a 401 or a redirect to its login.
var errSessionUnknown = errors.New("the hub does not know this session")

func hubWhoAmI(hub Hub) func(ctx context.Context, cookie string) (string, error) {
	// No redirect is followed: the hub answers an unknown session with one.
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect}
	if hub.DialContext != nil {
		client.Transport = jailTransport(hub.DialContext)
	}
	return func(ctx context.Context, cookie string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.Target.JoinPath("/api/v1/auth/me").String(), nil)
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
