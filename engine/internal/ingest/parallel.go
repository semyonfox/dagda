package ingest

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// mapFiles applies fn to every path concurrently and emits the turns in input
// order.
//
// Scanning is dominated by reading thousands of small files, so this is where
// nearly all the wall-clock time goes: on the audited machine, 317 Claude
// transcripts and 2,113 Codex rollouts. Results are written into a
// pre-allocated slot per path rather than appended under a lock, which keeps
// output deterministic — a report that reorders itself between runs is a
// report nobody trusts.
//
// A parser that panics on one file loses only that file. The panic comes back
// as an error so the scanner can return it as a warning, and a scan that
// warns is never written to the provider cache.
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
