package ghpush

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stevegeek/lever/v2/internal/fsutil"
)

// OpFetch hands the agent a branch from GitHub as a git bundle: the read side
// of push. The agent can then merge GitHub's default branch (or a branch someone else
// pushed) and resolve conflicts itself, without ever holding a credential.
const OpFetch = "fetch"

// FetchResult is what fetch returns.
type FetchResult struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
	Bundle string `json:"bundle"` // path in the container
	Bytes  int64  `json:"bytes"`
	// Base is the commit the bundle needs in the importing clone; "" for a
	// full bundle.
	Base  string `json:"base,omitempty"`
	Usage string `json:"usage"`
}

// Fetch fetches refs/heads/<branch> from GitHub with a contents: read token
// and writes it as a bundle (one ref, refs/heads/<branch>) to
// BundleDir/<bundle> in the tree, replacing any file of that name. have ""
// gives the whole history. have, a commit the caller's clone holds, gives only
// what the branch adds to it; it must be in the branch's history, and must not
// be its head (git makes no empty bundle: the answer then names no file). The
// GitHub objects land only in a per-call repo borrowing the mirror's objects;
// the shared mirror still receives only the default branch.
func (p *Pusher) Fetch(ctx context.Context, caller, repo, branch, bundle, have string) (res FetchResult, err error) {
	defer func() {
		decision, detail := "allow", ""
		if err != nil {
			decision, detail = "deny", err.Error()
		}
		p.Log.Info("github.fetch", "caller", caller, "repo", repo, "branch", branch, "bundle", bundle,
			"base", res.Base, "sha", res.SHA, "bytes", res.Bytes, "decision", decision, "detail", detail)
		if err != nil {
			err = p.hidePaths(err, workspaceOf(ctx))
		}
	}()
	if p.Scoped == nil {
		return FetchResult{}, errors.New("fetch is not configured (no scoped token source)")
	}
	if err := ValidateRepo(repo, p.Repos); err != nil {
		return FetchResult{}, err
	}
	if err := ValidateFetchBranch(branch); err != nil {
		return FetchResult{}, err
	}
	if err := ValidateBundleName(bundle); err != nil {
		return FetchResult{}, err
	}
	if err := ValidateHave(have); err != nil {
		return FetchResult{}, err
	}
	if p.Deadline > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.Deadline)
		defer cancel()
	}
	unlock, err := p.lock(ctx, repo)
	if err != nil {
		return FetchResult{}, err
	}
	defer unlock()

	tmp, err := os.MkdirTemp(filepath.Join(p.State, "tmp"), "fetch-")
	if err != nil {
		return FetchResult{}, fmt.Errorf("temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	mirror, err := p.ensureMirror(ctx, repo)
	if err != nil {
		return FetchResult{}, err
	}
	token, err := p.Scoped.TokenFor(ctx, repo, OpPermissions[OpFetch])
	if err != nil {
		return FetchResult{}, err
	}
	remote := p.BaseURL + "/" + repo
	auth := &Auth{BaseURL: p.BaseURL, Token: token}
	if _, err := p.refreshMirror(ctx, mirror, remote, auth); err != nil {
		return FetchResult{}, err
	}
	work, err := p.newWorkRepo(ctx, tmp, mirror)
	if err != nil {
		return FetchResult{}, err
	}
	ref := "refs/heads/" + branch
	if _, err := p.Git.Run(ctx, work, RunOpts{GitDir: work, Auth: auth}, "fetch", "--no-tags", "--no-write-fetch-head", remote, "+"+ref+":"+ref); err != nil {
		if strings.Contains(err.Error(), "couldn't find remote ref") {
			return FetchResult{}, fmt.Errorf("branch %q does not exist on %s", branch, repo)
		}
		return FetchResult{}, fmt.Errorf("fetch %s: %w", branch, err)
	}
	sha, err := p.Git.Run(ctx, work, RunOpts{GitDir: work}, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetched head is not a commit: %w", err)
	}
	sha = strings.TrimSpace(sha)
	revs := []string{ref}
	if have != "" {
		if have == sha {
			// An older bundle of that name would move the caller's branch
			// back when imported again.
			root, rel, err := p.bundleAt(ctx, bundle)
			if err != nil {
				return FetchResult{}, err
			}
			if err := fsutil.RemoveInTreeNoLinks(root, rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return FetchResult{}, fmt.Errorf("remove the old bundle %s: %w", bundle, err)
			}
			return FetchResult{Repo: repo, Branch: branch, SHA: sha, Base: have, Usage: fmt.Sprintf("git update-ref refs/remotes/origin/%s %s", branch, sha)}, nil
		}
		// One answer for a commit that is unknown and for one elsewhere in the
		// repository, so a fetch does not tell which commits exist.
		if _, err := p.Git.Run(ctx, work, RunOpts{GitDir: work}, "merge-base", "--is-ancestor", have, ref); err != nil {
			if ctx.Err() != nil {
				return FetchResult{}, ctx.Err()
			}
			return FetchResult{}, fmt.Errorf("have %s is not in the history of %s (the branch is behind it, or was rewritten); name an older commit, or leave have out for the whole history", have, branch)
		}
		revs = append(revs, "^"+have)
	}
	// Estimate before building: the bundle packs the branch's whole history,
	// so a branch over the cap would otherwise fill the state disk first.
	// The estimate is charged to the caller's budget up front, refused or
	// not, so repeating a doomed fetch is not free. With have it can be far
	// too low (an object kept as a difference from one the bundle leaves out is
	// written whole), so the rest is charged once the size is known.
	est, err := p.Git.Run(ctx, work, RunOpts{GitDir: work}, append([]string{"rev-list", "--objects", "--disk-usage"}, revs...)...)
	if err != nil {
		return FetchResult{}, fmt.Errorf("size of %s: %w", branch, err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(est), 10, 64)
	if err != nil || size < 0 {
		return FetchResult{}, fmt.Errorf("size of %s: unreadable estimate", branch)
	}
	if err := p.charge(caller, min(size, p.MaxBundle)); err != nil {
		return FetchResult{}, err
	}
	if size > p.MaxBundle {
		return FetchResult{}, fmt.Errorf("%s holds about %d bytes of history, over the %d byte cap; %s", branch, size, p.MaxBundle, overCapHint(have))
	}
	out := filepath.Join(tmp, "out.bundle")
	if _, err := p.Git.Run(ctx, work, RunOpts{GitDir: work}, append([]string{"bundle", "create", "--quiet", out}, revs...)...); err != nil {
		return FetchResult{}, fmt.Errorf("bundle create: %w", err)
	}
	fi, err := os.Stat(out)
	if err != nil {
		return FetchResult{}, err
	}
	if more := min(fi.Size(), p.MaxBundle) - size; more > 0 {
		if err := p.charge(caller, more); err != nil {
			return FetchResult{}, err
		}
	}
	if fi.Size() > p.MaxBundle {
		return FetchResult{}, fmt.Errorf("bundle of %s is %d bytes, over the %d byte cap", branch, fi.Size(), p.MaxBundle)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return FetchResult{}, err
	}
	// Renamed over whatever the agent left at that name, never opened: a
	// planted link or FIFO cannot redirect the write.
	root, rel, err := p.bundleAt(ctx, bundle)
	if err != nil {
		return FetchResult{}, err
	}
	if err := fsutil.ReplaceInTreeNoLinks(root, rel, data, 0o755, 0o644); err != nil {
		return FetchResult{}, fmt.Errorf("write bundle %s: %w", bundle, err)
	}
	dst := "/workspace/" + BundleDir + "/" + bundle
	return FetchResult{
		Repo: repo, Branch: branch, SHA: sha, Base: have, Bundle: dst, Bytes: fi.Size(),
		// "+": GitHub's branch may have been rewritten since the last fetch.
		Usage: fmt.Sprintf("git fetch %s +%s:refs/remotes/origin/%s", dst, ref, branch),
	}, nil
}

func overCapHint(have string) string {
	if have != "" {
		return "name a newer commit in have, or fetch a branch between them first"
	}
	return "name a commit you have in have to get only what is new"
}

// ValidateHave accepts "" or a full commit id.
func ValidateHave(have string) error {
	if have != "" && !shaRE.MatchString(have) {
		return errors.New("have must be a full commit id (40 or 64 lowercase hex digits), or left out")
	}
	return nil
}

// ValidateFetchBranch accepts any branch name a push could make, plus main
// and the like: reading needs no prefix.
func ValidateFetchBranch(b string) error {
	switch {
	case len(b) == 0 || len(b) > 200:
		return fmt.Errorf("branch name must be 1-200 characters")
	case !branchRE.MatchString(b):
		return fmt.Errorf("branch %q: only letters, digits, '.', '_', '-' and '/' are allowed", b)
	case strings.Contains(b, ".."):
		return fmt.Errorf("branch %q must not contain '..'", b)
	case b == "HEAD":
		return fmt.Errorf("branch %q: name a branch", b)
	}
	for _, c := range strings.Split(b, "/") {
		if c == "" || strings.HasPrefix(c, ".") || strings.HasPrefix(c, "-") || strings.HasSuffix(c, ".") || strings.HasSuffix(c, ".lock") {
			return fmt.Errorf("branch %q has an invalid path component %q", b, c)
		}
	}
	return nil
}
