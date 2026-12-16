package chatserver

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/msgstore"
)

// The admin web page (T2031): the operator's page for a central server, on its
// own loopback listener (admin_listen in chat-server.yaml; off by default). It
// is a thin client of the same admin routes `lever chat admin` uses, signed in
// with a token the server makes at its first start (<state>/admin-token, 0600).
//
// The listener is loopback only, plain HTTP: reach it from another machine
// through an SSH tunnel. The token is sent as a bearer header (never a
// cookie), so no other page can make the browser act for the operator; the
// Host and Origin headers are checked as well, against a page that a name
// resolving to 127.0.0.1 could load. Everything an instance wrote about
// itself is shown as text, never as markup.

//go:embed adminweb
var adminWebFS embed.FS

// AdminTokenFile is the token's name in the state directory.
const AdminTokenFile = "admin-token"

// adminTokenBytes is the token's size before hex.
const adminTokenBytes = 32

// maxTokenFails is how many wrong tokens a minute are answered before every
// request is refused for the rest of it.
const maxTokenFails = 10

// AdminTokenPath is where the server keeps the admin web page's token.
func AdminTokenPath(stateDir string) string { return filepath.Join(stateDir, AdminTokenFile) }

// ReadAdminToken reads the token the server made.
func ReadAdminToken(stateDir string) (string, error) {
	b, err := fsutil.ReadRegularFile(AdminTokenPath(stateDir), 256)
	if err != nil {
		return "", fmt.Errorf("chatserver: the admin token: %w", err)
	}
	t := strings.TrimSpace(string(b))
	if len(t) != 2*adminTokenBytes {
		return "", errors.New("chatserver: the admin token file is not one this server wrote")
	}
	return t, nil
}

// ensureAdminToken makes the token when it is missing and reads it back;
// the file is 0600 and a wrong mode is not trusted.
func ensureAdminToken(stateDir string) (string, error) {
	p := AdminTokenPath(stateDir)
	if fi, err := os.Lstat(p); err == nil {
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
			return "", fmt.Errorf("chatserver: %s must be a regular file with mode 0600", p)
		}
		return ReadAdminToken(stateDir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("chatserver: %w", err)
	}
	var raw [adminTokenBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	t := hex.EncodeToString(raw[:])
	if err := fsutil.WriteFileAtomic(p, []byte(t+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("chatserver: %w", err)
	}
	return t, nil
}

// loopbackAddr refuses an admin_listen address that is not a loopback IP and
// a port: the page has no TLS.
func loopbackAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return fmt.Errorf("chatserver: admin_listen %q must be <loopback ip>:<port>", addr)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("chatserver: admin_listen %q must be a loopback address (127.0.0.1 or ::1): the page has no TLS; reach it from elsewhere through an SSH tunnel", addr)
	}
	return nil
}

type adminWeb struct {
	ln    net.Listener
	token string
	hosts map[string]bool // Host header values that name this listener

	mu      sync.Mutex
	failMin int64
	fails   int
}

func listenAdminWeb(addr, stateDir string) (*adminWeb, error) {
	if err := loopbackAddr(addr); err != nil {
		return nil, err
	}
	tok, err := ensureAdminToken(stateDir)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("chatserver: admin_listen: %w", err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	w := &adminWeb{ln: ln, token: tok, hosts: map[string]bool{}}
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
		w.hosts[h+":"+port] = true
	}
	return w, nil
}

// Addr is the address the admin web page is on.
func (s *Server) AdminWebAddr() net.Addr {
	if s.web == nil {
		return nil
	}
	return s.web.ln.Addr()
}

func (w *adminWeb) tokenFailed(now time.Time) (limited bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if m := now.Unix() / 60; m != w.failMin {
		w.failMin, w.fails = m, 0
	}
	w.fails++
	return w.fails > maxTokenFails
}

// handler serves the page and, behind the token, the admin routes.
func (s *Server) webHandler() http.Handler {
	w := s.web
	api := s.adminHandler()
	static, _ := fs.Sub(adminWebFS, "adminweb")
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		h := rw.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if !w.hosts[r.Host] {
			http.Error(rw, "wrong host", http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/admin/v1/") {
			if o := r.Header.Get("Origin"); o != "" {
				if u, err := url.Parse(o); err != nil || u.Scheme != "http" || u.Host != r.Host {
					refuse(rw, http.StatusForbidden, WordForbidden, "another origin")
					return
				}
			}
			// The right token always passes (a page of another site, or another
			// local user, cannot lock the operator out by guessing); only a
			// request that carries a wrong token counts toward the limit, and a
			// request with none counts for nothing.
			hdr := r.Header.Get("Authorization")
			got := strings.TrimPrefix(hdr, "Bearer ")
			if hdr != "" && got != hdr && subtle.ConstantTimeCompare([]byte(got), []byte(w.token)) == 1 {
				api.ServeHTTP(rw, r)
				return
			}
			now := s.now()
			if hdr == "" {
				refuse(rw, http.StatusUnauthorized, WordUnauthenticated, "the token is missing")
				return
			}
			if w.tokenFailed(now) {
				refuse(rw, http.StatusTooManyRequests, WordQuota, "too many wrong tokens; wait a minute")
				return
			}
			refuse(rw, http.StatusUnauthorized, WordUnauthenticated, "the token is wrong")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		files.ServeHTTP(rw, r)
	})
}

// Messages is a page of a shared room's messages, for the operator.
func (s *Server) adminMessages(rw http.ResponseWriter, r *http.Request) {
	if !noBody(rw, r) {
		return
	}
	q := r.URL.Query()
	room := q.Get("room")
	q.Del("room")
	if s.book == nil {
		refuse(rw, http.StatusNotFound, WordNotFound, "no shared rooms")
		return
	}
	if _, ok := s.book.get(room); !ok {
		refuse(rw, http.StatusNotFound, WordNotFound, ErrNoRoom.Error())
		return
	}
	u := *r.URL
	u.RawQuery = q.Encode()
	before, after, limit, ok := pageQuery(&u)
	if !ok {
		refuse(rw, http.StatusBadRequest, WordBadRequest, "the query takes room, before, after and limit, each once")
		return
	}
	msgs, more, err := s.sharedT.store.Page(room, before, after, limit)
	if err != nil {
		storeErr(rw, "messages", err)
		return
	}
	msgs, trimmed := trimPage(msgs, after != 0 && before == 0)
	if msgs == nil {
		msgs = []msgstore.Message{}
	}
	writeJSON(rw, Page{Messages: msgs, More: more || trimmed})
}

// activity is each served instance's use of its quota in the last hour and
// the size of its store.
func (s *Server) activity() []AdminActivity {
	now := s.now()
	minute := now.Unix() / 60
	s.tenantsMu.RLock()
	list := make(map[string]*tenant, len(s.tenants))
	for id, t := range s.tenants {
		list[id] = t
	}
	s.tenantsMu.RUnlock()
	out := []AdminActivity{}
	for id, t := range list {
		a := AdminActivity{Instance: id}
		t.mu.Lock()
		for _, b := range t.buckets {
			if b.minute > minute-60 && b.minute <= minute {
				a.Posts += b.posts
				a.Bytes += b.bytes
			}
		}
		t.mu.Unlock()
		if rooms, bytes, err := t.store.Usage(); err == nil {
			a.Rooms, a.Store = rooms, bytes
		}
		out = append(out, a)
	}
	return out
}
