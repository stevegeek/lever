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
// caller can pass a Config with records off by leaving the field out. A
// constructor taken as a value counts as a call, a dot import is refused,
// and RunChild is allowed in the chatserver package only. The off state is
// reachable from tests only, until W11 deletes it.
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
				if local == "." || local == "_" {
					t.Errorf("%s: imports the chat server as %s; name it, so its constructors can be found", fset.Position(im.Pos()), local)
				}
			}
		}
		rel, _ := filepath.Rel(root, p)
		inPkg := local == "" && filepath.Dir(rel) == filepath.Join("internal", "chatserver")
		for _, decl := range f.Decls {
			// A package-level declaration (var f = chatserver.New) is
			// allowed nothing.
			var body ast.Node = decl
			who, allowed := "a declaration", false
			if fd, ok := decl.(*ast.FuncDecl); ok {
				if fd.Body == nil {
					continue
				}
				body, who = fd.Body, fd.Name.Name
				allowed = fd.Recv == nil && (inPkg && (fd.Name.Name == "RunChild" || ctors[fd.Name.Name]) || legacy[rel+" "+fd.Name.Name])
			}
			// Any use of a constructor counts, a call or a value
			// (f := chatserver.New): a selector of the package, or in
			// the package a bare name that is no selector's field.
			sels := map[*ast.Ident]bool{}
			ast.Inspect(body, func(n ast.Node) bool {
				var name string
				var at token.Pos
				switch x := n.(type) {
				case *ast.SelectorExpr:
					sels[x.Sel] = true
					if id, ok := x.X.(*ast.Ident); ok && local != "" && local != "-" && id.Name == local {
						name, at = x.Sel.Name, x.Pos()
					}
				case *ast.Field:
					for _, id := range x.Names {
						sels[id] = true // a field's or parameter's own name
					}
				case *ast.Ident:
					if local == "" && !sels[x] {
						name, at = x.Name, x.Pos()
					}
				}
				if !ctors[name] {
					return true
				}
				builds++
				if !allowed {
					t.Errorf("%s: %s uses a chat server constructor; only RunChild may (it sets RecordsRequired)", fset.Position(at), who)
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
