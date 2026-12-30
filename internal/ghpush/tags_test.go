package ghpush

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestTagsNewestFirst(t *testing.T) {
	f := newFakeGH(t)
	// As GitHub lists them: by name, so alpha.9 before alpha.12.
	f.tags = []string{"v2.0.0-alpha.9", "v2.0.0-alpha.12", "v2.0.0-alpha.1", "v1.10.0", "v1.9.0", "nightly", "archive"}
	o, tk, logBuf := newOps(t, f)
	res, err := o.Tags(context.Background(), "mgr", repo, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tag := range res.Tags {
		names = append(names, tag.Name)
		if tag.SHA != shaMain {
			t.Fatalf("%+v", tag)
		}
	}
	if got := strings.Join(names, " "); got != "v2.0.0-alpha.12 v2.0.0-alpha.9 v2.0.0-alpha.1 v1.10.0 v1.9.0 nightly archive" || !res.OK || res.Total != 7 || res.Truncated {
		t.Fatalf("%s %+v", got, res)
	}
	if len(tk.calls) != 1 || !maps.Equal(tk.calls[0].perms, Permissions{"contents": "read"}) {
		t.Fatalf("token asked with %+v, want contents: read only", tk.calls)
	}
	if log := logBuf.String(); !strings.Contains(log, "github.tags") || !strings.Contains(log, "decision=allow") {
		t.Fatalf("audit: %s", log)
	}
	if res, err = o.Tags(context.Background(), "mgr", repo, "2"); err != nil || len(res.Tags) != 2 || res.Total != 7 || res.Tags[0].Name != "v2.0.0-alpha.12" {
		t.Fatalf("%+v %v", res, err)
	}
	f.tags = nil
	if res, err = o.Tags(context.Background(), "mgr", repo, ""); err != nil || res.Tags == nil || len(res.Tags) != 0 {
		t.Fatalf("no tags: %+v %v", res, err)
	}
}

// Every page counts: the newest version may be on the last one.
func TestTagsReadsEveryPageUpToItsBound(t *testing.T) {
	f := newFakeGH(t)
	for i := range 250 {
		f.tags = append(f.tags, fmt.Sprintf("v0.%d.0", i))
	}
	o, _, _ := newOps(t, f)
	res, err := o.Tags(context.Background(), "mgr", repo, "1")
	if err != nil || res.Total != 250 || res.Tags[0].Name != "v0.249.0" || res.Truncated {
		t.Fatalf("%+v %v", res, err)
	}
	for i := 250; i < maxTagPages*100+1; i++ {
		f.tags = append(f.tags, fmt.Sprintf("v0.%d.0", i))
	}
	if res, err = o.Tags(context.Background(), "mgr", repo, ""); err != nil || !res.Truncated || res.Total != maxTagPages*100 || len(res.Tags) != tagsDefault {
		t.Fatalf("%d %v %v", res.Total, res.Truncated, err)
	}
}

func TestTagsRefusals(t *testing.T) {
	o, tk, _ := newOps(t, newFakeGH(t))
	_, err := o.Tags(context.Background(), "mgr", "other/repo", "")
	wantErr(t, err, "is not one this tool")
	for _, l := range []string{"0", "101", "x"} {
		_, err = o.Tags(context.Background(), "mgr", repo, l)
		wantErr(t, err, "want 1-100")
	}
	if len(tk.calls) != 0 {
		t.Fatalf("a token was minted for a refused call: %+v", tk.calls)
	}
}
