package ingest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// walk real directories before their aliases. Keep the logical name for
// rollout IDs, subagent attribution and links to files with no extension
func logPaths(ctx context.Context, roots []string, match func(string) bool) ([]string, error) {
	var paths []string
	var errs []error
	seen := make(map[string]bool)
	type directory struct{ path, real string }
	var pending []directory
	for _, root := range roots {
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
			continue
		}
		pending = append(pending, directory{real, real})
	}
	var broken []string
	type link struct{ path, target string }
	var files []link
	var walk func(directory)
	walk = func(dir directory) {
		if seen[dir.real] || ctx.Err() != nil {
			return
		}
		seen[dir.real] = true
		entries, err := os.ReadDir(dir.path)
		if err != nil {
			errs = append(errs, err)
		}
		for _, d := range entries {
			switch {
			case d.IsDir():
				child := filepath.Join(dir.path, d.Name())
				real := child
				if dir.path != dir.real {
					real = filepath.Join(dir.real, d.Name())
				}
				walk(directory{child, real})
			case d.Type()&fs.ModeSymlink != 0:
				path := filepath.Join(dir.path, d.Name())
				target, err := filepath.EvalSymlinks(path)
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						// editors leave dangling lock files next to the logs
						if match(d.Name()) {
							broken = append(broken, path)
						}
					} else {
						errs = append(errs, err)
					}
					continue
				}
				info, err := os.Stat(target)
				if err != nil {
					errs = append(errs, err)
				} else if info.IsDir() {
					pending = append(pending, directory{path, target})
				} else if info.Mode().IsRegular() && match(d.Name()) {
					files = append(files, link{path, target})
				}
			case d.Type().IsRegular() && match(d.Name()):
				paths = append(paths, filepath.Join(dir.path, d.Name()))
			}
		}
	}
	for i := 0; i < len(pending); i++ {
		walk(pending[i])
	}
	for _, f := range files {
		if seen[f.target] || seen[filepath.Dir(f.target)] && match(filepath.Base(f.target)) {
			continue
		}
		seen[f.target] = true
		paths = append(paths, f.path)
	}
	if len(broken) > 0 {
		errs = append(errs, missingLinks(len(broken), broken[0]))
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return paths, errors.Join(errs...)
}

// realDir names a folder the way logPaths does
func realDir(dir string) string {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

func missingLinks(n int, first string) error {
	return fmt.Errorf("%d log files link to a file that isn't there, so their usage is missing. The first is %s", n, first)
}

func isJSONL(name string) bool { return strings.HasSuffix(name, ".jsonl") }
