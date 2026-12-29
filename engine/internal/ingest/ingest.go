package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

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
	// imported records without a key count as separate usage because nothing can match them
	ImportedDuplicates int
	ImportedUnkeyed    int
	// report per-agent failures alongside whatever usage the remaining scanners can read
	Errors []error

	saving sync.WaitGroup
}

// Wait returns once the cache is written.
func (r *Result) Wait() { r.saving.Wait() }

func Run(ctx context.Context, scanners []Scanner) (*Result, error) {
	return run(ctx, scanners, "", time.Time{})
}

func RunCached(ctx context.Context, scanners []Scanner, cacheDir string) (*Result, error) {
	res, err := RunSaving(ctx, scanners, cacheDir, time.Time{})
	if err == nil {
		res.Wait()
	}
	return res, err
}

// RunSaving is RunCached for a caller with more to do while the cache is being
// written. It must call Wait on the result before exiting. Calls made before
// since may be left out, which saves reading most of a long history. A zero
// since asks for everything.
func RunSaving(ctx context.Context, scanners []Scanner, cacheDir string, since time.Time) (*Result, error) {
	res, err := run(ctx, scanners, cacheDir, since)
	if err != nil || since.IsZero() || !needsOlderLogs(res.Turns, since) {
		return res, err
	}
	res.Wait() // what was read is now cached
	return run(ctx, scanners, cacheDir, time.Time{})
}

// logScanner is a Scanner whose calls come from one log file each, so they
// can be read in parallel and cached one log at a time.
type logScanner interface {
	Scanner
	// scanLogs returns the calls of each log in scan order.
	scanLogs(ctx context.Context, since time.Time) ([][]model.Record, error)
}

type scanBatch struct {
	logs [][]model.Record
	save func() error // writes what the cache is missing, if anything
	err  error
	hit  bool
	miss bool
}

func run(ctx context.Context, scanners []Scanner, cacheDir string, since time.Time) (*Result, error) {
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

		out[i] = scanScanner(ctx, s, cacheDir, since)
	})

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var logs [][]model.Record
	starts := []int{0}
	res := &Result{Errors: sourceWarnings}
	for _, b := range out {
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
		if b.err != nil && !errors.Is(b.err, os.ErrNotExist) {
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
		if first := seen.add(ref); first != nil {
			mergeRecord(first, ref.turn.Turn())
			res.Duplicates += int(first.Copies)
			first.Copies = 0
		}
	}
	res.Duplicates += int(folded.Load())
	res.Turns = seen.sortTurns()
	if mirrored.Load() {
		markRuntimeOverlaps(res.Turns)
	}
	return res, nil
}

// turnRef holds what putting calls in order needs from each, next to each
// other, because fetching it from the calls themselves is the slow part.
type turnRef struct {
	turn *model.Record
	sec  int64
	key  uint32 // hash of the call's key, or 0 for one without
	nsec int32
}

var keySeed = maphash.MakeSeed()

func refTo(t *model.Record) turnRef {
	ref := turnRef{turn: t, sec: t.Timestamp.Unix(), nsec: int32(t.Timestamp.Nanosecond())}
	if t.Key != "" {
		ref.key = max(uint32(maphash.String(keySeed, t.Key)), 1)
	}
	return ref
}

// seenTurns keeps the first call with each key. A map would do, but this is
// the one part of a scan that can't be shared between cores, and a slot only
// has to say where in kept to look.
type seenTurns struct {
	kept  []turnRef
	slots []uint32 // position in kept plus one, or 0 for a free slot
}

// newSeenTurns has room for n calls and adds them to kept.
func newSeenTurns(kept []turnRef, n int) *seenTurns {
	// at least half the slots stay free, so a search ends within a step or two
	return &seenTurns{kept: kept, slots: make([]uint32, 2<<bits.Len(uint(n)))}
}

// add returns the earlier call with the same key, or keeps this one.
func (s *seenTurns) add(ref turnRef) *model.Record {
	if ref.key != 0 {
		last := uint32(len(s.slots) - 1)
		at := ref.key & last
		for ; s.slots[at] != 0; at = (at + 1) & last {
			if first := &s.kept[s.slots[at]-1]; first.key == ref.key && first.turn.Key == ref.turn.Key {
				return first.turn
			}
		}
		s.slots[at] = uint32(len(s.kept) + 1)
	}
	s.kept = append(s.kept, ref)
	return nil
}

func mergeRecord(kept *model.Record, t model.Turn) {
	// most repeats are content blocks carrying the same counts and rates
	if kept.Usage == t.Usage && kept.Model == t.Model && kept.ServiceTier == t.ServiceTier &&
		kept.InferenceGeo == t.InferenceGeo && kept.Credits == t.Credits {
		kept.Copies += t.Copies + 1
		return
	}
	original := kept.Turn()
	mergeDuplicate(&original, &t)
	kept.Set(&original)
}

