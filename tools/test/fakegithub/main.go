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
	"regexp"
	"strings"
	"sync"
	"time"
)

var repoSeg = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type server struct {
	root string
	h    *cgi.Handler
	logf *os.File
	mu   sync.Mutex
	tok  map[string]string // token -> repository name (without owner)
	// prs are the pull requests the API made, by repository name and number,
	// guarded by pmu.
	pmu sync.Mutex
	prs map[string]map[int]map[string]any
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
	if strings.HasPrefix(r.URL.Path, "/repos/") {
		s.api(w, r)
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

// api is the little of GitHub's REST API that pr_open and pr_edit use: the
// repository, a branch, and pull requests kept in memory. A token must have
// been minted for the repository.
func (s *server) api(w http.ResponseWriter, r *http.Request) {
	p := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/repos/"), "/"), "/")
	if len(p) < 2 {
		http.NotFound(w, r)
		return
	}
	// The owner and the name are plain names: the repository path below is
	// built from them.
	for _, seg := range p[:2] {
		if seg == "." || seg == ".." || !repoSeg.MatchString(seg) {
			http.NotFound(w, r)
			return
		}
	}
	full, name := p[0]+"/"+p[1], p[1]
	tok := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token ")
	s.mu.Lock()
	repo, ok := s.tok[tok]
	s.mu.Unlock()
	if !ok || repo != name {
		s.record("refused", name, "api: token is not for this repository")
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	out := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	rest := p[2:]
	// The pull requests have their own lock: record takes s.mu.
	s.pmu.Lock()
	defer s.pmu.Unlock()
	if s.prs == nil {
		s.prs = map[string]map[int]map[string]any{}
	}
	if s.prs[name] == nil {
		s.prs[name] = map[int]map[string]any{}
	}
	repoJSON := map[string]any{"full_name": full}
	switch {
	case len(rest) == 0 && r.Method == http.MethodGet:
		out(200, map[string]any{"full_name": full, "default_branch": "main"})
	case len(rest) >= 4 && rest[0] == "git" && rest[1] == "ref" && rest[2] == "heads" && r.Method == http.MethodGet:
		branch := strings.Join(rest[3:], "/")
		b, err := exec.Command("git", "--git-dir", filepath.Join(s.root, full+".git"), "rev-parse", "--verify", "-q", "refs/heads/"+branch).Output()
		if err != nil {
			out(404, map[string]string{"message": "Not Found"})
			return
		}
		out(200, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"type": "commit", "sha": strings.TrimSpace(string(b))}})
	case len(rest) == 1 && rest[0] == "pulls" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for _, pr := range s.prs[name] {
			head := pr["head"].(map[string]any)
			if pr["state"] == r.URL.Query().Get("state") && (r.URL.Query().Get("head") == "" || r.URL.Query().Get("head") == p[0]+":"+head["ref"].(string)) {
				list = append(list, pr)
			}
		}
		out(200, list)
	case len(rest) == 1 && rest[0] == "pulls" && r.Method == http.MethodPost:
		var in struct{ Title, Body, Head, Base string }
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			out(422, map[string]string{"message": "bad body"})
			return
		}
		n := len(s.prs[name]) + 1
		s.prs[name][n] = map[string]any{"number": n, "state": "open", "merged": false, "draft": false, "title": in.Title, "body": in.Body,
			"html_url": fmt.Sprintf("http://%s/%s/pull/%d", r.Host, full, n),
			"user":     map[string]any{"login": "e2e-app[bot]", "id": 1, "type": "Bot"},
			"head":     map[string]any{"ref": in.Head, "sha": strings.Repeat("1", 40), "repo": repoJSON},
			"base":     map[string]any{"ref": in.Base, "sha": strings.Repeat("2", 40), "repo": repoJSON}}
		s.record("pr_open", name, fmt.Sprintf("#%d %s", n, in.Head))
		out(201, s.prs[name][n])
	case len(rest) == 2 && rest[0] == "pulls" && (r.Method == http.MethodGet || r.Method == http.MethodPatch):
		var n int
		fmt.Sscanf(rest[1], "%d", &n)
		pr, found := s.prs[name][n]
		if !found {
			out(404, map[string]string{"message": "Not Found"})
			return
		}
		if r.Method == http.MethodPatch {
			var in map[string]any
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				out(422, map[string]string{"message": "bad body"})
				return
			}
			keys := []string{}
			for k, v := range in {
				if k != "title" && k != "body" {
					s.record("refused", name, "pr patch with "+k)
					out(422, map[string]string{"message": "only title and body are changed here"})
					return
				}
				pr[k] = v
				keys = append(keys, k)
			}
			s.record("pr_edit", name, fmt.Sprintf("#%d %s", n, strings.Join(keys, ",")))
		}
		out(200, pr)
	default:
		http.NotFound(w, r)
	}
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
