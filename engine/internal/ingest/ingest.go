package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"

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
	Turns []model.Turn
	// CacheHits and CacheMisses count provider-level parsed scan cache lookups.
	// File-level reuse inside Claude and Codex is intentionally not included.
	CacheHits   int `json:"-"`
	CacheMisses int `json:"-"`
	// Duplicates counts calls dropped because an identical call had already
	// been seen — replayed history from resumed and forked transcripts.
	Duplicates int
	// imported records without a key count as separate usage because nothing can match them
	ImportedDuplicates int
	ImportedUnkeyed    int
	// report per-agent failures alongside whatever usage the remaining scanners can read
	Errors []error
}

func Run(ctx context.Context, scanners []Scanner) (*Result, error) {
	return run(ctx, scanners, "")
}

func RunCached(ctx context.Context, scanners []Scanner, cacheDir string) (*Result, error) {
	if cacheDir == "" {
		return Run(ctx, scanners)
	}
	return run(ctx, scanners, cacheDir)
}

type scanBatch struct {
	turns []model.Turn
	err   error
	agent model.Agent
	hit   bool
	miss  bool
}

func run(ctx context.Context, scanners []Scanner, cacheDir string) (*Result, error) {
	scanners, sourceWarnings := distinctPiSources(scanners)
	if len(scanners) == 0 {
		return &Result{Errors: sourceWarnings}, nil
	}
	out := make([]scanBatch, len(scanners))

	sem := make(chan struct{}, max(1, runtime.NumCPU()))
	var wg sync.WaitGroup
	for i, s := range scanners {
		wg.Add(1)
		go func(i int, s Scanner) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// an unexpected log format can crash a reader, so isolate scanners to keep the rest of the report
			defer func() {
				if r := recover(); r != nil {
					out[i].err = fmt.Errorf("%s scanner panicked: %v", s.Agent(), r)
				}
			}()

			out[i] = scanScanner(ctx, s, cacheDir)
		}(i, s)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	total := 0
	for _, b := range out {
		total += len(b.turns)
	}
	res := &Result{Errors: sourceWarnings, Turns: make([]model.Turn, 0, total)}
	seen := make(map[string]int, total)
	for _, b := range out {
		if b.hit {
			res.CacheHits++
		}
		if b.miss {
			res.CacheMisses++
		}
		if b.err != nil && !errors.Is(b.err, os.ErrNotExist) {
			res.Errors = append(res.Errors, b.err)
		}
		for _, t := range b.turns {
			if t.Key != "" {
				if kept, dup := seen[t.Key]; dup {
					res.Duplicates++
					mergeDuplicate(&res.Turns[kept], t)
					continue
				}
				seen[t.Key] = len(res.Turns)
			}
			res.Turns = append(res.Turns, t)
		}
	}
	markRuntimeOverlaps(res.Turns)
	sortTurns(res.Turns)
	return res, nil
}

func mergeDuplicate(kept *model.Turn, t model.Turn) {
	if moreCompleteUsage(t.Usage, kept.Usage) {
		kept.Usage = t.Usage
		kept.UnpricedReason = t.UnpricedReason
		// The fuller snapshot is the one that knows the billing
		// tier. An empty tier must not wipe a tier already seen.
		if t.ServiceTier != "" {
			kept.ServiceTier = t.ServiceTier
		}
	} else if kept.ServiceTier == "" && t.ServiceTier != "" {
		kept.ServiceTier = t.ServiceTier
	}
	// a snapshot that knows the call ran in fast mode wins,
	// whichever order the snapshots were written in
	if t.Model == kept.Model+"-fast" {
		kept.Model = t.Model
	}
	if t.Credits != nil && (kept.Credits == nil || *t.Credits > *kept.Credits) {
		kept.Credits = t.Credits
	}
}

func (r *Result) Import(turns []model.Turn) {
	seen := make(map[string]int, len(r.Turns)+len(turns))
	for i, t := range r.Turns {
		if t.Key != "" {
			seen[t.Key] = i
		}
	}
	for _, t := range turns {
		if t.Key == "" {
			r.ImportedUnkeyed++
		} else if kept, dup := seen[t.Key]; dup {
			r.ImportedDuplicates++
			mergeDuplicate(&r.Turns[kept], t)
			continue
		} else {
			seen[t.Key] = len(r.Turns)
		}
		r.Turns = append(r.Turns, t)
	}
	markRuntimeOverlaps(r.Turns)
	sortTurns(r.Turns)
}

func sortTurns(turns []model.Turn) {
	sort.Slice(turns, func(i, j int) bool {
		return turns[i].Timestamp.Before(turns[j].Timestamp)
	})
}

