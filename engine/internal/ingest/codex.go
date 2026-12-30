package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Codex reads rollout history, preferring persisted token_usage_record entries
// when available. Older turns retain a separately labelled token_count fallback.
type Codex struct {
	root string
	// extra holds the homes agent hosts such as T3 Code, Orca and Paradev run
	// codex under
	extra   []string
	samples string
	windows *windowScan
}

func NewCodex() *Codex {
	return new(discovery).codex()
}

func (d *discovery) codex() *Codex {
	c := &Codex{root: envDir("CODEX_HOME", ".codex")}
	// an explicit CODEX_HOME means exactly that home, as it does for codex
	if os.Getenv("CODEX_HOME") == "" {
		if home := homeDir(); home != "" {
			c.extra = append(d.t3Homes(home, "codex"), d.hostCodexHomes(home)...)
			c.samples = existingDir(filepath.Join(t3Base(home), "userdata", "usage", "codex-samples"))
		}
	}
	return c
}

func (c *Codex) Agent() model.Agent { return model.AgentCodex }

func (c *Codex) Roots() []string {
	roots := c.rolloutRoots()
	if c.samples != "" {
		roots = append(roots, c.samples)
	}
	return roots
}

func (c *Codex) rolloutRoots() []string {
	// T3 Code and the Codex app move finished rollouts into archived_sessions,
	// so reading only sessions loses their usage after the fact
	var roots []string
	seen := make(map[string]bool)
	for _, home := range append([]string{c.root}, c.extra...) {
		if home == "" {
			continue
		}
		for _, name := range []string{"sessions", "archived_sessions"} {
			d := existingDir(filepath.Join(home, name))
			if d == "" {
				continue
			}
			if resolved, err := filepath.EvalSymlinks(d); err == nil {
				if seen[resolved] {
					continue
				}
				seen[resolved] = true
				// WalkDir skips a symlink at the root
				d = resolved
			}
			roots = append(roots, d)
		}
	}
	return roots
}

type codexUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

type codexInfo struct {
	Total   *codexUsage `json:"total_token_usage"`
	Last    *codexUsage `json:"last_token_usage"`
	Context int64       `json:"model_context_window"`
}

type codexRecord struct {
	Timestamp logTime `json:"timestamp"`
	Type      string  `json:"type"`
	Payload   struct {
		Type       string      `json:"type"`
		ThreadID   string      `json:"thread_id"`
		TurnID     string      `json:"turn_id"`
		ResponseID string      `json:"response_id"`
		Usage      *codexUsage `json:"usage"`

		ID             string      `json:"id"`
		SessionID      string      `json:"session_id"`
		ForkedFromID   string      `json:"forked_from_id"`
		ParentThreadID string      `json:"parent_thread_id"`
		ThreadSource   string      `json:"thread_source"`
		Source         codexSource `json:"source"`
		CWD            string      `json:"cwd"`
		Git            *struct {
			Branch string `json:"branch"`
		} `json:"git"`
		Model         string `json:"model"`
		ModelProvider string `json:"model_provider"`

		State *struct {
			Model struct {
				Model string `json:"model"`
			} `json:"model"`
		} `json:"state"`

		Arguments json.RawMessage `json:"arguments"`
		Input     json.RawMessage `json:"input"`

		ThreadSettings *struct {
			ServiceTier string `json:"service_tier"`
		} `json:"thread_settings"`

		Info *codexInfo `json:"info"`
	} `json:"payload"`
}

// the decoder borrows these counters only until it has read the next line
type codexRepeats struct {
	thread, turn, model, cwd repeated
	counts                   codexCounts
	usage                    codexUsage
}
type codexCounts struct {
	info        codexInfo
	total, last codexUsage
}

func (c *Codex) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, c, emit)
}

func (c *Codex) walk(ctx context.Context, visit func(string, string, bool)) error {
	paths, err := logPaths(ctx, c.rolloutRoots(), func(name string) bool {
		_, _, ok := codexRolloutName(name)
		return ok
	})
	for _, path := range paths {
		name, packed, _ := codexRolloutName(filepath.Base(path))
		visit(path, name, packed)
	}
	return err
}

