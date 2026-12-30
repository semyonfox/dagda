package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func mapFiles(ctx context.Context, paths []string, fn func(string) []model.Turn, emit func(model.Turn)) error {
	results, err := parseFiles(ctx, paths, fn)
	for i, turns := range results {
		for _, t := range turns {
			emit(t)
		}
		results[i] = nil
	}
	return err
}

// readers return no turns for a file they can't open, so parseFiles opens each
// one first and reports the failure. A file deleted since the walk is not one.
func parseFiles(ctx context.Context, paths []string, fn func(string) []model.Turn) ([][]model.Turn, error) {
	results := make([][]model.Turn, len(paths))
	failed := newFileFailures(paths)
	eachFile(ctx, len(paths), func(i int) {
		defer failed.recovered(i)
		info, err := os.Stat(paths[i])
		if err != nil {
			failed.open(i, err)
			return
		}
		if !info.Mode().IsRegular() {
			return
		}
		f, err := os.Open(paths[i])
		if err != nil {
			failed.open(i, err)
			return
		}
		f.Close()
		results[i] = fn(paths[i])
	})
	return results, failed.join()
}

type logParser struct {
	group func(path string) string
	// name changes when the calls parsed from the same log would
	name  string
	parse func(path string, r io.Reader) (turns []model.Record, parent string, err error)
	// stamp says how a parent log looks, for a parser that returns one
	stamp func(parent string) string
	// tagged keeps how each log looked for a caller that saves history itself
	tagged bool
	// extend can reuse a verified prefix of a large transcript
	extend func(log *cachedLog, f *os.File, old logPrefix) ([]model.Record, error)
}

// readLogs parses each log, or takes its calls from the cache in ctx if the
// log is unchanged. It compacts paths to match the returned logs. The
// largest go first so none is left running alone.
func readLogs(ctx context.Context, paths []string, since time.Time, p logParser) ([][]model.Record, error) {
	cache, _ := ctx.Value(fileCacheContextKey{}).(*logCache)
	paths, infos := logsSince(ctx, paths, since, p.group, cache)
	if cache != nil && (cache.history != nil || p.tagged) {
		cache.tags = make([]historyTag, len(paths))
	}
	results := make([][]model.Record, len(paths))
	failed := newFileFailures(paths)
	eachFile(ctx, len(paths), func(i int) {
		info := infos[i]
		if info == nil {
			var err error
			info, err = os.Stat(paths[i])
			if err != nil {
				failed.open(i, err)
				return
			}
		}
		if !info.Mode().IsRegular() {
			infos[i] = nil
			return
		}
		if cache != nil && len(cache.records) > 0 {
			if turns, warning, ok := cache.load(paths[i], p.name, logStamp(info), p.stamp); ok {
				results[i] = turns
				if warning != "" {
					failed.errs[i] = logWarning{warning}
				}
				if cache.tags != nil {
					cache.tags[i] = historyTag{sum: historyRecordTag(cache.records[paths[i]]), source: sourceTag(paths[i]), stamp: sourceTag(logStamp(info))}
				}
				infos[i] = nil
				return
			}
		}
		infos[i] = info
	})
	var todo []int
	for i, info := range infos {
		if info != nil {
			todo = append(todo, i)
		}
	}
	slices.SortFunc(todo, func(a, b int) int {
		return cmp.Or(cmp.Compare(infos[b].Size(), infos[a].Size()), cmp.Compare(a, b))
	})
	// leave one reader ready while another waits for disk
	fileWorkers(ctx, len(todo), runtime.GOMAXPROCS(0)+1, func(n int) {
		i := todo[n]
		defer failed.recovered(i)
		f, err := os.Open(paths[i])
		if err != nil {
			failed.open(i, err)
			return
		}
		defer f.Close()
		adviseSequential(f, infos[i])
		log := cachedLog{path: paths[i], parser: p.name}
		var turns []model.Record
		var old logPrefix
		var track bool
		if p.extend != nil && cache != nil {
			old, track = cache.prefix(log, infos[i])
		}
		if track {
			turns, err = p.extend(&log, f, old)
		} else {
			turns, log.parent, err = p.parse(log.path, f)
		}
		results[i] = turns
		if err != nil {
			failed.errs[i] = err
			// a partial result could be complete next time
			if !errors.As(err, new(logWarning)) {
				return
			}
			log.warning = err.Error()
		}
		if cache == nil {
			return
		}
		log.stamp = logStamp(infos[i])
		if log.parent != "" {
			log.check = p.stamp(log.parent)
		}
		if after, err := f.Stat(); err == nil && logStamp(after) == log.stamp {
			tag := cache.store(log, turns)
			if cache.tags != nil {
				tag.source, tag.stamp = sourceTag(paths[i]), sourceTag(log.stamp)
				cache.tags[i] = tag
			}
		}
	})
	return results, failed.join()
}

