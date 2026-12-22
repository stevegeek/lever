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
// true, and only RunChild builds a server (New, Serve, Listen), so no new
// caller can pass a Config with records off by leaving the field out. The
// off state is reachable from tests only, until W11 deletes it.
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
	// The server's constructors, and the functions that may call them:
	// RunChild, and the constructors themselves (Serve calls Listen).
	ctors := map[string]bool{"New": true, "Serve": true, "Listen": true}
	// The removed `lever chat serve`: every command under `lever chat` is
	// refused before it runs (cli/host/chat.go, refuseCmd), so these are
	// unreachable; W11 deletes them, and this list with them.
	legacy := map[string]bool{
		filepath.Join("internal", "cli", "host", "chat.go") + " runChatServe":        true,
		filepath.Join("internal", "cli", "host", "chat.go") + " runCentralChatServe": true,
	}
	const pkgPath = `"github.com/stevegeek/lever/internal/chatserver"`
	sets, builds := 0, 0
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
		// The name this file calls the package by: "" inside it.
		local := "-"
		if f.Name.Name == "chatserver" {
			local = ""
		}
		for _, im := range f.Imports {
			if im.Path.Value == pkgPath {
				local = "chatserver"
				if im.Name != nil {
					local = im.Name.Name
				}
			}
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			rel, _ := filepath.Rel(root, p)
			allowed := fd.Recv == nil && (fd.Name.Name == "RunChild" || local == "" && ctors[fd.Name.Name] || legacy[rel+" "+fd.Name.Name])
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var name string
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					if local == "" {
						name = fn.Name
					}
				case *ast.SelectorExpr:
					if x, ok := fn.X.(*ast.Ident); ok && local != "" && x.Name == local {
						name = fn.Sel.Name
					}
				}
				if !ctors[name] {
					return true
				}
				builds++
				if !allowed {
					t.Errorf("%s: %s builds a chat server; only RunChild may (it sets RecordsRequired)", fset.Position(call.Pos()), fd.Name.Name)
				}
				return true
			})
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
	if builds == 0 {
		t.Fatal("no code builds a chat server: the check reads nothing")
	}
}
