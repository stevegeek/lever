package ghpush

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

// OpTags lists a repository's tags; it changes nothing.
const OpTags = "tags"

const (
	tagsDefault = 20
	tagsMax     = 100
)

type Tag struct {
	Name string `json:"name"`
	SHA  string `json:"sha"` // the commit, for an annotated tag too
}

type TagsResult struct {
	OK    bool   `json:"ok"`
	Repo  string `json:"repo"`
	Tags  []Tag  `json:"tags"`
	Total int    `json:"total"` // the tags read, of which Tags is the first part
	// Truncated: lever read as many tags as it reads at most, so there may be
	// others, a newer one among them.
	Truncated bool `json:"truncated,omitempty"`
}

type ghTag struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}

// ValidateTagsLimit reads tags' limit: empty is the default.
func ValidateTagsLimit(s string) (int, error) {
	if s == "" {
		return tagsDefault, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > tagsMax {
		return 0, fmt.Errorf("limit %q: want 1-%d", s, tagsMax)
	}
	return n, nil
}

// Tags lists the newest tags of repo. GitHub lists tags by name, where
// v1.0.0-alpha.9 comes before v1.0.0-alpha.12, so all are read and ordered
// here: semantic versions first, the highest first, then the others in
// GitHub's order.
func (o *Ops) Tags(ctx context.Context, caller, repo, limit string) (res TagsResult, err error) {
	defer func() {
		o.audit(OpTags, err, "caller", caller, "repo", repo, "tags", len(res.Tags))
	}()
	n, err := ValidateTagsLimit(limit)
	if err != nil {
		return res, err
	}
	ctx, cancel, tok, err := o.begin(ctx, OpTags, repo)
	defer cancel()
	if err != nil {
		return res, err
	}
	all, more, err := o.listTags(ctx, tok, repo)
	if err != nil {
		return res, err
	}
	type version struct {
		ghTag
		v semver
	}
	var versions []version
	var others []ghTag
	for _, t := range all {
		if v, err := parseSemver(t.Name); err == nil {
			versions = append(versions, version{t, v})
		} else {
			others = append(others, t)
		}
	}
	slices.SortStableFunc(versions, func(a, b version) int { return compareSemver(b.v, a.v) })
	res = TagsResult{OK: true, Repo: repo, Tags: []Tag{}, Total: len(all), Truncated: more}
	add := func(t ghTag) {
		if len(res.Tags) < n {
			res.Tags = append(res.Tags, Tag{Name: label(t.Name), SHA: label(t.Commit.SHA)})
		}
	}
	for _, t := range versions {
		add(t.ghTag)
	}
	for _, t := range others {
		add(t)
	}
	return res, nil
}

// listTags reads the repository's tags, at most maxTagPages pages; more says
// that all of those were full, so there may be others.
func (o *Ops) listTags(ctx context.Context, tok, repo string) (all []ghTag, more bool, err error) {
	for page := 1; page <= maxTagPages; page++ {
		var tags []ghTag
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := o.API.do(ctx, tok, http.MethodGet, "/repos/"+repo+"/tags?"+q.Encode(), nil, &tags); err != nil {
			return nil, false, fmt.Errorf("list tags: %w", err)
		}
		all = append(all, tags...)
		if len(tags) < 100 {
			return all, false, nil
		}
	}
	return all, true, nil
}