func eachFile(ctx context.Context, n int, do func(int)) {
	fileWorkers(ctx, n, runtime.GOMAXPROCS(0), do)
}

func fileWorkers(ctx context.Context, n, workers int, do func(int)) {
	workers = min(workers, n)
	if workers < 2 {
		for i := range n {
			if ctx.Err() != nil {
				return
			}
			do(i)
		}
		return
	}
	var next atomic.Int64
	step := func() {
		for ctx.Err() == nil {
			i := int(next.Add(1)) - 1
			if i >= n {
				return
			}
			do(i)
		}
	}
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(step)
	}
	step()
	wg.Wait()
}

type fileFailures struct {
	paths    []string
	errs     []error
	dangling []bool
}

func newFileFailures(paths []string) *fileFailures {
	return &fileFailures{paths: paths, errs: make([]error, len(paths)), dangling: make([]bool, len(paths))}
}

func (f *fileFailures) open(i int, err error) {
	if !errors.Is(err, os.ErrNotExist) {
		f.errs[i] = err
	} else if _, err := os.Lstat(f.paths[i]); err == nil {
		f.dangling[i] = true
	}
}

func (f *fileFailures) recovered(i int) {
	if r := recover(); r != nil {
		f.errs[i] = fmt.Errorf("%s: parser panicked: %v", f.paths[i], r)
	}
}

func (f *fileFailures) join() error {
	errs := f.errs
	// logs moved to another drive can go missing by the thousand, so they share
	// one warning
	if first := slices.Index(f.dangling, true); first >= 0 {
		n := 0
		for _, d := range f.dangling {
			if d {
				n++
			}
		}
		errs = append(errs, missingLinks(n, f.paths[first]))
	}
	return errors.Join(errs...)
}

// scanJSONL reads every .jsonl file under root. An unreadable directory is
// reported without stopping the rest of the walk.
func scanJSONL(ctx context.Context, root string, fn func(string) []model.Turn, emit func(model.Turn)) error {
	paths, err := jsonlPaths(ctx, root)
	return errors.Join(err, mapFiles(ctx, paths, fn, emit))
}

func jsonlPaths(ctx context.Context, root string) ([]string, error) {
	return logPaths(ctx, []string{root}, isJSONL)
}

// turnSpace hands out room for calls from blocks shared between logs. Most logs
// hold a few dozen, and how many isn't known until the end.
type turnSpace struct{ free []model.Record }

const turnBlock = 1024
const minTurnSpace = turnBlock / 8

var turnSpaces = sync.Pool{New: func() any { return new(turnSpace) }}

func newTurnSpace() *turnSpace {
	s := turnSpaces.Get().(*turnSpace)
	if cap(s.free) < minTurnSpace {
		s.free = make([]model.Record, 0, turnBlock)
	}
	return s
}

// keep returns the calls appended to free, and leaves the room after them for
// another log.
func (s *turnSpace) keep(turns []model.Record) []model.Record {
	n := len(turns)
	s.free = turns[n:]
	turnSpaces.Put(s)
	return turns[:n:n]
}

// grow in larger steps on long sessions to avoid repeatedly copying the log
func growLog[T any](rows []T) []T {
	return slices.Grow(rows, min(7*len(rows), 32<<10))
}
