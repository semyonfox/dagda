package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const replayGap = time.Second

// Codex reads rollout history, preferring persisted token_usage_record entries
// when available. Older turns retain a separately labelled token_count fallback.
type Codex struct {
	root string
	// extra holds the homes agent hosts such as T3 Code, Orca and Paradev run
	// codex under
	extra []string
}

func NewCodex() *Codex {
	c := &Codex{root: envDir("CODEX_HOME", ".codex")}
	// an explicit CODEX_HOME means exactly that home, as it does for codex
	if os.Getenv("CODEX_HOME") == "" {
		if home := homeDir(); home != "" {
			c.extra = append(t3CodexHomes(home), hostCodexHomes(home)...)
		}
	}
	return c
}

func (c *Codex) Agent() model.Agent { return model.AgentCodex }

func (c *Codex) Roots() []string {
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

type codexRecord struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type       string      `json:"type"`
		ThreadID   string      `json:"thread_id"`
		TurnID     string      `json:"turn_id"`
		ResponseID string      `json:"response_id"`
		Usage      *codexUsage `json:"usage"`

		ID             string `json:"id"`
		SessionID      string `json:"session_id"`
		ForkedFromID   string `json:"forked_from_id"`
		ParentThreadID string `json:"parent_thread_id"`
		ThreadSource   string `json:"thread_source"`
		CWD            string `json:"cwd"`
		Git            *struct {
			Branch string `json:"branch"`
		} `json:"git"`
		Model         string `json:"model"`
		ModelProvider string `json:"model_provider"`

		Arguments string `json:"arguments"`
		Input     string `json:"input"`

		ThreadSettings *struct {
			ServiceTier string `json:"service_tier"`
		} `json:"thread_settings"`

		Info *struct {
			Total   *codexUsage `json:"total_token_usage"`
			Last    *codexUsage `json:"last_token_usage"`
			Context int64       `json:"model_context_window"`
		} `json:"info"`
	} `json:"payload"`

	// covered marks a token_count whose call a structured record already
	// counts. It still sets the baseline for spotting repeats.
	covered bool

	// commandDir is where the tool calls of the response this usage record
	// closes explicitly worked, if anywhere.
	commandDir string

	// tier is the service tier the thread settings had applied when this
	// usage record was written.
	tier string
}

func (c *Codex) Scan(ctx context.Context, emit func(model.Turn)) error {
	roots := c.Roots()
	if len(roots) == 0 {
		return nil
	}
	// a rollout caught mid-move can sit in both roots. Keep the larger copy,
	// which holds every call the smaller one does
	files := map[string]codexFile{}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // an unreadable subtree is skipped, not fatal
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
				return nil
			}
			var size int64
			if info, err := os.Stat(path); err == nil {
				size = info.Size()
			}
			if kept, dup := files[name]; !dup || size > kept.size {
				files[name] = codexFile{path: path, size: size}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	paths := make([]string, 0, len(files))
	for _, f := range files {
		paths = append(paths, f.path)
	}
	sort.Strings(paths)
	parents := newCodexParents(files)
	return mapFiles(ctx, paths, func(path string) []model.Turn {
		// a fork's turns depend on its parent, so the cache has to watch both
		var evidence []string
		parent := parents.of(path)
		if parent != "" {
			evidence = []string{parent}
		}
		return cachedParsedFile(ctx, path, "codex-rollout-v3", func() []model.Turn {
			return c.scanFile(path, func() []codexCount { return parents.counts(parent) })
		}, evidence...)
	}, emit)
}

type codexFile struct {
	path string
	size int64
}

func (c *Codex) scanFile(path string, parent func() []codexCount) []model.Turn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	home, _ := os.UserHomeDir()
	// a response's tool calls come before its token_usage_record and its
	// token_count, so each kind takes the location once and then clears it
	var forRecord, forCount string
	// thread settings apply to every call after them until changed. A rollout
	// written before codex logged them leaves calls at the standard tier
	var tier string
	var records []codexRecord
	var r codexRecord
	for line := range jsonLines(f) {
		if !codexWanted(line) {
			continue
		}
		r = codexRecord{}
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		switch r.Type {
		case "response_item":
			if r.Payload.Type == "function_call" || r.Payload.Type == "custom_tool_call" {
				if dir := commandDir(cmp.Or(r.Payload.Arguments, r.Payload.Input), home); dir != "" {
					forRecord, forCount = dir, dir
				}
			}
		case "token_usage_record":
			r.commandDir, forRecord = forRecord, ""
			r.tier = tier
			records = append(records, r)
		case "session_meta", "turn_context":
			records = append(records, r)
		case "event_msg":
			switch r.Payload.Type {
			case "token_count":
				r.commandDir, forCount = forCount, ""
				r.tier = tier
				records = append(records, r)
			case "thread_settings_applied":
				if r.Payload.ThreadSettings != nil {
					tier = codexServiceTier(r.Payload.ThreadSettings.ServiceTier)
				}
			case "task_started", "turn_started":
				records = append(records, r)
			}
		}
	}
	legacy, exact := codexStructured(records)
	turns := scanCodexLegacy(legacy, parent)
	return append(turns, exact...)
}

