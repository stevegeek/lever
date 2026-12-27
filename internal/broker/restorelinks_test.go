package broker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sym(name, target string) tarEnt { return tarEnt{name: name, typ: tar.TypeSymlink, link: target} }

// linkOpts are a restore's workspace options, into the old agent's own
// template or a foreign one.
func linkOpts(foreign bool) seedOpts {
	reserved := []string{".lever/conversation/s-oldold", ".claude/skills/lever-agent/SKILL.md"}
	return seedOpts{Limits: defaultSeedLimits, Links: true, Skip: func(n string) bool {
		return reservedPath(n, reserved) || (foreign && configComponent(n))
	}}
}

// seedInto seeds ents in dir, a folder of its own beside a secret, and
// checks that the check alone would find the same.
func seedInto(t *testing.T, o seedOpts, ents ...tarEnt) (string, seedStats, error) {
	t.Helper()
	top := t.TempDir()
	dir := filepath.Join(top, "ws")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(top, "secret"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	raw := makeTarGz(t, ents...)
	want, cerr := seedCheck(context.Background(), bytes.NewReader(raw), o)
	st, err := seedTar(context.Background(), bytes.NewReader(raw), r, o)
	if (cerr == nil) != (err == nil) || (err == nil && st != want) {
		t.Errorf("the check found %+v %v, the seed %+v %v", want, cerr, st, err)
	}
	if ents, err := os.ReadDir(top); err != nil || len(ents) != 2 {
		t.Fatalf("written outside the workspace: %v %v", ents, err)
	}
	if b, err := os.ReadFile(filepath.Join(top, "secret")); err != nil || string(b) != "kept" {
		t.Fatalf("the file outside: %q %v", b, err)
	}
	return dir, st, err
}

func TestSeedKeepsLinksInside(t *testing.T) {
	links := map[string]string{
		"node_modules/.bin/tool": "../tool/cli.js",
		"node_modules/pkg":       "../packages/pkg",
		"packages/pkg/up":        "../../node_modules/tool/",
		"readme":                 "./docs/readme.md",
		"second":                 "readme", // a chain
		"dangling":               "docs/none",
		"loop":                   "loop",
		"docs/here":              ".",
		"new/folder/link":        "../../docs", // no entry for its folder
	}
	ents := []tarEnt{}
	for n, l := range links {
		ents = append(ents, sym(n, l)) // before the files they lead to
	}
	ents = append(ents, tarEnt{name: "node_modules/", typ: tar.TypeDir}, tarEnt{name: "node_modules/tool/cli.js", body: "run", mode: 0o755},
		tarEnt{name: "packages/pkg/index.js", body: "pkg"}, tarEnt{name: "docs/readme.md", body: "read"})
	dir, st, err := seedInto(t, linkOpts(false), ents...)
	if err != nil || st.Links != len(links) || st.Skipped != 0 || st.Files != 3 {
		t.Fatalf("%+v %v", st, err)
	}
	for n, l := range links {
		if got, err := os.Readlink(filepath.Join(dir, n)); err != nil || got != l {
			t.Errorf("%s -> %q %v, want %q", n, got, err, l)
		}
	}
	for n, body := range map[string]string{"node_modules/.bin/tool": "run", "node_modules/pkg/index.js": "pkg", "second": "read", "packages/pkg/up/cli.js": "run"} {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err != nil || string(b) != body {
			t.Errorf("%s: %q %v", n, b, err)
		}
	}
	// Without Links (a conversation) none is made.
	o := linkOpts(false)
	o.Links = false
	if _, st, err := seedInto(t, o, ents...); err != nil || st.Links != 0 || st.Skipped != len(links) {
		t.Errorf("no links: %+v %v", st, err)
	}
}

// Links that leave the workspace, or reach a path lever keeps for itself,
// are skipped and counted, alone or in a chain.
func TestSeedSkipsHostileLinks(t *testing.T) {
	d := func(n string) tarEnt { return tarEnt{name: n + "/", typ: tar.TypeDir} }
	for name, tc := range map[string]struct {
		foreign bool
		ents    []tarEnt
		skipped []string
	}{
		"absolute":           {false, []tarEnt{sym("a", "/etc/passwd"), sym("b", "//etc")}, []string{"a", "b"}},
		"leaves":             {false, []tarEnt{sym("a", "../secret"), d("d"), sym("d/b", "../../secret"), sym("c", ".."), sym("e", "./../secret")}, []string{"a", "d/b", "c", "e"}},
		"climbs in a target": {false, []tarEnt{d("b"), sym("a", "b/.."), sym("c", "b/../../secret"), sym("e", "b/./../..")}, []string{"a", "c", "e"}},
		// Each inside as text, but the second is read from where the first
		// leads: deep/l/../../secret would be above the workspace.
		"chain leaves": {false, []tarEnt{d("x"), d("deep"), sym("deep/l", "../x"), sym("out", "deep/l/../../secret")}, []string{"out"}},
		"the top":      {false, []tarEnt{d("d"), sym("top", "."), sym("d/up", ".."), sym("empty", "./")}, []string{"top", "d/up", "empty"}},
		"reserved": {false, []tarEnt{d("d"), sym("a", ".lever"), sym("b", ".lever/conversation/s-oldold/x"), sym("d/c", "../.claude/skills/lever-agent"),
			sym(".lever", "d"), sym(".claude/skills", "../d"), sym("e", ".claude")}, []string{"a", "b", "d/c", "e", ".lever", ".claude/skills"}},
		"reserved in another case": {false, []tarEnt{d("d"), sym("a", ".LEVER"), sym(".Lever", "d"), sym("b", ".Claude/\u017fkills"), sym("c", ".lever/Conver\u017fation")},
			[]string{"a", ".Lever", "b", "c"}},
		// "top" and "d/up" never exist, so nothing goes on through them.
		"reserved by a chain": {false, []tarEnt{d("d"), sym("top", "."), sym("d/up", ".."), sym("a", "top/.lever"), sym("b", "d/up/.lever/conversation")}, []string{"top", "d/up"}},
		"foreign config": {true, []tarEnt{d("d"), sym(".claude", "d"), sym("d/.git", "../e"), sym("CLAUDE.md", "d/x"), sym("a", "d/.git/hooks"),
			sym("b", ".MCP.json"), sym("c", ".mcp.j\u017fon")}, []string{".claude", "d/.git", "CLAUDE.md", "a", "b", "c"}},
		"bad text": {false, []tarEnt{sym("a", "x\xff"), sym("b", strings.Repeat("a/", 600)+"a"), sym("c\xff", "x")}, []string{"a", "b", "c\xff"}},
		"others":   {false, []tarEnt{{name: "f", body: "x"}, {name: "h", typ: tar.TypeLink, link: "f"}, {name: "p", typ: tar.TypeFifo}, {name: "c", typ: tar.TypeChar}}, []string{"h", "p", "c"}},
	} {
		dir, st, err := seedInto(t, linkOpts(tc.foreign), tc.ents...)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if name != "reserved by a chain" && st.Skipped != len(tc.skipped) {
			t.Errorf("%s: skipped %d of %d", name, st.Skipped, len(tc.skipped))
		}
		for _, p := range tc.skipped {
			if fi, err := os.Lstat(filepath.Join(dir, p)); err == nil && !fi.IsDir() {
				t.Errorf("%s: %s was written", name, p)
			}
		}
		// Whatever was kept resolves inside, and not to lever's folder.
		root, _ := filepath.EvalSymlinks(dir)
		_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, _ error) error {
			if e.Type()&fs.ModeSymlink != 0 {
				if to, err := filepath.EvalSymlinks(p); err == nil && (!strings.HasPrefix(to, root+"/") || strings.HasPrefix(to, root+"/.lever")) {
					t.Errorf("%s: %s leads to %s", name, p, to)
				}
			}
			return nil
		})
	}
}

