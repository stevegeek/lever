package projectmarker

import (
	"os/exec"
	"strings"
	"testing"
)

func TestProjectConfigsEntry(t *testing.T) {
	for _, tc := range []struct{ ws, id, want string }{
		// scion's ShortUUID drops the dashes, then keeps eight characters.
		{"/lever", "c857bb16-0000-4000-8000-000000000000", "lever__c857bb16"},
		{"/lever/", "ab-cd-ef-gh-ij", "lever__abcdefgh"},
		{"/w/my-app", "short", "my-app__short"},
	} {
		if got, err := ProjectConfigsEntry(tc.ws, tc.id); err != nil || got != tc.want {
			t.Errorf("ProjectConfigsEntry(%q, %q) = %q, %v; want %q", tc.ws, tc.id, got, err, tc.want)
		}
	}
	for _, id := range []string{"", "-x", "../x", "a/b", "a b", strings.Repeat("a", 129), "café"} {
		if got, err := ProjectConfigsEntry("/lever", id); err == nil {
			t.Errorf("ProjectConfigsEntry accepted ID %q: %q", id, got)
		}
	}
}

// Only a base name scion's Slugify keeps as it is gives a slug.
func TestProjectSlug(t *testing.T) {
	for _, ws := range []string{"/lever", "/a/b-c", "/x/a1-b2-c3", "/" + strings.Repeat("a", 63)} {
		if _, err := ProjectSlug(ws); err != nil {
			t.Errorf("ProjectSlug(%q): %v", ws, err)
		}
	}
	for _, ws := range []string{"/", "/Lever", "/a_b", "/a__b", "/-a", "/a-", "/a--b", "/a.b", "/café", "/" + strings.Repeat("a", 64)} {
		if s, err := ProjectSlug(ws); err == nil {
			t.Errorf("ProjectSlug(%q) = %q, want an error", ws, s)
		}
	}
}

// lever_project_slug, which the jail scripts use, agrees with ProjectSlug.
func TestProjectShellSlugAgrees(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	for _, ws := range []string{"/lever", "/lever/", "/a/b-c", "/" + strings.Repeat("a", 63), "/" + strings.Repeat("a", 64),
		"/", "/Lever", "/a_b", "/a__b", "/-a", "/a-", "/a--b", "/a.b", "/café", "/a b"} {
		cmd := exec.Command("bash", "-c", ProjectShell+`lever_project_slug "$1"`, "_", ws)
		cmd.Env = []string{"LC_ALL=C.UTF-8"}
		out, err := cmd.Output()
		got := strings.TrimSuffix(string(out), "\n")
		want, werr := ProjectSlug(ws)
		if (err == nil) != (werr == nil) || err == nil && got != want {
			t.Errorf("%q: shell %q (%v), Go %q (%v)", ws, got, err, want, werr)
		}
	}
}

func TestParseLegacyMarker(t *testing.T) {
	id, slug, err := ParseLegacyMarker("project-id: c857bb16-0000-4000-8000-000000000000\nproject-name: lever\nproject-slug: lever\n")
	if err != nil || id != "c857bb16-0000-4000-8000-000000000000" || slug != "lever" {
		t.Fatalf("scion's form: %q %q %v", id, slug, err)
	}
	if id, slug, err := ParseLegacyMarker("project-id: \"p1\"\nproject-slug: 'lever'"); err != nil || id != "p1" || slug != "lever" {
		t.Fatalf("quoted: %q %q %v", id, slug, err)
	}
	for _, c := range []string{"", "project-slug: lever\n", "project-id: p1\n", "project-id: ../p\nproject-slug: lever\n"} {
		if _, _, err := ParseLegacyMarker(c); err == nil {
			t.Errorf("accepted %q", c)
		}
	}
}