func scanScanner(ctx context.Context, scanner Scanner, cacheDir string) scanBatch {
	batch := scanBatch{agent: scanner.Agent()}
	if cacheDir == "" {
		batch.turns, batch.err = scanFresh(ctx, scanner)
		return batch
	}
	inputs, cacheable := cacheInputsForScanner(scanner)
	if !cacheable || len(inputs) == 0 {
		batch.turns, batch.err = scanFresh(ctx, scanner)
		return batch
	}
	batch.miss = true
	namespace := cacheNamespace(scanner)
	before, stable, err := sourceFingerprint(inputs)
	if err != nil {
		batch.turns, batch.err = scanFresh(ctx, scanner)
		return batch
	}
	if !stable {
		// nested symlinks rule out a provider snapshot, but each parsed file
		// still fingerprints its resolved target, so offloaded logs stay cached
		batch.turns, batch.err = scanFresh(withFileCache(ctx, cacheDir, namespace, scanner.Agent()), scanner)
		return batch
	}
	cachePath := scannerCachePath(cacheDir, scanner, inputs)
	if turns, hit := loadScanCache(cachePath, namespace, before); hit {
		after, afterStable, statErr := sourceFingerprint(inputs)
		currentInputs, currentCacheable := cacheInputsForScanner(scanner)
		if statErr == nil && afterStable && after == before && currentCacheable && sameCacheInputs(inputs, currentInputs) {
			batch.turns = turns
			batch.hit = true
			batch.miss = false
			return batch
		}
	}
	scanCtx := withFileCache(ctx, cacheDir, namespace, scanner.Agent())
	turns, scanErr := scanFresh(scanCtx, scanner)
	safeTurns, safe := sanitizeCachedTurns(turns)
	if safe {
		// Return the same endpoint form on cold and warm runs. The host, and
		// therefore billing classification, is unchanged.
		turns = safeTurns
	}
	batch.turns, batch.err = turns, scanErr
	after, afterStable, statErr := sourceFingerprint(inputs)
	currentInputs, currentCacheable := cacheInputsForScanner(scanner)
	if scanErr == nil && safe && statErr == nil && afterStable && after == before && currentCacheable &&
		sameCacheInputs(inputs, currentInputs) && ctx.Err() == nil {
		_ = writeScanCache(cachePath, namespace, before, turns)
	}
	return batch
}

func scanFresh(ctx context.Context, scanner Scanner) ([]model.Turn, error) {
	var turns []model.Turn
	err := scanner.Scan(ctx, func(turn model.Turn) {
		if turn.Agent == "" {
			turn.Agent = scanner.Agent()
		}
		turns = append(turns, turn)
	})
	return turns, err
}

func markRuntimeOverlaps(turns []model.Turn) {
	type source struct {
		agent   model.Agent
		session string
	}
	native := map[source]bool{}
	for _, turn := range turns {
		if turn.SessionID != "" && turn.RuntimeSessionID == "" && !turn.Usage.IsZero() {
			native[source{turn.Agent, turn.SessionID}] = true
		}
	}
	for i := range turns {
		t := &turns[i]
		if t.RuntimeAgent != "" && t.RuntimeSessionID != "" && native[source{t.RuntimeAgent, t.RuntimeSessionID}] {
			t.ExcludedReason = fmt.Sprintf("%s record overlaps its explicitly linked %s session; native history counted, mirrored or mixed usage excluded without guessing a residual", t.Agent, t.RuntimeAgent)
		}
	}
}

// OMP and Pi can share a ledger through the same override. in that case use the superset reader once
func distinctPiSources(scanners []Scanner) ([]Scanner, []error) {
	var ompRoots []os.FileInfo
	for _, s := range scanners {
		if s.Agent() != model.Agent("omp") {
			continue
		}
		for _, root := range s.Roots() {
			if info, err := os.Stat(root); err == nil {
				ompRoots = append(ompRoots, info)
			}
		}
	}
	if len(ompRoots) == 0 {
		return scanners, nil
	}
	var out []Scanner
	var warnings []error
	for _, s := range scanners {
		shared := false
		if s.Agent() == model.AgentPi {
			roots := s.Roots()
			if len(roots) == 1 {
				if info, err := os.Stat(roots[0]); err == nil {
					for _, other := range ompRoots {
						if os.SameFile(info, other) {
							shared = true
							break
						}
					}
				}
			}
		}
		if shared {
			warnings = append(warnings, errors.New("pi and omp resolve to the same session ledger; scanned once with the OMP reader"))
		} else {
			out = append(out, s)
		}
	}
	return out, warnings
}

func moreCompleteUsage(a, b model.Usage) bool {
	if a.Total() != b.Total() {
		return a.Total() > b.Total()
	}
	if a.CacheWrite1h != b.CacheWrite1h {
		return a.CacheWrite1h > b.CacheWrite1h
	}
	if a.Reasoning != b.Reasoning {
		return a.Reasoning > b.Reasoning
	}
	return a.ContextTokens > b.ContextTokens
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
