package upgrade1x

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Only the upgrade tool imports the upgrade code: lever's own binary holds
// none of it.
func TestOnlyTheToolImportsUpgrade1x(t *testing.T) {
	const pkg = "github.com/stevegeek/lever/internal/upgrade1x"
	root := filepath.Join("..", "..")
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		af, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		n++
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, imp := range af.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			if ip != pkg && !strings.HasPrefix(ip, pkg+"/") {
				continue
			}
			if rel != "cmd/lever-upgrade-1x" && rel != "internal/upgrade1x" && !strings.HasPrefix(rel, "internal/upgrade1x/") {
				t.Errorf("%s imports %s; only cmd/lever-upgrade-1x may", p, ip)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 100 {
		t.Fatalf("walked only %d files", n)
	}
}
