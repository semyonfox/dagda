package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Legacy rollouts lack durable response identities. Keep their historical
// replay fallback separate from structured records and disclose its use.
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

		// session_meta
		ID             string `json:"id"`
		SessionID      string `json:"session_id"`
		ForkedFromID   string `json:"forked_from_id"`
		ParentThreadID string `json:"parent_thread_id"`
		ThreadSource   string `json:"thread_source"`
		CWD            string `json:"cwd"`
		Model          string `json:"model"`
		ModelProvider  string `json:"model_provider"`

		// response_item function_call and custom_tool_call
		Arguments string `json:"arguments"`
		Input     string `json:"input"`

		// event_msg/thread_settings_applied
		ThreadSettings *struct {
			ServiceTier string `json:"service_tier"`
		} `json:"thread_settings"`

		// event_msg/token_count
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
	return mapFiles(ctx, paths, func(path string) []model.Turn {
		return cachedParsedFile(ctx, path, "codex-rollout-v2", func() []model.Turn { return c.scanFile(path) })
	}, emit)
}

// codexFile is a rollout found while walking the roots. The file name carries
// the session id, so it identifies the rollout wherever it lives.
type codexFile struct {
	path string
	size int64
}

func (c *Codex) scanFile(path string) []model.Turn {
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
	for line := range jsonLines(f) {
		if !codexWanted(line) {
			continue
		}
		var r codexRecord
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
	turns := scanCodexLegacy(legacy)
	return append(turns, exact...)
}

// codexMarkers are the type names scanFile keeps. A kept record must contain
// one of them literally, so a line with none is skipped without decoding. That
// drops messages and tool outputs, which hold almost all of a rollout's bytes.
// Tool calls are kept for where they ran. The closing quote keeps their much
// larger _output records out.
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

// codexWantedTypes are the record and payload types scanFile acts on, keyed by
// record type. A nil set means every payload of that record type is kept.
var codexWantedTypes = map[string]map[string]bool{
	"session_meta":       nil,
	"turn_context":       nil,
	"token_usage_record": nil,
	"event_msg":          {"token_count": true, "task_started": true, "turn_started": true, "thread_settings_applied": true},
	"response_item":      {"function_call": true, "custom_tool_call": true},
}

// codexHeaderWanted decides from the start of a line alone. Codex writes the
// record type, then the payload with its own type first, so the decision
// needs about a hundred bytes. Tool output lines run to megabytes, and
// searching all of each one for every marker was most of a cold scan. known
// is false for a line laid out any other way, which falls back to markers.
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

// codexTypeValue returns the first "type" value in b and what follows it.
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

// codexPayloadHead expects the payload object right after the record type.
func codexPayloadHead(b []byte) (body []byte, ok bool) {
	if len(b) == 0 || b[0] != ',' || !bytes.HasPrefix(b[1:], codexPayloadKey) {
		return nil, false
	}
	return b[1+len(codexPayloadKey):], true
}

// codexLeadingType reads a "type" key only when it opens the object.
func codexLeadingType(b []byte) (value, rest []byte, ok bool) {
	if !bytes.HasPrefix(b, codexTypeKey) {
		return nil, nil, false
	}
	return codexTypeValue(b)
}

func scanCodexLegacy(records []codexRecord) []model.Turn {
	var (
		sessionID string
		project   string
		modelID   string
		provider  string
		forked    bool
		subagent  bool
		turns     []codexSnapshot
		replay    codexReplay

		// signature of the previous usage snapshot, see codexSignature
		lastSig string
	)

	for _, r := range records {
		if r.Type == "session_meta" {
			// The first session_meta is this file's own thread. Forked files
			// then write the parent's meta immediately after, which must not
			// overwrite our identity.
			if sessionID == "" {
				sessionID = cmp.Or(r.Payload.ID, r.Payload.SessionID)
				project = r.Payload.CWD
				provider = r.Payload.ModelProvider
				if r.Payload.Model != "" {
					modelID = r.Payload.Model
				}
				subagent = r.Payload.ThreadSource == "subagent"
				forked = subagent || r.Payload.ForkedFromID != "" || r.Payload.ParentThreadID != ""
				if forked {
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
		if r.covered {
			continue
		}
		// input_tokens is GROSS here: it includes cache reads and writes.
		// Netting is required or cache reads get billed twice, once at the
		// input rate and once at the cache-read rate.
		net := lu.Input - lu.Cached - lu.CacheWrite
		if net < 0 {
			net = 0
		}
		usage := model.Usage{
			Input:      net,
			Output:     lu.Output,
			CacheRead:  lu.Cached,
			CacheWrite: lu.CacheWrite,
			Reasoning:  lu.Reasoning,
			// Gross input is the best available proxy for prompt size, which
			// is what drives long-context tier pricing.
			ContextTokens: lu.Input,
		}
		usage, ok := usage.Sanitize()
		if !ok || usage.IsZero() {
			continue // corrupt or empty record
		}

		turn := codexSnapshot{Turn: model.Turn{
			SessionID:       sessionID,
			Agent:           model.AgentCodex,
			Timestamp:       parseTime(r.Timestamp),
			Model:           modelID,
			Provider:        provider,
			Project:         project,
			CommandDir:      r.commandDir,
			Usage:           usage,
			Subagent:        subagent,
			ReplayHeuristic: forked,
			ServiceTier:     r.tier,
		}, repeat: repeat}

		turns = append(turns, replay.admit(turn)...)
	}
	turns = append(turns, replay.settle()...)

	// repeats stay in the sequence until keys are assigned, so dropping them
	// leaves the keys of the kept turns unchanged
	all := make([]model.Turn, len(turns))
	for i := range turns {
		all[i] = turns[i].Turn
	}
	backfillModels(all)
	var kept []model.Turn
	for i := range all {
		all[i].Key = codexKey(sessionID, i+1)
		if !turns[i].repeat {
			kept = append(kept, all[i])
		}
	}
	return kept
}

// codexReplayPhase is where a legacy rollout stands against the replayed
// parent history a fork opens with.
type codexReplayPhase uint8

const (
	// replayNone: not a fork, or the rollout already had usage when it said it
	// was one. Every turn counts.
	replayNone codexReplayPhase = iota
	// replayHolding: a fork still inside its opening burst. Turns are held
	// until the first real pause shows where the inherited history ends.
	replayHolding
	// replaySettled: the burst is decided and every later turn counts.
	replaySettled
)

// codexReplay drops the burst of parent history a forked rollout replays
// before its own work. The only transitions are
//
//	none    -open->   holding   (fork meta before any usage)
//	holding -pause->  settled   (dated turn replayGap after the last dated one)
//	holding -settle-> settled   (end of file)
//
// The gap is measured between dated turns only. An undated turn is held but
// cannot end the burst, since a zero time looks like a pause from anything.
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

// admit returns the turns that count now that turn has arrived.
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

// settle decides the held run. More than one densely packed leading event is
// inherited history and is dropped; a single event is this thread's own first
// call and is kept.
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

// codexSnapshot is a legacy token_count turn before repeats are dropped.
type codexSnapshot struct {
	model.Turn
	repeat bool
}

// codexSignature identifies a token_count snapshot. Codex re-emits the same
// snapshot seconds or minutes later without a new call, and only the
// cumulative total shows it: it moves with every real call. Rollouts without
// totals fall back to comparing the per-call usage.
func codexSignature(total *codexUsage, last codexUsage) string {
	if total != nil {
		return fmt.Sprintf("total:%+v", *total)
	}
	return fmt.Sprintf("last:%+v", last)
}

// backfillModels fills in turns logged before the first turn_context named a
// model. Codex writes turn_context at the start of a turn, but 61 of the
// audited machine's rollouts emit a token_count first, leaving the opening
// calls modelless — and an unnamed model is an unpriced turn, which silently
// dropped 1.03B tokens out of the totals.
//
// The fill runs backwards from the first known model, which is the model those
// calls were served by: a thread does not change model between a call and the
// context record that follows it.
func backfillModels(turns []model.Turn) {
	firstKnown := -1
	for i := range turns {
		if turns[i].Model != "" {
			firstKnown = i
			break
		}
	}
	if firstKnown <= 0 {
		return // every turn already has one, or none does
	}
	for i := range firstKnown {
		turns[i].Model = turns[firstKnown].Model
	}
}

// codexKey identifies a legacy event within a session after replay filtering.
func codexKey(sessionID string, seq int) string {
	if sessionID == "" {
		return ""
	}
	return "codex|" + sessionID + "|" + strconv.Itoa(seq)
}
