package ingest

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Senpi is OmO's Pi descendant and keeps Pi's session format.
type Senpi struct{ roots []string }

func NewSenpi() *Senpi {
	if dir := os.Getenv("SENPI_CODING_AGENT_DIR"); dir != "" {
		return &Senpi{roots: oneRoot(existingDir(filepath.Join(dir, "sessions")))}
	}
	return &Senpi{roots: append(oneRoot(homeSubdir(".senpi", "agent", "sessions")), oneRoot(homeSubdir(".omo", "agent", "sessions"))...)}
}

func (s *Senpi) Agent() model.Agent { return model.Agent("senpi") }
func (s *Senpi) Roots() []string    { return append([]string(nil), s.roots...) }

func (s *Senpi) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, s, emit)
}

func (s *Senpi) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	var paths []string
	var failures []error
	collect := func(root string) {
		found, err := jsonlPaths(ctx, root)
		paths = append(paths, found...)
		if err != nil {
			failures = append(failures, err)
		}
	}
	for _, root := range s.roots {
		collect(root)
	}
	logs, err := readPiLogs(ctx, paths, s.Agent())
	if err != nil {
		failures = append(failures, err)
	}
	// new child logs can appear even when their parent is unchanged
	projects := map[string]bool{}
	for _, turns := range logs {
		for i := range turns {
			projects[turns[i].Project] = true
		}
	}
	paths = nil
	for _, project := range slices.Sorted(maps.Keys(projects)) {
		if filepath.IsAbs(project) {
			if dir := existingDir(filepath.Join(project, ".omo", "senpi-task", "children")); dir != "" {
				collect(dir)
			}
		}
	}
	children, err := readPiLogs(ctx, paths, s.Agent())
	for _, turns := range children {
		for i := range turns {
			updated := turns[i].Turn()
			updated.Subagent = true
			turns[i].Set(&updated)
		}
	}
	return append(logs, children...), errors.Join(append(failures, err)...)
}
