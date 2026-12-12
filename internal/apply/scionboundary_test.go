package apply

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestOnlyTheHubStepsCallScion: the manager no longer starts through the
// hub. Only the hub steps (hubsteps.go) and the manager's one-time move off
// scion (managermigrate.go) may import or call the scion client or the hub
// API; every other non-test file of the package must name neither.
func TestOnlyTheHubStepsCallScion(t *testing.T) {
	allowed := map[string]bool{"hubsteps.go": true, "managermigrate.go": true}
	banned := map[string]bool{
		"github.com/stevegeek/lever/internal/scion":  true,
		"github.com/stevegeek/lever/internal/hubapi": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || allowed[name] {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		local := map[string]bool{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if banned[p] {
				t.Errorf("%s imports %s", name, p)
			}
			n := filepath.Base(p)
			if imp.Name != nil {
				n = imp.Name.Name
			}
			if banned[p] {
				local[n] = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "scion" || id.Name == "hubapi" || local[id.Name]) {
					t.Errorf("%s refers to %s.%s", name, id.Name, sel.Sel.Name)
				}
			}
			return true
		})
	}
	if checked < 5 {
		t.Fatalf("checked %d files: the test is not looking at the package", checked)
	}
}