func (c *Codex) scanLogs(ctx context.Context, since time.Time) ([][]model.Record, error) {
	// a rollout caught mid-move can sit in both roots. Keep the larger copy,
	// which holds every call the smaller one does
	files := map[string]codexFile{}
	if scan := c.windows; scan != nil {
		*scan = windowScan{files: make([]windowFile, 0, codexPlanFiles)}
		if cache, _ := ctx.Value(fileCacheContextKey{}).(*logCache); cache != nil {
			scan.indexPath = cache.path + ".windows"
			scan.index = loadLimitIndex(scan.indexPath)
		}
	}
	walkErr := c.walk(ctx, func(path, name string, packed bool) {
		if c.windows != nil {
			c.windows.add(path, packed)
		}
		file := codexFile{path: path, packed: packed}
		if kept, dup := files[name]; !dup || file.beats(kept) {
			files[name] = file
		}
	})
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.path)
	}
	sort.Strings(paths)
	parents := newCodexParents(files)
	// T3 saves ephemeral thread/sample receipts outside native rollouts.
	// Read them last so a native copy supplies the project and branch
	var sampleErr error
	if c.samples != "" {
		var samples []string
		samples, sampleErr = jsonlPaths(ctx, c.samples)
		paths = append(paths, samples...)
	}
	logs, parseErr := readLogs(ctx, paths, since, logParser{
		group: codexThread, name: "codex-rollout-v5", stamp: parents.stamp,
		parse: func(path string, r io.Reader) ([]model.Record, string, error) {
			plain, closeLog, err := codexText(path, r)
			if err != nil {
				return nil, "", err
			}
			defer closeLog()
			turns, parent, err := c.scanLog(plain, parents.lookup(path), nil, c.windows.track(path))
			if err != nil {
				err = fmt.Errorf("codex %s: %w", filepath.Base(path), err)
			}
			return turns, parent, err
		},
		extend: func(log *cachedLog, f *os.File, old logPrefix) ([]model.Record, error) {
			return c.growingLog(log, f, old, parents.lookup(log.path))
		},
	})
	separateRollouts(ctx, paths, logs)
	return logs, errors.Join(walkErr, sampleErr, parseErr)
}

// thread/revert leaves the old rollout intact. Position one in the
// replacement is a different call even though session_meta.id is unchanged
func separateRollouts(ctx context.Context, paths []string, logs [][]model.Record) {
	var originals map[string][]model.Record
	for i, log := range logs {
		thread, id, ok := strings.Cut(codexRolloutID(paths[i]), "_")
		if !ok || id == "" || len(log) == 0 {
			continue
		}
		if originals == nil {
			originals = make(map[string][]model.Record, len(logs))
			for j := range logs {
				originals[codexRolloutID(paths[j])] = logs[j]
			}
		}
		original := originals[thread]
		changed := false
		for j := range log {
			call := &log[j]
			if j < len(original) && call.Key == original[j].Key && call.Timestamp.Equal(original[j].Timestamp) && call.Usage == original[j].Usage {
				continue
			}
			if call.SessionID == thread && strings.HasPrefix(call.Key, "codex|") {
				call.Key += "|" + id
				changed = true
			}
		}
		if changed {
			revisedLog(ctx, i)
		}
	}
}

type codexFile struct {
	path   string
	packed bool
}

