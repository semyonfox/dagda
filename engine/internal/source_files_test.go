package internal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// a reader that returns only turns has no way to say its file would not open
func TestReadersOpenFilesThroughMapFiles(t *testing.T) {
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	paths, err := filepath.Glob(filepath.Join("ingest", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if files[path], err = parser.ParseFile(fset, path, src, 0); err != nil {
			t.Fatal(err)
		}
	}

	readers := map[string]bool{}
	for path, file := range files {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && returnsOnlyTurns(fn) && opensFile(fn.Body) {
				name := fn.Name.Name
				if fn.Recv != nil {
					name = path + "." + name
				}
				readers[name] = true
			}
		}
	}
	if len(readers) == 0 {
		t.Fatal("found no readers, the check no longer matches the code")
	}
	for path, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "mapFiles" || id.Name == "parseFiles" || id.Name == "scanJSONL") {
				return false
			}
			name := ""
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = path + "." + fun.Sel.Name
			}
			if readers[name] {
				t.Errorf("%s reads files outside mapFiles, so one that won't open is dropped silently. pass the paths to mapFiles", fset.Position(call.Pos()))
			}
			return true
		})
	}
}

func returnsOnlyTurns(fn *ast.FuncDecl) bool {
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return false
	}
	slice, ok := fn.Type.Results.List[0].Type.(*ast.ArrayType)
	if !ok {
		return false
	}
	sel, ok := slice.Elt.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Turn"
}

func opensFile(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Open" || sel.Sel.Name == "ReadFile") {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" {
				found = true
			}
		}
		return !found
	})
	return found
}
