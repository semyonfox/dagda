package internal_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadersMeasureThePromptThroughUsage(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("ingest", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		check := func(value ast.Expr) {
			if addends(value) >= 3 {
				t.Errorf("%s adds the prompt up by hand, use Usage.PromptTokens so a negative bucket can't shrink it", fset.Position(value.Pos()))
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && key.Name == "ContextTokens" {
					check(n.Value)
				}
			case *ast.AssignStmt:
				for i, left := range n.Lhs {
					if sel, ok := left.(*ast.SelectorExpr); ok && sel.Sel.Name == "ContextTokens" && i < len(n.Rhs) {
						check(n.Rhs[i])
					}
				}
			}
			return true
		})
	}
}

func addends(e ast.Expr) int {
	if sum, ok := e.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
		return addends(sum.X) + addends(sum.Y)
	}
	return 1
}