func (f codexFile) size() int64 {
	info, err := os.Stat(f.path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// beats prefers a plain rollout over its compressed copy, whose size says
// nothing about how many calls it holds.
func (f codexFile) beats(kept codexFile) bool {
	if f.packed != kept.packed {
		return kept.packed
	}
	return f.size() > kept.size()
}

// codexRolloutName returns a rollout's name without the .zst codex adds when
// it compresses an old one.
func codexRolloutName(file string) (name string, packed, ok bool) {
	name, packed = strings.CutSuffix(file, ".zst")
	return name, packed, strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, ".jsonl")
}

func openCodexRollout(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r, closeText, err := codexText(path, f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return openRollout{r, func() error { closeText(); return f.Close() }}, nil
}

type openRollout struct {
	io.Reader
	close func() error
}

func (l openRollout) Close() error { return l.close() }

// one synchronous decoder per worker can serve successive rollouts
var rolloutDecoders sync.Pool

// codexText unpacks a compressed rollout and leaves a plain one alone.
func codexText(path string, r io.Reader) (io.Reader, func(), error) {
	if !strings.HasSuffix(path, ".zst") {
		return r, func() {}, nil
	}
	if f, ok := r.(*os.File); ok {
		if info, err := f.Stat(); err == nil && info.Size() == 0 {
			return nil, nil, fmt.Errorf("codex %s: empty compressed rollout", filepath.Base(path))
		}
	}
	d, _ := rolloutDecoders.Get().(*zstd.Decoder)
	var err error
	if d == nil {
		d, err = zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
	} else {
		err = d.Reset(r)
	}
	if err != nil {
		return nil, nil, err
	}
	return d, func() {
		if d.Reset(nil) == nil {
			rolloutDecoders.Put(d)
		}
	}, nil
}

// a legacy count cannot be priced until we know whether the rest of the
// turn supersedes it and whether a parent thread already counted it
type codexSnapshot struct {
	count            codexCount
	at               time.Time
	dir, tier        string
	model, project   string
	header           *codexSession
	covered, bridged bool
}

type codexSession struct {
	id, provider, branch           string
	subagent, forked, copiedHeader bool
}

var codexScratch = sync.Pool{New: func() any { return new([]codexSnapshot) }}

// scanLog reads one rollout. parentOf finds the counts of the thread a fork
// came from, and the thread is returned because the calls depend on it.
func (c *Codex) scanLog(log io.Reader, parentOf func(thread string) func() []codexCount, progress *rolloutProgress, hint *limitCandidate) (calls []model.Record, forkOf string, err error) {
	home, _ := os.UserHomeDir()
	// a response's tool calls come before its token_usage_record and its
	// token_count, so each kind takes the location once and then clears it
	var forRecord, forCount string
	// thread settings apply to every call after them until changed. A rollout
	// written before codex logged them leaves calls at the standard tier
	var tier string
	scratch := codexScratch.Get().(*[]codexSnapshot)
	records := (*scratch)[:0]
	defer func() {
		clear(records)
		*scratch = records[:0]
		codexScratch.Put(scratch)
	}()
	var last codexRepeats
	var replies codexResponses
	var legacyModel, legacyProject string
	var session codexSession
	var r codexRecord
	// newer rollouts can name the model only in world_state, which also carries
	// a lot of prompt text, so it's decoded only until a model is known
	modelKnown := false
	var structured, awaitCount bool
	var reported int
	var parent func() []codexCount
	resuming := progress != nil && progress.prior != nil
	if resuming {
		p := progress.prior
		tier, modelKnown = p.ServiceTier, true
		session = codexSession{id: p.SessionID, provider: p.Provider, branch: p.Branch}
		legacyModel, legacyProject = p.Model, p.Project
		replies.model, replies.project = legacyModel, legacyProject
		replies.active, replies.covered = progress.TurnID, true
		replies.previous = p.Usage
	}
	var sawHeader bool
	skipUnneeded := func(head []byte) bool {
		h, ok := readCodexHead(head)
		return ok && !h.wanted(nil, modelKnown)
	}
	// an ignored tool output can span buffers. If it might also carry
	// limits, leave it to the full decoder.
	var issues int
	pos := &lineCursor{}
	if hint != nil {
		pos.ignored = func(part []byte, continued bool) {
			if hint != nil && hasRateLimits(part, continued) {
				hint = nil
			}
		}
	}
	for line := range locatedLines(log, skipUnneeded, pos) {
		if hint != nil && !hint.observe(line, pos.lineSpan) {
			hint = nil
		}
		head, wanted := codexWanted(line, modelKnown)
		if !wanted {
			continue
		}
		if !r.read(line, head, &last) {
			r = codexRecord{}
			if json.Unmarshal(line, &r) != nil {
				if bytes.Contains(line, []byte(`"token_count"`)) || bytes.Contains(line, []byte(`"token_usage_record"`)) {
					issues++
				}
				continue
			}
		}
		if r.Type == "session_meta" && !sawHeader {
			if resuming {
				return nil, "", nil
			}
			sawHeader = true
			p := &r.Payload
			if p.Source.parent != "" {
				p.ThreadSource = cmp.Or(p.ThreadSource, "subagent")
				p.ParentThreadID = cmp.Or(p.ParentThreadID, p.Source.parent)
			}
			forkOf = cmp.Or(p.ForkedFromID, p.ParentThreadID)
			if forkOf != "" && parentOf != nil {
				parent = parentOf(forkOf)
			}
		}
		p := &r.Payload
		switch r.Type {
		case "response_item":
			if p.Type == "function_call" || p.Type == "custom_tool_call" {
				text := p.Arguments
				if len(text) == 0 || string(text) == `""` || isNull(text) {
					text = p.Input
				}
				if dir := quotedLocation(text, home, commandDir); dir != "" {
					forRecord, forCount = dir, dir
				}
			}
		case "token_usage_record":
			structured = true
			if p.Usage == nil || !p.Usage.balanced() {
				issues++
			}
			before := len(replies.exact)
			replies.accept(records, &r, session, forRecord, tier)
			awaitCount = len(replies.exact) > before
			forRecord = ""
		case "session_meta":
			modelKnown = modelKnown || p.Model != ""
			if session.id == "" {
				session.id = cmp.Or(p.ID, p.SessionID)
				session.provider = p.ModelProvider
				if p.Git != nil {
					session.branch = gitBranch(p.Git.Branch)
				}
				session.subagent = p.ThreadSource == "subagent"
				session.forked = session.subagent || p.ForkedFromID != "" || p.ParentThreadID != ""
				replies.model, replies.project = p.Model, p.CWD
				legacyModel, legacyProject = cmp.Or(p.Model, legacyModel), p.CWD
				header := session
				records = append(records, codexSnapshot{header: &header, at: r.Timestamp.Time})
			} else if forkOf != "" && p.ID == forkOf && len(records) > 0 && records[0].header != nil {
				records[0].header.copiedHeader = true
			}
		case "turn_context":
			modelKnown = modelKnown || p.Model != ""
			legacyModel, legacyProject = cmp.Or(p.Model, legacyModel), cmp.Or(p.CWD, legacyProject)
			replies.begin(records, p.TurnID, p.Model, p.CWD)
		case "world_state":
			if p.State != nil && p.State.Model.Model != "" {
				modelKnown = true
				legacyModel = cmp.Or(legacyModel, p.State.Model.Model)
				replies.model = cmp.Or(replies.model, p.State.Model.Model)
			}
		case "event_msg":
			switch p.Type {
			case "token_count":
				replies.observed = true
				if count, ok := codexCountOf(&r); ok {
					// the ledger and its counter can be timestamped separately
					if awaitCount && len(replies.exact) > 0 {
						t := &replies.exact[len(replies.exact)-1]
						if !r.Timestamp.IsZero() && !t.Timestamp.Equal(r.Timestamp.Time) {
							if u, ok := structuredCodexUsage(count.last); ok && t.Usage == u {
								t.Coverage = &model.Coverage{CounterDelay: r.Timestamp.Sub(t.Timestamp)}
							}
						}
						awaitCount = false
					}
					if len(records) == cap(records) && len(records) >= minTurnSpace {
						records = slices.Grow(records, min(len(records)*2, 16<<10))
					}
					covered := replies.pending > 0 && replies.reconcile(records, count, r.Timestamp.Time)
					bridged := false
					if !replies.covered && !covered && reported < len(replies.exact) && replies.pending == 0 {
						bridged = bridgesCounter(records, count, replies.exact[reported:])
					}
					if replies.pending == 0 {
						reported = len(replies.exact)
					}
					records = append(records, codexSnapshot{covered: covered, bridged: bridged, count: count, at: r.Timestamp.Time, model: legacyModel, project: legacyProject, dir: forCount, tier: tier})
				} else if p.Info != nil && p.Info.Total != nil {
					issues++
				}
				forCount = ""
			case "thread_settings_applied":
				if p.ThreadSettings != nil {
					tier = codexServiceTier(p.ThreadSettings.ServiceTier)
				}
			case "task_started", "turn_started":
				replies.begin(records, p.TurnID, p.Model, p.CWD)
			}
		}
	}
	if hint != nil {
		hint.ready = pos.done
	}
	defer func() {
		if pos.err != nil {
			err = fmt.Errorf("incomplete rollout: %w", pos.err)
		}
		var odd error
		if issues > 0 {
			odd = fmt.Errorf("%d malformed or inconsistent usage records, totals may be incomplete", issues)
		}
		if replies.unverified > 0 {
			odd = errors.Join(odd, fmt.Errorf("could not verify %d anonymous requests against the token counts", replies.unverified))
		}
		if err == nil && odd != nil {
			err = logWarning{odd.Error()}
		} else {
			err = errors.Join(err, odd)
		}
	}()

	if replies.pending > 0 {
		replies.dropPending()
	}
	if replies.space != nil {
		replies.exact = replies.space.keep(replies.exact)
	}
	if resuming && (progress.Sequence != 0 && structured || replies.anonymous > 0) {
		// a structured call can replace a legacy count in the prefix
		return nil, "", nil
	}
	exactOnly := resuming && progress.Sequence == 0
	exact := replies.exact
	if structured || exactOnly {
		replies.end(records)
		backfillModels(exact)
		if progress != nil {
			if replies.covered && replies.anonymous == 0 && !replies.missing && !session.subagent && progress.matches(exact, replies.model, replies.project) {
				progress.TurnID = replies.active
				progress.ready = true
			}
			progress.finish(exact, forRecord, tier, modelKnown)
		}
		if exactOnly || !replies.missing {
			return exact, forkOf, nil
		}
	}
	space := newTurnSpace()
	buf := space.free
	if !structured {
		buf = slices.Grow(buf, len(records))
	}
	legacyProgress := progress
	if structured {
		legacyProgress = nil
	}
	legacy := space.keep(scanCodexLegacy(records, parent, buf, legacyProgress, legacyModel, legacyProject, &issues))
	if legacyProgress != nil {
		legacyProgress.finish(legacy, forCount, tier, modelKnown)
	} else if progress != nil && len(legacy) > 0 {
		progress.ready = false
	}
	if len(legacy) == 0 {
		return exact, forkOf, nil
	}
	if len(exact) == 0 {
		return legacy, forkOf, nil
	}
	return slices.Concat(legacy, exact), forkOf, nil
}

// read fills r from an ordinary line and reports false for anything it would
// rather leave to encoding/json. Strings a rollout repeats are shared with the
// record before.