var codexMarkers = [][]byte{
	[]byte(`"session_meta"`), []byte(`"turn_context"`), []byte(`"token_usage_record"`),
	[]byte(`"token_count"`), []byte(`"task_started"`), []byte(`"turn_started"`),
	[]byte(`"function_call"`), []byte(`"custom_tool_call"`), []byte(`"thread_settings_applied"`),
}

// codexServiceTier maps codex's service_tier setting onto the billing tier
// names pricing uses. Codex calls priority processing "fast" in its ui.
func codexServiceTier(setting string) string {
	switch setting {
	case "priority", "fast":
		return "priority"
	case "ultrafast":
		return "ultrafast"
	default:
		return ""
	}
}

func codexWanted(line []byte) bool {
	if keep, known := codexHeaderWanted(line); known {
		return keep
	}
	for _, marker := range codexMarkers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

var codexWantedTypes = map[string]map[string]bool{
	"session_meta":       nil,
	"turn_context":       nil,
	"token_usage_record": nil,
	"event_msg":          {"token_count": true, "task_started": true, "turn_started": true, "thread_settings_applied": true},
	"response_item":      {"function_call": true, "custom_tool_call": true},
}

func codexHeaderWanted(line []byte) (keep, known bool) {
	head := line[:min(len(line), 256)]
	top, rest, ok := codexTypeValue(head)
	if !ok {
		return false, false
	}
	body, ok := codexPayloadHead(rest)
	if !ok {
		return false, false
	}
	payloads, listed := codexWantedTypes[string(top)]
	if !listed {
		return false, true
	}
	if payloads == nil {
		return true, true
	}
	payloadType, _, ok := codexLeadingType(body)
	if !ok {
		return false, false
	}
	return payloads[string(payloadType)], true
}

var (
	codexTypeKey    = []byte(`"type":"`)
	codexPayloadKey = []byte(`"payload":{`)
)

func codexTypeValue(b []byte) (value, rest []byte, ok bool) {
	i := bytes.Index(b, codexTypeKey)
	if i < 0 {
		return nil, nil, false
	}
	b = b[i+len(codexTypeKey):]
	end := bytes.IndexByte(b, '"')
	if end < 0 {
		return nil, nil, false
	}
	return b[:end], b[end+1:], true
}

func codexPayloadHead(b []byte) (body []byte, ok bool) {
	if len(b) == 0 || b[0] != ',' || !bytes.HasPrefix(b[1:], codexPayloadKey) {
		return nil, false
	}
	return b[1+len(codexPayloadKey):], true
}

func codexLeadingType(b []byte) (value, rest []byte, ok bool) {
	if !bytes.HasPrefix(b, codexTypeKey) {
		return nil, nil, false
	}
	return codexTypeValue(b)
}

func scanCodexLegacy(records []codexRecord, parent func() []codexCount) []model.Turn {
	var (
		sessionID string
		project   string
		branch    string
		modelID   string
		provider  string
		forked    bool
		subagent  bool
		turns     []codexSnapshot
		replay    codexReplay

		lastSig codexSig
		counts  int // token counts read, for the inherited prefix
		seq     int // position a call's key is built from
	)
	inherited, proven := codexInherited(records, parent)

	for _, r := range records {
		if r.Type == "session_meta" {
			if sessionID == "" {
				sessionID = cmp.Or(r.Payload.ID, r.Payload.SessionID)
				project = r.Payload.CWD
				if r.Payload.Git != nil {
					branch = gitBranch(r.Payload.Git.Branch)
				}
				provider = r.Payload.ModelProvider
				if r.Payload.Model != "" {
					modelID = r.Payload.Model
				}
				subagent = r.Payload.ThreadSource == "subagent"
				forked = subagent || r.Payload.ForkedFromID != "" || r.Payload.ParentThreadID != ""
				if forked && !proven {
					replay.open()
				}
			}
			continue
		}

		// turn_context carries the model in force for the coming turn, which
		// can differ from session_meta when the user switches mid-thread.
		if r.Type == "turn_context" {
			if r.Payload.Model != "" {
				modelID = r.Payload.Model
			}
			if r.Payload.CWD != "" {
				project = r.Payload.CWD
			}
			continue
		}

		if r.Payload.Type != "token_count" || r.Payload.Info == nil || r.Payload.Info.Last == nil {
			continue
		}
		lu := *r.Payload.Info.Last
		sig := codexSignature(r.Payload.Info.Total, lu)
		repeat := sig == lastSig
		lastSig = sig
		counts++
		if r.covered {
			continue
		}
		// Skip a snapshot whose cache is negative or larger than gross input.
		usage, ok := structuredCodexUsage(lu)
		if !ok {
			continue
		}
		// dropped history still takes a position, so a call has the same key on
		// a machine that has the parent and one that does not
		seq++
		if counts <= inherited {
			continue
		}

		turn := codexSnapshot{Turn: model.Turn{
			SessionID:       sessionID,
			Agent:           model.AgentCodex,
			Timestamp:       parseTime(r.Timestamp),
			Model:           modelID,
			Provider:        provider,
			Project:         project,
			Branch:          branch,
			CommandDir:      r.commandDir,
			Usage:           usage,
			Subagent:        subagent,
			ReplayHeuristic: forked && !proven,
			ServiceTier:     r.tier,
		}, seq: seq, repeat: repeat}

		turns = append(turns, replay.admit(turn)...)
	}
	turns = append(turns, replay.settle()...)

	all := make([]model.Turn, len(turns))
	for i := range turns {
		all[i] = turns[i].Turn
	}
	backfillModels(all)
	n := 0
	for i := range all {
		all[i].Key = codexKey(sessionID, turns[i].seq)
		if !turns[i].repeat {
			all[n] = all[i]
			n++
		}
	}
	return all[:n]
}

type codexReplayPhase uint8

const (
	replayNone codexReplayPhase = iota
	replayHolding
	replaySettled
)

type codexReplay struct {
	phase  codexReplayPhase
	held   []codexSnapshot
	clock  time.Time // last dated held turn, zero until one arrives
	opened bool      // a turn was admitted, so a burst can no longer open
}

func (r *codexReplay) open() {
	if r.phase == replayNone && !r.opened {
		r.phase = replayHolding
	}
}

func (r *codexReplay) admit(turn codexSnapshot) []codexSnapshot {
	r.opened = true
	if r.phase != replayHolding {
		return []codexSnapshot{turn}
	}
	ts := turn.Timestamp
	if !ts.IsZero() && !r.clock.IsZero() && ts.Sub(r.clock) >= replayGap {
		return append(r.settle(), turn)
	}
	if !ts.IsZero() {
		r.clock = ts
	}
	r.held = append(r.held, turn)
	return nil
}

// a singleton is ambiguous, so keep it until a replay burst has more than one event
func (r *codexReplay) settle() []codexSnapshot {
	if r.phase != replayHolding {
		return nil
	}
	r.phase = replaySettled
	held := r.held
	r.held = nil
	if len(held) == 1 {
		return held
	}
	return nil
}

type codexSnapshot struct {
	model.Turn
	seq    int
	repeat bool
}

type codexSig struct {
	set      bool
	hasTotal bool
	usage    codexUsage
}

func codexSignature(total *codexUsage, last codexUsage) codexSig {
	if total != nil {
		return codexSig{set: true, hasTotal: true, usage: *total}
	}
	return codexSig{set: true, usage: last}
}

func backfillModels(turns []model.Turn) {
	firstKnown := -1
	for i := range turns {
		if turns[i].Model != "" {
			firstKnown = i
			break
		}
	}
	if firstKnown <= 0 {
		return
	}
	for i := range firstKnown {
		turns[i].Model = turns[firstKnown].Model
	}
}

func codexKey(sessionID string, seq int) string {
	if sessionID == "" {
		return ""
	}
	return "codex|" + sessionID + "|" + strconv.Itoa(seq)
}
