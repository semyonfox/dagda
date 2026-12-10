package internal_test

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

const modulePrefix = "github.com/semyonfox/dagda/engine/internal/"

var forbiddenImports = map[string][]string{
	"ingest":  {"cost", "pricing", "report", "cli"},
	"pricing": {"ingest", "cost", "report", "cli"},
	"cost":    {"ingest", "report", "cli"},
	"report":  {"ingest", "cli"},
}

func TestPackageBoundaries(t *testing.T) {
	dirs, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		pkg := dir.Name()
		files, err := filepath.Glob(filepath.Join(pkg, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range file.Imports {
				target, _ := strconv.Unquote(imp.Path.Value)
				for _, banned := range forbiddenImports[pkg] {
					if target == modulePrefix+banned {
						t.Errorf("%s imports internal/%s", path, banned)
					}
				}
			}
			if pkg == "cli" {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				id, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				name := sel.Sel.Name
				if (id.Name == "os" && (name == "Stdout" || name == "Stderr")) ||
					(id.Name == "fmt" && strings.HasPrefix(name, "Print")) {
					t.Errorf("%s uses %s.%s, terminal output belongs in internal/cli", path, id.Name, name)
				}
				return true
			})
		}
	}
}

func TestTestsSetHomeThroughTesthome(t *testing.T) {
	for _, root := range []string{".", filepath.Join("..", "cmd")} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				lit, isLit := call.Args[0].(*ast.BasicLit)
				if !ok || !isLit || sel.Sel.Name != "Setenv" {
					return true
				}
				if name, _ := strconv.Unquote(lit.Value); name == "HOME" || name == "USERPROFILE" {
					t.Errorf("%s sets %s directly, call testhome.Set so HOME and USERPROFILE move together", fset.Position(call.Pos()), name)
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