// Nothing is written through a link, wherever it stands in the archive: a
// name with something beneath it, or taken, stays what it is.
func TestSeedWritesThroughNoLink(t *testing.T) {
	for name, ents := range map[string][]tarEnt{
		"link, then a file under it":   {sym("a", "b"), {name: "b/", typ: tar.TypeDir}, {name: "a/x", body: "x"}},
		"file, then a link in its way": {{name: "b/", typ: tar.TypeDir}, {name: "a/x", body: "x"}, sym("a", "b")},
		"link, then a folder":          {sym("a", "b"), {name: "b/", typ: tar.TypeDir}, {name: "a/", typ: tar.TypeDir}, {name: "a/x", body: "x"}},
		"another case":                 {sym("A", "b"), {name: "b/", typ: tar.TypeDir}, {name: "a/x", body: "x"}},
		"climbing chain":               {{name: "b/", typ: tar.TypeDir}, sym("a", "b/.."), {name: "a/x", body: "x"}},
		"link under a link":            {{name: "b/", typ: tar.TypeDir}, sym("a", "b"), sym("a/x", "../b")},
	} {
		dir, st, err := seedInto(t, linkOpts(false), ents...)
		if err != nil || st.Skipped != 1 {
			t.Errorf("%s: %+v %v", name, st, err)
		}
		if fi, err := os.Lstat(filepath.Join(dir, "a")); err != nil || !fi.IsDir() {
			t.Errorf("%s: a is no folder: %v", name, err)
		}
		if ents, err := os.ReadDir(filepath.Join(dir, "b")); err != nil || len(ents) != 0 {
			t.Errorf("%s: written through the link: %v %v", name, ents, err)
		}
	}
	// A link twice, onto a file, or under one: the first entry wins.
	dir, st, err := seedInto(t, linkOpts(false), tarEnt{name: "f", body: "x"}, sym("f", "g"), sym("f/l", "g"), sym("l", "f"), sym("l", "g"), sym("L", "g"))
	if err != nil || st.Links != 1 || st.Skipped != 4 {
		t.Fatalf("%+v %v", st, err)
	}
	if to, err := os.Readlink(filepath.Join(dir, "l")); err != nil || to != "f" {
		t.Errorf("l -> %q %v", to, err)
	}
	// The folders links ask for are bounded.
	o := linkOpts(false)
	o.Limits.MaxEntries = 3
	if _, _, err := seedInto(t, o, sym("a/b/c/d/e", "x")); !errors.Is(err, errSeedRefused) {
		t.Errorf("folders of links: %v", err)
	}
}
