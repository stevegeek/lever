package hubimport

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestHubImporters (plan 5.2): hubauth and hubimport are imported only by
// the hub identity code stage 5 deletes with the hub, and by the upgrade's
// import. A new importer, the web path above all, fails here.
func TestHubImporters(t *testing.T) {
	const mod = "github.com/stevegeek/lever/"
	allowed := map[string][]string{
		mod + "internal/hubauth": {"internal/apply", "internal/backend/guest", "internal/cli/host",
			"internal/config", "internal/hubimport"},
		mod + "internal/hubimport": {"internal/cli/host"},
	}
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
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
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
			if ok, listed := allowed[ip]; listed && !slices.Contains(ok, rel) {
				t.Errorf("%s imports %s; only %v may", p, ip, ok)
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
