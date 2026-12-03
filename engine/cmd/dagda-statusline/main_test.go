package main

import (
	"os/exec"
	"strings"
	"testing"
)

// The binary exists to start fast, which only holds while it links nothing
// heavy. A new import that pulls in the agent readers, sqlite or zstd would
// quietly slow every status line render, so it fails here instead.
func TestLinksOnlyLightPackages(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Skipf("go list unavailable: %v", err)
	}
	allowed := []string{
		"github.com/semyonfox/dagda/engine/cmd/dagda-statusline",
		"github.com/semyonfox/dagda/engine/internal/statusline",
		"github.com/semyonfox/dagda/engine/internal/planstore",
		"github.com/semyonfox/dagda/engine/internal/model",
		"github.com/mattn/go-isatty",
		"golang.org/x/sys/",
	}
	for _, dep := range strings.Fields(string(out)) {
		ok := false
		for _, a := range allowed {
			if dep == a || strings.HasSuffix(a, "/") && strings.HasPrefix(dep, a) {
				ok = true
				break
			}
		}
		if !ok {
			t.Errorf("dagda-statusline links %s", dep)
		}
	}
}
