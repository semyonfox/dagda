package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// readers return no turns for a file they can't open, so mapFiles opens each
// one first and reports the failure. A file deleted since the walk is not one.
func mapFiles(ctx context.Context, paths []string, fn func(string) []model.Turn, emit func(model.Turn)) error {
	if len(paths) == 0 {
		return nil
	}
	results := make([][]model.Turn, len(paths))
	failures := make([]error, len(paths))
	workers := max(1, min(runtime.NumCPU(), len(paths)))

	idx := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				func() {
					defer func() {
						if r := recover(); r != nil {
							failures[i] = fmt.Errorf("%s: parser panicked: %v", paths[i], r)
						}
					}()
					f, err := os.Open(paths[i])
					if err != nil {
						if !errors.Is(err, os.ErrNotExist) {
							failures[i] = err
						}
						return
					}
					f.Close()
					results[i] = fn(paths[i])
				}()
			}
		}()
	}
	for i := range paths {
		if ctx.Err() != nil {
			break
		}
		idx <- i
	}
	close(idx)
	wg.Wait()

	for _, r := range results {
		for _, t := range r {
			emit(t)
		}
	}
	return errors.Join(failures...)
}
