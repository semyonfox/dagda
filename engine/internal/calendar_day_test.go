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

func TestDaysAreNotAnchoredAtLocalMidnight(t *testing.T) {
	for _, root := range []string{".", filepath.Join("..", "cmd")} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch {
				case isSelector(call.Fun, "time", "ParseInLocation") && isLiteral(call.Args[0], `"2006-01-02"`):
					t.Errorf("%s parses a day in a zone, use time.Parse: local midnight doesn't exist where DST starts at midnight", fset.Position(call.Pos()))
				case isSelector(call.Fun, "time", "Date") && isLiteral(call.Args[3], "0") && !isSelector(call.Args[7], "time", "UTC"):
					t.Errorf("%s builds local midnight, use report.CalendarDay or time.UTC: local midnight doesn't exist where DST starts at midnight", fset.Position(call.Pos()))
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func isLiteral(e ast.Expr, value string) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Value == value
}
