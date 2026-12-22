package chatserver

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoCodeTurnsRecordsOff (design 3, W9): no non-test code of the
// repository sets Config.RecordsRequired to anything but the constant
// true. The off state is reachable from tests only, until W11 deletes it.
func TestNoCodeTurnsRecordsOff(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	isTrue := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "true"
	}
	named := func(e ast.Expr) bool {
		switch x := e.(type) {
		case *ast.Ident:
			return x.Name == "RecordsRequired"
		case *ast.SelectorExpr:
			return x.Sel.Name == "RecordsRequired"
		}
		return false
	}
	sets := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", ".claude":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.KeyValueExpr:
				if named(x.Key) {
					sets++
					if !isTrue(x.Value) {
						t.Errorf("%s: RecordsRequired is set to something other than true", fset.Position(x.Pos()))
					}
				}
			case *ast.AssignStmt:
				for i, l := range x.Lhs {
					if !named(l) {
						continue
					}
					sets++
					if len(x.Rhs) != len(x.Lhs) || !isTrue(x.Rhs[i]) {
						t.Errorf("%s: RecordsRequired is set to something other than true", fset.Position(x.Pos()))
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if sets == 0 {
		t.Fatal("no code sets RecordsRequired: the child must")
	}
}