func mergeDuplicate(kept, t *model.Turn) {
	kept.Copies += t.Copies + 1
	if t.Usage != kept.Usage && moreCompleteUsage(t.Usage, kept.Usage) {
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
	kept.InferenceGeo = cmp.Or(kept.InferenceGeo, t.InferenceGeo)
	// a snapshot that knows the call ran in fast mode wins,
	// whichever order the snapshots were written in
	if base, fast := strings.CutSuffix(t.Model, "-fast"); fast && base == kept.Model {
		kept.Model = t.Model
	}
	if t.Credits != nil && (kept.Credits == nil || *t.Credits > *kept.Credits) {
		kept.Credits = t.Credits
	}
}

func (r *Result) Import(imported []model.Turn) {
	turns := make([]model.Record, 0, len(imported))
	for _, t := range imported {
		turns = model.AppendRecord(turns, t)
	}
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
			mergeRecord(kept, ref.turn.Turn())
			kept.Copies = 0 // counted as imported instead
		}
	}
	r.Turns = seen.sortTurns()
	markRuntimeOverlaps(r.Turns)
}

// sortTurns orders calls by time, keeping the order of equal ones. Calls are
// first dealt into short spans of time, so only near neighbours are compared.
func (s *seenTurns) sortTurns() []*model.Record {
	refs := s.kept
	turns := make([]*model.Record, len(refs))
	if len(refs) == 0 {
		return turns
	}
	// calls with no date or a wrong one share the end spans, or a single one
	// would stretch the range until every other call fell into the same span
	oldest, newest := firstAgentLogs.Unix(), time.Now().Unix()
	near := func(r *turnRef) int64 { return min(max(r.sec, oldest), newest) }
	first, last := near(&refs[0]), near(&refs[0])
	for i := range refs {
		first, last = min(first, near(&refs[i])), max(last, near(&refs[i]))
	}
	spans := len(refs)/6 + 1
	shift := bits.Len64(uint64(last-first) / uint64(spans))
	starts := make([]int, spans+1)
	for i := range refs {
		starts[(near(&refs[i])-first)>>shift]++
	}
	for i := range spans {
		starts[i+1] += starts[i]
	}
	// the key index is no longer needed, so reuse it for the sort order
	dealt := s.slots[:len(refs)]
	// fill each span backwards, leaving starts at the first entry
	for i := len(refs) - 1; i >= 0; i-- {
		span := (near(&refs[i]) - first) >> shift
		starts[span]--
		dealt[starts[span]] = uint32(i)
	}
	const batch = 64
	eachFile(context.Background(), (spans+batch-1)/batch, func(n int) {
		for span := n * batch; span < min((n+1)*batch, spans); span++ {
			from, to := starts[span], starts[span+1]
			slices.SortFunc(dealt[from:to], func(i, j uint32) int {
				a, b := &refs[i], &refs[j]
				if a.sec != b.sec {
					return cmp.Compare(a.sec, b.sec)
				}
				if a.nsec != b.nsec {
					return cmp.Compare(a.nsec, b.nsec)
				}
				return cmp.Compare(i, j)
			})
			for i := from; i < to; i++ {
				turns[i] = refs[dealt[i]].turn
			}
		}
	})
	return turns
}

func scanScanner(ctx context.Context, scanner Scanner, cacheDir string, since time.Time) scanBatch {
	if logs, ok := scanner.(logScanner); ok {
		return scanLogFiles(ctx, logs, cacheDir, since)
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
	unchanged := func() bool {
		after, afterStable, err := sourceFingerprint(inputs)
		now, nowCacheable := cacheInputsForScanner(scanner)
		return err == nil && afterStable && after == before && nowCacheable && sameCacheInputs(inputs, now)
	}
	if turns, hit := loadScanCache(cachePath, namespace, before); hit && unchanged() {
		return scanBatch{logs: [][]model.Record{turns}, hit: true}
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
		_ = writeScanCache(cachePath, namespace, before, logs...)
	}
	return batch
}

func scanLogFiles(ctx context.Context, scanner logScanner, cacheDir string, since time.Time) (batch scanBatch) {
	if roots := scanner.Roots(); cacheDir != "" && len(roots) > 0 {
		cache := openLogCache(scannerCachePath(cacheDir, "logs", scanner, roots), cacheNamespace(scanner))
		ctx = withFileCache(ctx, cache)
		defer cache.cancel()
		batch.logs, batch.err = scanner.scanLogs(ctx, since)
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
			} else {
				// only Senpi can have more than one session root
				out[i] = &Senpi{roots: distinct}
			}
		}
	}
	return slices.DeleteFunc(out, func(s Scanner) bool { return s == nil }), warnings
}

func moreCompleteUsage(a, b model.Usage) bool {
	if left, right := a.Total(), b.Total(); left != right {
		return left > right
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
