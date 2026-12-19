// Command fakegithub is a TEST-ONLY stand-in for GitHub for lever's stack e2e:
// the App installation-token endpoint and git's smart HTTP protocol over bare
// repositories. lever-tool-github reaches it only when built with the
// e2estub tag and started with -e2e-github-api and -e2e-github-web.
// A token it mints names one repository; a git request with a token for
// another is refused, as GitHub does. Never part of a release
// (.goreleaser.yaml builds ./cmd/* only).
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type server struct {
	root string
	h    *cgi.Handler
	logf *os.File
	mu   sync.Mutex
	tok  map[string]string // token -> repository name (without owner)
}

func (s *server) record(kind, repo, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(map[string]string{"at": time.Now().UTC().Format(time.RFC3339), "kind": kind, "repo": repo, "detail": detail})
	s.logf.Write(append(b, '\n'))
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens") && r.Method == http.MethodPost {
		var body struct {
			Repositories []string          `json:"repositories"`
			Permissions  map[string]string `json:"permissions"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Repositories) != 1 {
			http.Error(w, `{"message":"one repository"}`, http.StatusUnprocessableEntity)
			return
		}
		raw := make([]byte, 16)
		rand.Read(raw)
		tok := "ghs_" + hex.EncodeToString(raw)
		s.mu.Lock()
		s.tok[tok] = body.Repositories[0]
		s.mu.Unlock()
		perms, _ := json.Marshal(body.Permissions)
		s.record("mint", body.Repositories[0], string(perms))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"token": tok, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
		return
	}
	// git: /owner/name.git/...
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if len(parts) < 3 {
		http.NotFound(w, r)
		return
	}
	// GitHub serves /owner/name and /owner/name.git alike.
	if !strings.HasSuffix(parts[1], ".git") {
		parts[1] += ".git"
		r.URL.Path = "/" + strings.Join(parts, "/")
	}
	name := strings.TrimSuffix(parts[1], ".git")
	_, pass, ok := r.BasicAuth()
	s.mu.Lock()
	repo, minted := s.tok[pass]
	s.mu.Unlock()
	if !ok || !minted {
		w.Header().Set("WWW-Authenticate", `Basic realm="fakegithub"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return
	}
	if repo != name {
		s.record("refused", name, "token is for "+repo)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/git-receive-pack") && r.Method == http.MethodPost {
		s.record("push", name, "")
	} else if strings.HasSuffix(r.URL.Path, "/git-upload-pack") && r.Method == http.MethodPost {
		s.record("fetch", name, "")
	}
	s.h.ServeHTTP(w, r)
}

func git(dir string, args ...string) error {
	cmd := exec.Command("git", append([]string{"-c", "credential.helper="}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.invalid", "GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %v: %v\n%s", args, err, out)
	}
	return nil
}

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "address")
	root := flag.String("root", "", "directory of owner/name.git bare repositories (made here)")
	repos := flag.String("repos", "", "comma list of owner/name to create, each with one commit on main")
	logPath := flag.String("log", "", "JSON lines of mints, pushes, fetches and refusals")
	portFile := flag.String("port-file", "", "write the listening address here")
	flag.Parse()
	if *root == "" || *logPath == "" {
		log.Fatal("-root and -log are required")
	}
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		log.Fatal(err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	for _, repo := range strings.Split(*repos, ",") {
		if repo == "" {
			continue
		}
		bare := filepath.Join(*root, repo+".git")
		must(os.MkdirAll(filepath.Dir(bare), 0o755))
		must(git(*root, "init", "--bare", "-b", "main", bare))
		must(git(bare, "config", "http.receivepack", "true"))
		must(git(bare, "config", "receive.fsckObjects", "true"))
		must(git(bare, "config", "receive.denyNonFastForwards", "true"))
		work, err := os.MkdirTemp("", "fakegh-")
		must(err)
		must(git(work, "init", "-b", "main"))
		must(os.WriteFile(filepath.Join(work, "README"), []byte(repo+"\n"), 0o644))
		must(git(work, "add", "."))
		must(git(work, "commit", "-m", "init"))
		must(git(work, "push", bare, "main"))
		os.RemoveAll(work)
	}
	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	must(err)
	s := &server{root: *root, logf: lf, tok: map[string]string{},
		h: &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + *root, "GIT_HTTP_EXPORT_ALL=1"}}}
	ln, err := net.Listen("tcp", *listen)
	must(err)
	if *portFile != "" {
		must(os.WriteFile(*portFile, []byte(ln.Addr().String()), 0o600))
	}
	log.Fatal(http.Serve(ln, s))
}

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
