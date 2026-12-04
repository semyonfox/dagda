package ingest

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func mapFiles(ctx context.Context, paths []string, fn func(string) []model.Turn, emit func(model.Turn)) error {
	if len(paths) == 0 {
		return nil
	}
	results := make([][]model.Turn, len(paths))
	panics := make([]error, len(paths))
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
							panics[i] = fmt.Errorf("%s: parser panicked: %v", paths[i], r)
						}
					}()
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
	return errors.Join(panics...)
}
