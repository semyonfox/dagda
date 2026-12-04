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

// readers parse sources, pricing prices, report aggregates and cli renders.
// a lower layer reaching up drags its concerns into the wrong package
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
			// only cli talks to the terminal, everything else returns data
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
