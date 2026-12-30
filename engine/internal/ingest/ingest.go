package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Scanner interface {
	Agent() model.Agent
	// Roots lists configured or detected source paths. Available skips scanners
	// with no paths; that does not infer whether the application is installed.
	Roots() []string
	// Scan walks the logs, calling emit once per API call found. emit is safe
	// to call from a single goroutine only; Run serialises it.
	Scan(ctx context.Context, emit func(model.Turn)) error
}

type Result struct {
	// Turns are in time order. They point into the logs they were read from,
	// since copying them out would double the memory a report takes.
	Turns []*model.Record
	// CacheHits counts whole providers. A warning or a freshly read log counts as a miss
	CacheHits   int `json:"-"`
	CacheMisses int `json:"-"`
	// Duplicates counts calls dropped because an identical call had already
	// been seen — replayed history from resumed and forked transcripts.
	Duplicates int
	// unmatched imported records without a portable identity
	ImportedDuplicates int
	ImportedUnkeyed    int
	// report per-agent failures alongside whatever usage the remaining scanners can read
	Errors []error

	saving     sync.WaitGroup
	commits    []<-chan error
	needsOlder bool
}

// Wait finishes the disposable cache and reports any failed history writes
func (r *Result) Wait() []error {
	r.saving.Wait()
	var errs []error
	for _, done := range r.commits {
		if err := <-done; err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func Run(ctx context.Context, scanners []Scanner) (*Result, error) {
	return run(ctx, scanners, "", "", time.Time{})
}

func RunCached(ctx context.Context, scanners []Scanner, cacheDir string) (*Result, error) {
	res, err := RunSaving(ctx, scanners, cacheDir, "", time.Time{})
	if err == nil {
		res.Wait()
	}
	return res, err
}

// RunSaving is RunCached for a caller with more to do while the cache is being
// written. It must call Wait on the result before exiting. Calls made before
// since may be left out, which saves reading most of a long history. A zero
// since asks for everything.
func RunSaving(ctx context.Context, scanners []Scanner, cacheDir, historyDir string, since time.Time) (*Result, error) {
	res, err := run(ctx, scanners, cacheDir, historyDir, since)
	if err != nil || !res.needsOlder {
		return res, err
	}
	warnings := res.Wait()
	res, err = run(ctx, scanners, cacheDir, historyDir, time.Time{})
	if err == nil {
		res.Errors = append(res.Errors, warnings...)
	}
	return res, err
}

// logScanner is a Scanner whose calls come from one log file each, so they
// can be read in parallel and cached one log at a time.
type logScanner interface {
	Scanner
	// scanLogs returns the calls of each log in scan order.
	scanLogs(ctx context.Context, since time.Time) ([][]model.Record, error)
}

type scanBatch struct {
	logs          [][]model.Record
	tags          []historyTag
	snapshot      uint64
	source, stamp uint32
	raw           []byte
	commit        <-chan error
	retained      bool
	save          func() error // writes what the cache is missing, if anything
	err           error
	hit           bool
	miss          bool
}

func run(ctx context.Context, scanners []Scanner, cacheDir, historyDir string, since time.Time) (*Result, error) {
	scanners, sourceWarnings := distinctPiSources(scanners)
	if len(scanners) == 0 {
		return &Result{Errors: sourceWarnings}, nil
	}
	out := make([]scanBatch, len(scanners))

	eachFile(ctx, len(scanners), func(i int) {
		s := scanners[i]
		// an unexpected log format can crash a reader, so isolate scanners to keep the rest of the report
		defer func() {
			if r := recover(); r != nil {
				out[i].err = fmt.Errorf("%s scanner panicked: %v", s.Agent(), r)
			}
		}()

		var history *historyStage
		if historyDir != "" && nativeHistory(s) {
			history = &historyStage{agent: s.Agent(), path: historyPath(historyDir, s.Agent())}
			defer history.cancel()
		}
		out[i] = scanScanner(ctx, s, cacheDir, since, history)
		if os.IsNotExist(out[i].err) {
			out[i].err = nil
		}
		if history != nil && ctx.Err() == nil {
			if err := rememberCalls(history, &out[i]); err != nil {
				out[i].err = errors.Join(out[i].err, fmt.Errorf("%s history: %w", s.Agent(), err))
			}
		}
	})

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var combined bool
	var logs [][]model.Record
	starts := []int{0}
	res := &Result{Errors: sourceWarnings}
	for _, b := range out {
		combined = combined || b.retained
		if b.commit != nil {
			res.commits = append(res.commits, b.commit)
		}
		if b.save != nil {
			// a cache that can't be written only costs the next run time
			res.saving.Go(func() { _ = b.save() })
		}
		if b.hit {
			res.CacheHits++
		}
		if b.miss {
			res.CacheMisses++
		}
		if b.err != nil {
			res.Errors = append(res.Errors, b.err)
		}
		for _, turns := range b.logs {
			logs = append(logs, turns)
			starts = append(starts, starts[len(starts)-1]+len(turns))
		}
	}
	refs := make([]turnRef, starts[len(logs)])
	var folded atomic.Int64
	var mirrored atomic.Bool
	eachFile(ctx, len(logs), func(i int) {
		var copies int64
		mirror := false
		for n := range logs[i] {
			t := &logs[i][n]
			refs[starts[i]+n] = refTo(t)
			if t.Copies != 0 {
				copies += t.Copies
				t.Copies = 0
			}
			mirror = mirror || t.RuntimeSessionID != "" || strings.HasPrefix(t.Key, ompCopyPrefix)
		}
		if copies != 0 {
			folded.Add(copies)
		}
		if mirror {
			mirrored.Store(true)
		}
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	seen := newSeenTurns(refs[:0], len(refs))
	for _, ref := range refs {
		if kept := seen.add(ref); kept != nil {
			first := kept.turn
			// a fork dates the last reply it copied to the time of the fork
			if ref.turn.Agent == model.AgentClaude && ref.sec < kept.sec && !ref.turn.Timestamp.IsZero() {
				kept.sec, kept.nsec, first.Timestamp = ref.sec, ref.nsec, ref.turn.Timestamp
			}
			if ref.turn.Retained && moreCompleteUsage(ref.turn.Usage, first.Usage) {
				attrs := *first.Attributes
				attrs.Retained = true
				first.Attributes = &attrs
			}
			mergeRecord(first, ref.turn.Turn())
			res.Duplicates += int(first.Copies)
			first.Copies = 0
		}
	}
	res.Duplicates += int(folded.Load())
	res.Turns = seen.sortTurns()
	if combined {
		res.reconcileHistory()
	}
	if mirrored.Load() {
		markRuntimeOverlaps(res.Turns)
		res.needsOlder = !since.IsZero() && needsOlderLogs(res.Turns, since)
	}
	return res, nil
}

func (r *Result) Import(imported []model.Turn) {
	turns := make([]model.Record, 0, len(imported))
	for _, t := range imported {
		turns = model.AppendRecord(turns, t)
	}
	distinctCalls(slices.Values(r.Turns), len(r.Turns), []savedBlock{{turns: turns}}, false)
	turns = slices.DeleteFunc(turns, covered)
	r.ImportedDuplicates += len(imported) - len(turns)
	n := len(r.Turns) + len(turns)
	seen := newSeenTurns(make([]turnRef, 0, n), n)
	for _, t := range r.Turns {
		seen.add(refTo(t))
	}
	for i := range turns {
		ref := refTo(&turns[i])
		if ref.key == 0 {
			r.ImportedUnkeyed++
		}
		if kept := seen.add(ref); kept != nil {
			r.ImportedDuplicates++
			mergeRecord(kept.turn, ref.turn.Turn())
			kept.turn.Copies = 0 // counted as imported instead
		}
	}
	r.Turns = seen.sortTurns()
	r.reconcileHistory()
	markRuntimeOverlaps(r.Turns)
}

func scanScanner(ctx context.Context, scanner Scanner, cacheDir string, since time.Time, history *historyStage) scanBatch {
	if o, ok := scanner.(*OpenCode); ok && len(o.jsonDirs) > 0 {
		return o.scanStores(ctx, cacheDir)
	}
	if logs, ok := scanner.(logScanner); ok {
		return scanLogFiles(ctx, logs, cacheDir, since, history)
	}
	var batch scanBatch
	if cacheDir == "" {
		batch.scanFresh(ctx, scanner)
		return batch
	}
	inputs, cacheable := cacheInputsForScanner(scanner)
	if !cacheable || len(inputs) == 0 {
		batch.scanFresh(ctx, scanner)
		return batch
	}
	batch.miss = true
	namespace := cacheNamespace(scanner)
	before, stable, err := sourceFingerprint(inputs)
	if err != nil || !stable {
		batch.scanFresh(ctx, scanner)
		return batch
	}
	cachePath := scannerCachePath(cacheDir, "providers", scanner, inputs)
	signature := xxh3.HashString(namespace + before)
	unchanged := func() bool {
		after, afterStable, err := sourceFingerprint(inputs)
		now, nowCacheable := cacheInputsForScanner(scanner)
		return err == nil && afterStable && after == before && nowCacheable && sameCacheInputs(inputs, now)
	}
	if turns, hit := loadScanCache(cachePath, namespace, before); hit && unchanged() {
		return scanBatch{logs: [][]model.Record{turns}, hit: true, snapshot: signature, source: sourceTag(cachePath), stamp: sourceTag(before)}
	}
	batch.scanFresh(ctx, scanner)
	// keep the caller's original endpoints if a later block is invalid
	logs := slices.Clone(batch.logs)
	for i, turns := range logs {
		safe, ok := sanitizeCachedTurns(turns)
		if !ok {
			return batch
		}
		logs[i] = safe
	}
	batch.logs = logs
	if batch.err == nil && ctx.Err() == nil && unchanged() {
		batch.snapshot, batch.source, batch.stamp = signature, sourceTag(cachePath), sourceTag(before)
		_ = batch.writeScanCache(cachePath, namespace, before)
	}
	return batch
}

func scanLogFiles(ctx context.Context, scanner logScanner, cacheDir string, since time.Time, history *historyStage) (batch scanBatch) {
	if roots := scanner.Roots(); cacheDir != "" && len(roots) > 0 {
		cache := openLogCache(scannerCachePath(cacheDir, "logs", scanner, roots), cacheNamespace(scanner))
		cache.history = history
		if agent := scanner.Agent(); history != nil && (agent == model.AgentClaude || agent == model.AgentCodex) {
			history.since = since
		}
		ctx = withFileCache(ctx, cache)
		defer cache.cancel()
		batch.logs, batch.err = scanner.scanLogs(ctx, since)
		batch.tags = cache.tags
		batch.miss = batch.err != nil || cache.changed()
		batch.hit = !batch.miss && cache.hits.Load() > 0
		if cache.size == 0 {
			if cache.changed() && ctx.Err() == nil {
				dropOldCaches(cacheDir, scanner, roots)
				_ = cache.save()
			}
		} else {
			batch.save = cache.save
		}
		return batch
	}
	batch.logs, batch.err = scanner.scanLogs(ctx, since)
	return batch
}

func emitLogs(ctx context.Context, scanner logScanner, emit func(model.Turn)) error {
	logs, err := scanner.scanLogs(ctx, time.Time{})
	for _, turns := range logs {
		for _, t := range turns {
			emit(t.Turn())
		}
	}
	return err
}

// a database can yield hundreds of thousands of calls. Keep full blocks
// as separate logs so growing the result never copies those calls.
func (batch *scanBatch) scanFresh(ctx context.Context, scanner Scanner) {
	space := newTurnSpace()
	turns := space.free
	batch.err = scanner.Scan(ctx, func(turn model.Turn) {
		if turn.Agent == "" {
			turn.Agent = scanner.Agent()
		}
		if len(turns) == cap(turns) {
			batch.logs = append(batch.logs, turns)
			turns = make([]model.Record, 0, turnBlock)
		}
		turns = model.AppendRecord(turns, turn)
	})
	batch.logs = append(batch.logs, space.keep(turns))
}

func markRuntimeOverlaps(turns []*model.Record) {
	type source struct {
		agent   model.Agent
		session string
	}
	if anyTurn(turns, func(t *model.Record) bool { return strings.HasPrefix(t.Key, ompCopyPrefix) }) {
		markClaudeCopies(turns)
	}
	if !anyTurn(turns, func(t *model.Record) bool { return t.RuntimeSessionID != "" }) {
		return
	}
	native := map[source]bool{}
	for _, turn := range turns {
		if turn.SessionID != "" && turn.RuntimeSessionID == "" && !turn.Usage.IsZero() {
			native[source{turn.Agent, turn.SessionID}] = true
		}
	}
	for _, t := range turns {
		if t.RuntimeAgent != "" && t.RuntimeSessionID != "" && native[source{t.RuntimeAgent, t.RuntimeSessionID}] {
			updated := t.Turn()
			updated.ExcludedReason = fmt.Sprintf("%s record overlaps its explicitly linked %s session; native history counted, mirrored or mixed usage excluded without guessing a residual", t.Agent, t.RuntimeAgent)
			t.Set(&updated)
		}
	}
}

const ompCopyPrefix = `omp-response|["msg_`

// OMP copies a Claude Code session to resume it, and each copied reply keeps
// Claude's message id. A reply OMP requested itself has an id Claude Code
// never logged.
func markClaudeCopies(turns []*model.Record) {
	copies := map[string][]int{}
	for i := range turns {
		if id, ok := strings.CutPrefix(turns[i].Key, ompCopyPrefix); ok {
			id = "msg_" + strings.TrimSuffix(id, `"]`)
			copies[id] = append(copies[id], i)
		}
	}
	for i := range turns {
		rest, ok := strings.CutPrefix(turns[i].Key, claudePrefix)
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rest, "|")
		for _, i := range copies[id] {
			updated := turns[i].Turn()
			updated.ExcludedReason = "omp record is a copy of a Claude Code reply, which is counted from its own history"
			turns[i].Set(&updated)
		}
	}
}

// env overrides and symlinks can point several Pi readers at the same
// ledger. Give OMP first choice because it also knows model_usage records.
func distinctPiSources(scanners []Scanner) ([]Scanner, []error) {
	var order []int
	for i, s := range scanners {
		if _, ok := s.(*OMP); ok {
			order = append(order, i)
		}
	}
	for i, s := range scanners {
		switch s.(type) {
		case *Pi, *Senpi:
			order = append(order, i)
		}
	}
	if len(order) < 2 {
		return scanners, nil
	}
	type source struct {
		agent model.Agent
		info  os.FileInfo
	}
	var seen []source
	var warnings []error
	out := slices.Clone(scanners)
	for _, i := range order {
		s := scanners[i]
		roots := s.Roots()
		distinct := roots[:0]
		for _, path := range roots {
			if info, err := os.Stat(path); err == nil {
				if j := slices.IndexFunc(seen, func(old source) bool { return os.SameFile(info, old.info) }); j >= 0 {
					warnings = append(warnings, fmt.Errorf("%s and %s share a session directory, scanned once as %s", s.Agent(), seen[j].agent, seen[j].agent))
					continue
				}
				seen = append(seen, source{s.Agent(), info})
			}
			distinct = append(distinct, path)
		}
		if len(roots) != len(distinct) {
			if len(distinct) == 0 {
				out[i] = nil
			} else if pi, ok := s.(*Pi); ok {
				out[i] = &Pi{root: distinct[0], extra: distinct[1:], fork: pi.fork}
			} else {
				out[i] = &Senpi{roots: distinct}
			}
		}
	}
	return slices.DeleteFunc(out, func(s Scanner) bool { return s == nil }), warnings
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return ""
}

func existingDir(dir string) string {
	if dir == "" {
		return ""
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

func envDir(env, def string) string {
	if v := os.Getenv(env); v != "" {
		return existingDir(v)
	}
	h := homeDir()
	if h == "" {
		return ""
	}
	return existingDir(filepath.Join(h, def))
}

// anyTurn looks through the calls on every core. Most people have none of the
// agents that need the slower checks.
func anyTurn(turns []*model.Record, is func(*model.Record) bool) bool {
	var found atomic.Bool
	share := len(turns)/runtime.GOMAXPROCS(0) + 1
	var wg sync.WaitGroup
	for part := range slices.Chunk(turns, share) {
		wg.Go(func() {
			if slices.ContainsFunc(part, is) {
				found.Store(true)
			}
		})
	}
	wg.Wait()
	return found.Load()
}
