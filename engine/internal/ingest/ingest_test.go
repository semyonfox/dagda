package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func claudeLog(t testing.TB, path string) []model.Turn {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return turnValues((&Claude{}).scanLog(bytes.NewReader(raw), ""))
}

func codexLog(t testing.TB, path string) []model.Turn {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	turns, _, _ := (&Codex{}).scanLog(bytes.NewReader(raw), nil, nil, nil)
	return turnValues(turns)
}

func writeFile(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, s Scanner) []model.Turn {
	t.Helper()
	var turns []model.Turn
	if err := s.Scan(context.Background(), func(x model.Turn) { turns = append(turns, x) }); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return turns
}

func totalOut[T model.Turn | *model.Turn | *model.Record](turns []T) int64 {
	return sumUsage(turns).Output
}

func TestAllRegistersSupportedReaders(t *testing.T) {
	isolateProviderDiscovery(t)
	registered := make(map[model.Agent]bool)
	for _, scanner := range All() {
		registered[scanner.Agent()] = true
	}
	for _, agent := range []model.Agent{
		model.AgentClaude,
		model.AgentCodex,
		model.AgentCopilot,
		model.AgentGrok,
		model.AgentAntigravity,
		model.AgentHermes,
		model.AgentOpenCode,
		model.AgentGemini,
		model.AgentPi,
	} {
		if !registered[agent] {
			t.Errorf("%s reader is not registered", agent)
		}
	}
}

func claudeLine(msgID, reqID, model, ts string, in, out, cr, cw int64) string {
	return `{"type":"assistant","timestamp":"` + ts + `","requestId":"` + reqID +
		`","sessionId":"s1","cwd":"/proj","message":{"id":"` + msgID + `","model":"` + model +
		`","usage":{"input_tokens":` + itoa(in) + `,"output_tokens":` + itoa(out) +
		`,"cache_read_input_tokens":` + itoa(cr) + `,"cache_creation_input_tokens":` + itoa(cw) + `}}}`
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func newClaudeAt(root string) *Claude {
	return &Claude{roots: []string{filepath.Join(root, "projects")}}
}

// forked and resumed Claude transcripts repeat assistant messages verbatim
func TestClaudeDedupsReplayedCalls(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")

	original := claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 10, 100, 1000, 50)
	second := claudeLine("msg_2", "req_2", "claude-opus-5", "2026-08-01T10:05:00Z", 20, 200, 2000, 60)
	writeFile(t, filepath.Join(proj, "sessionA.jsonl"), original, second)
	writeFile(t, filepath.Join(proj, "sessionB.jsonl"), original, second,
		claudeLine("msg_3", "req_3", "claude-opus-5", "2026-08-01T11:00:00Z", 30, 300, 3000, 70))

	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(res.Turns), 3; got != want {
		t.Fatalf("kept %d turns, want %d", got, want)
	}
	if got, want := res.Duplicates, 2; got != want {
		t.Errorf("dropped %d duplicates, want %d", got, want)
	}
	if got, want := totalOut(res.Turns), int64(600); got != want {
		t.Errorf("output = %d, want %d", got, want)
	}
}

func TestClaudeForkKeepsMissingParentCallsOnce(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "proj")
	line := func(id, req, session string, output int64) string {
		raw := claudeLine(id, req, "claude-opus-5", "2026-08-01T10:00:00Z", 5, output, 0, 0)
		return strings.Replace(raw, `"sessionId":"s1"`, `"sessionId":"`+session+`"`, 1)
	}
	fork := func(id, req string, output int64) string {
		return `{"forkedFrom":{"sessionId":"parent","messageUuid":"old"},` + line(id, req, "child", output)[1:]
	}
	writeFile(t, filepath.Join(proj, "child.jsonl"), fork("a", "ra", 100), fork("b", "", 200), line("c", "rc", "child", 10))
	for _, haveParent := range []bool{false, true} {
		if haveParent {
			writeFile(t, filepath.Join(proj, "parent.jsonl"), line("a", "ra", "parent", 100), line("b", "rb", "parent", 200))
		}
		result, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
		if err != nil {
			t.Fatal(err)
		}
		turns := result.Turns
		got := map[string]int64{}
		for _, turn := range turns {
			got[turn.SessionID] += turn.Usage.Total()
		}
		if len(turns) != 3 || got["parent"] != 310 || got["child"] != 15 {
			t.Fatalf("parent present %t: got %#v", haveParent, turns)
		}
	}
}

// Claude streaming snapshots represent cumulative usage for the same message and request
func TestClaudeDedupKeepsLargestCumulativeSnapshot(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s.jsonl"),
		claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 3, 2, 22_137, 2_285),
		claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:02Z", 3, 1_093, 22_137, 2_285),
	)

	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(res.Turns), 1; got != want {
		t.Fatalf("kept %d turns, want %d", got, want)
	}
	if got, want := res.Turns[0].Usage.Output, int64(1_093); got != want {
		t.Errorf("output = %d, want final cumulative snapshot %d", got, want)
	}
	if got, want := res.Duplicates, 1; got != want {
		t.Errorf("duplicates = %d, want %d", got, want)
	}
}

func TestClaudeRepeatedUsageStaysWithItsCall(t *testing.T) {
	const lines = `{"type":"assistant","message":{"id":"a","model":"claude-opus-5","usage":{"input_tokens":100},"usage":{"output_tokens":5}}}
{"type":"assistant","message":{"id":"b","model":"claude-opus-5","usage":{"output_tokens":5}}}`
	turns := turnValues((&Claude{}).scanLog(strings.NewReader(lines), ""))
	if len(turns) != 2 || turns[0].Usage.Input != 100 || turns[1].Usage.Input != 0 || totalOut(turns) != 10 {
		t.Fatalf("want 100 input on the first call only and 10 output in total, got %+v", turns)
	}
}

func TestClaudeEscapedUsageFields(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "p", "s.jsonl"),
		`{"type":"assistant","message":{"id":"a","model":"claude-opus-5","us\u0061ge":{"input_tokens":100,"ou\u0074put_tokens":5,"iterations":[{"type":"message","input_tokens":"caf\u00e9"}]}}}`,
		`{"type":"assistant","message":{"id":"b","model":"claude-opus-5","usage":{"i\u006eput_tokens":200,"output_tokens":20,"cache_read_input_tok\u0065ns":50}}}`)
	turns := scan(t, newClaudeAt(root))
	if u := sumUsage(turns); len(turns) != 2 || u.Input != 300 || u.Output != 25 || u.CacheRead != 50 {
		t.Fatalf("want 300 input, 25 output and 50 cached, got %+v", u)
	}
}

// A retry of the same logical message is a separate billable call, and Claude
// Code reuses message.id across retries. Only the pair is unique.
func TestClaudeKeyUsesBothIDs(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s.jsonl"),
		claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 1, 10, 0, 0),
		claudeLine("msg_1", "req_2", "claude-opus-5", "2026-08-01T10:00:05Z", 1, 10, 0, 0),
	)
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 2 {
		t.Errorf("kept %d turns, want 2 (a retry is a separate call)", len(res.Turns))
	}
}

func TestClaudeSkipsSynthetic(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s.jsonl"),
		claudeLine("msg_1", "req_1", "<synthetic>", "2026-08-01T10:00:00Z", 5, 5, 0, 0),
		claudeLine("msg_2", "req_2", "claude-opus-5", "2026-08-01T10:01:00Z", 5, 5, 0, 0),
	)
	turns := scan(t, newClaudeAt(root))
	if len(turns) != 1 || turns[0].Model != "claude-opus-5" {
		t.Errorf("got %d turns %v, want 1 real turn", len(turns), turns)
	}
}

// Delegated subagent transcripts are separate conversations and real spend.
func TestClaudeCountsSubagents(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s1.jsonl"),
		claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 1, 100, 0, 0))
	writeFile(t, filepath.Join(proj, "s1", "subagents", "agent-a.jsonl"),
		claudeLine("msg_9", "req_9", "claude-opus-5", "2026-08-01T10:02:00Z", 1, 500, 0, 0))

	turns := scan(t, newClaudeAt(root))
	if got, want := totalOut(turns), int64(600); got != want {
		t.Fatalf("output = %d, want %d (subagent work must be counted)", got, want)
	}
	var sub int
	for _, x := range turns {
		if x.Subagent {
			sub++
		}
	}
	if sub != 1 {
		t.Errorf("marked %d turns as subagent, want 1", sub)
	}
}

func newCodexAt(root string) *Codex { return &Codex{root: root} }

func codexMeta(id, parent, source, model string) string {
	p := `"id":"` + id + `","cwd":"/proj","model_provider":"openai","thread_source":"` + source + `"`
	if parent != "" {
		p += `,"parent_thread_id":"` + parent + `","forked_from_id":"` + parent + `"`
	}
	if model != "" {
		p += `,"model":"` + model + `"`
	}
	return `{"timestamp":"2026-08-01T10:00:00.000Z","type":"session_meta","payload":{` + p + `}}`
}

func codexTurnContext(model string) string {
	return `{"timestamp":"2026-08-01T10:00:01.000Z","type":"turn_context","payload":{"model":"` + model + `","cwd":"/proj"}}`
}

func codexTokens(ts string, in, cached, out int64) string {
	last := `{"input_tokens":` + itoa(in) + `,"cached_input_tokens":` + itoa(cached) +
		`,"cache_write_input_tokens":0,"output_tokens":` + itoa(out) + `,"reasoning_output_tokens":0}`
	return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"token_count","info":{` +
		`"total_token_usage":` + last + `,"last_token_usage":` + last + `}}}`
}

func codexSnapshotLine(ts string, last codexUsage, total *codexUsage) string {
	info := map[string]any{"last_token_usage": last}
	if total != nil {
		info["total_token_usage"] = total
	}
	b, err := json.Marshal(map[string]any{"timestamp": ts, "type": "event_msg",
		"payload": map[string]any{"type": "token_count", "info": info}})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Codex can replay the previous token_count long after the call completed
func TestCodexSkipsRepeatedSnapshots(t *testing.T) {
	root := t.TempDir()
	a := codexUsage{Input: 1000, Cached: 800, Output: 40}
	b := codexUsage{Input: 1200, Cached: 1000, Output: 60}
	totalA := a
	totalB := codexUsage{Input: 2200, Cached: 1800, Output: 100}
	writeFile(t, filepath.Join(root, "sessions", "2026", "10", "16", "rollout-x-r1.jsonl"),
		codexMeta("r1", "", "user", "gpt-5.6-terra"),
		codexSnapshotLine("2026-10-16T08:57:00.000Z", a, &totalA),
		codexSnapshotLine("2026-10-16T08:57:34.000Z", a, &totalA),
		codexSnapshotLine("2026-10-16T09:01:46.000Z", b, &totalB),
		codexSnapshotLine("2026-10-16T09:02:38.000Z", b, &totalB),
	)
	writeFile(t, filepath.Join(root, "sessions", "2026", "10", "16", "rollout-x-r2.jsonl"),
		codexMeta("r2", "", "user", "gpt-5.6-terra"),
		codexSnapshotLine("2026-10-16T10:00:00.000Z", a, nil),
		codexSnapshotLine("2026-10-16T10:01:00.000Z", a, nil),
		codexSnapshotLine("2026-10-16T10:02:00.000Z", b, nil),
	)
	turns := scan(t, newCodexAt(root))
	keys := map[string]int64{}
	for _, x := range turns {
		keys[x.Key] = x.Usage.Output
	}
	// r1 keeps a and b, r2 keeps a and b: 40+60+40+60
	if got, want := totalOut(turns), int64(200); got != want || len(turns) != 4 {
		t.Fatalf("output = %d over %d turns, want %d over 4", got, len(turns), want)
	}
	want := map[string]int64{"codex|r1|1": 40, "codex|r1|3": 60, "codex|r2|1": 40, "codex|r2|3": 60}
	for k, v := range want {
		if keys[k] != v {
			t.Errorf("key %s output = %d, want %d (keys %v)", k, keys[k], v, keys)
		}
	}
}

func TestCodexPreservesTheBaselineAfterAnOlderSnapshot(t *testing.T) {
	const first = "2026-10-16T08:57:00Z"
	const last = "2026-10-16T08:58:00Z"
	a := codexUsage{Input: 100, Output: 20}
	b := codexUsage{Input: 20, Output: 4}
	c := codexUsage{Input: 30, Output: 6}
	ab, abc := codexUsage{Input: 120, Output: 24}, codexUsage{Input: 150, Output: 30}
	for _, third := range []string{first, last} {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "sessions", "rollout-test.jsonl"),
			codexMeta("s", "", "user", "gpt-5.6-sol"), codexSnapshotLine(first, a, &a),
			codexSnapshotLine(first, b, &ab), codexSnapshotLine(third, c, &abc),
			codexSnapshotLine(first, b, &ab), codexSnapshotLine(third, c, &abc),
			codexSnapshotLine("2026-10-16T08:59:00Z", a, &a))
		turns := scan(t, newCodexAt(root))
		if got := sumUsage(turns).Total(); got != 300 || len(turns) != 4 {
			t.Fatalf("last snapshot at %s: got %d from %d calls, want 120 + 24 + 36 + 120", third, got, len(turns))
		}
	}
}

func TestCodexCumulativeConfirmsLastOnlyRequests(t *testing.T) {
	root := t.TempDir()
	a, b := codexUsage{Input: 100, Output: 20}, codexUsage{Input: 20, Output: 4}
	both := codexUsage{Input: 120, Output: 24, Total: 144}
	writeFile(t, filepath.Join(root, "sessions", "rollout-mixed.jsonl"), codexMeta("s", "", "user", "model"),
		codexSnapshotLine("2026-10-16T08:57:00Z", a, &a),
		codexSnapshotLine("2026-10-16T08:57:02Z", b, nil),
		codexSnapshotLine("2026-10-16T08:57:03Z", b, &both))
	if got := sumUsage(scan(t, newCodexAt(root))).Total(); got != 144 {
		t.Fatalf("got %d, want 120 + 24", got)
	}
}

func TestCodexNetsGrossInput(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "01", "rollout-x-s1.jsonl"),
		codexMeta("s1", "", "user", "gpt-5.6-terra"),
		codexTokens("2026-08-01T10:00:02.000Z", 10_000, 8_000, 500),
	)
	turns := scan(t, newCodexAt(root))
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1", len(turns))
	}
	u := turns[0].Usage
	if u.Input != 2_000 || u.CacheRead != 8_000 {
		t.Errorf("input/cacheRead = %d/%d, want 2000/8000", u.Input, u.CacheRead)
	}
	if u.ContextTokens != 10_000 {
		t.Errorf("context = %d, want the gross 10000 for tier pricing", u.ContextTokens)
	}
}

func TestCodexRevertKeepsBothRollouts(t *testing.T) {
	for _, shared := range []bool{false, true} {
		root := t.TempDir()
		dir := filepath.Join(root, "sessions")
		a := codexTokens("2026-08-01T10:01:00Z", 100, 0, 10)
		b := codexTokens("2026-08-01T10:02:00Z", 200, 0, 20)
		d := codexTokens("2026-08-01T10:03:00Z", 400, 0, 40)
		meta := codexMeta("t", "", "user", "gpt-5.6-sol")
		writeFile(t, filepath.Join(dir, "rollout-2026-08-01T10-00-00-t.jsonl"), meta, a, b)
		replacement := []string{meta, d}
		if shared {
			replacement = []string{meta, a, d}
		}
		writeFile(t, filepath.Join(dir, "rollout-2026-08-01T10-02-20-t_next.jsonl"), replacement...)
		res, err := Run(t.Context(), []Scanner{newCodexAt(root)})
		if err != nil || len(res.Turns) != 3 || sumUsage(res.Turns).Total() != 770 {
			t.Fatalf("shared prefix %t: got %#v and %v, want 110 + 220 + 440", shared, res.Turns, err)
		}
	}
}

func TestCodexSkipsReplayedForkHistory(t *testing.T) {
	root := t.TempDir()
	fork := "2026-08-02T22:48:11.653Z"
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "02", "rollout-x-s2.jsonl"),
		codexMeta("s2", "s1", "subagent", "gpt-5.6-terra"),
		codexMeta("s1", "", "user", "gpt-5.6-terra"),
		// Replayed parent history — all at the fork's timestamp.
		codexTokens(fork, 1_000, 0, 1_000),
		codexTokens(fork, 2_000, 0, 2_000),
		codexTokens(fork, 3_000, 0, 3_000),
		codexTokens("2026-08-02T22:53:00.000Z", 500, 0, 42),
	)
	turns := scan(t, newCodexAt(root))
	if got, want := totalOut(turns), int64(42); got != want {
		t.Errorf("output = %d, want %d (inherited history must not be counted)", got, want)
	}
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1", len(turns))
	}
	if !turns[0].Subagent {
		t.Errorf("got %d turns (subagent=%v), want 1 subagent turn", len(turns), turns[0].Subagent)
	}
}

// a legacy replay burst can span many timestamps, so use the gaps between them
func TestCodexSkipsReplayWithDriftingTimestamps(t *testing.T) {
	root := t.TempDir()
	lines := []string{
		codexMeta("s7", "s1", "subagent", "gpt-5.6-terra"),
		codexMeta("s1", "", "user", "gpt-5.6-terra"),
	}
	for i := range 200 {
		ts := time.Date(2026, 8, 2, 22, 48, 11, (650+i)*int(time.Millisecond), time.UTC)
		lines = append(lines, codexTokens(ts.Format("2006-01-02T15:04:05.000Z"), 1_000, 0, 1_000))
	}
	lines = append(lines, codexTokens("2026-08-02T22:53:00.000Z", 500, 0, 42))
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "02", "rollout-x-s7.jsonl"), lines...)

	turns := scan(t, newCodexAt(root))
	if got, want := totalOut(turns), int64(42); got != want {
		t.Errorf("output = %d, want %d (a drifting-timestamp replay must still be dropped)", got, want)
	}
}

// an undated event cannot provide evidence about when the replay burst began or ended
func TestCodexUndatedEventCannotEndReplay(t *testing.T) {
	for name, lines := range map[string][]string{
		"undated first": {
			codexTokens("", 1_000, 0, 1_000),
			codexTokens("2026-08-02T22:48:11.650Z", 2_000, 0, 2_000),
			codexTokens("2026-08-02T22:48:11.651Z", 3_000, 0, 3_000),
		},
		"undated middle": {
			codexTokens("2026-08-02T22:48:11.650Z", 1_000, 0, 1_000),
			codexTokens("", 2_000, 0, 2_000),
			codexTokens("2026-08-02T22:48:11.651Z", 3_000, 0, 3_000),
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			lines = append([]string{
				codexMeta("s9", "s1", "subagent", "gpt-5.6-terra"),
				codexMeta("s1", "", "user", "gpt-5.6-terra"),
			}, lines...)
			lines = append(lines, codexTokens("2026-08-02T22:53:00.000Z", 500, 0, 42))
			writeFile(t, filepath.Join(root, "sessions", "2026", "08", "02", "rollout-x-s9.jsonl"), lines...)

			turns := scan(t, newCodexAt(root))
			if got, want := totalOut(turns), int64(42); got != want {
				t.Errorf("output = %d, want %d (inherited history must not be counted)", got, want)
			}
		})
	}
}

// Real consecutive API calls are seconds apart and must all survive, even on a
// forked thread.
func TestCodexKeepsSpacedCallsOnFork(t *testing.T) {
	root := t.TempDir()
	lines := []string{codexMeta("s8", "s1", "subagent", "gpt-5.6-terra")}
	call := codexUsage{Input: 100, Output: 10}
	for i := range 5 {
		ts := time.Date(2026, 8, 2, 10, i*2, 0, 0, time.UTC)
		total := codexUsage{Input: 100 * int64(i+1), Output: 10 * int64(i+1)}
		lines = append(lines, codexSnapshotLine(ts.Format("2006-01-02T15:04:05.000Z"), call, &total))
	}
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "02", "rollout-x-s8.jsonl"), lines...)

	turns := scan(t, newCodexAt(root))
	if got, want := totalOut(turns), int64(50); got != want {
		t.Errorf("output = %d, want %d (spaced real calls must not be treated as replay)", got, want)
	}
}

func TestCodexRecognisesASubagentSource(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sessions", "2026", "08", "02")
	writeFile(t, filepath.Join(dir, "rollout-2026-08-02T10-00-00-p.jsonl"),
		codexMeta("p", "", "user", "gpt-5.6-terra"),
		codexSnapshotLine("2026-08-02T10:00:00Z", codexUsage{Input: 10, Output: 80}, &codexUsage{Input: 10, Output: 80}),
	)
	writeFile(t, filepath.Join(dir, "rollout-2026-08-02T11-00-00-c.jsonl"),
		strings.Replace(codexMeta("c", "", "", "gpt-5.6-terra"), `"thread_source":""`, `"source":{"subagent":{"thread_spawn":{"parent_thread_id": "p","depth":1}}}`, 1),
		codexSnapshotLine("2026-08-02T11:00:00Z", codexUsage{Input: 10, Output: 80}, &codexUsage{Input: 10, Output: 80}),
		codexSnapshotLine("2026-08-02T11:01:00Z", codexUsage{Input: 10, Output: 7}, &codexUsage{Input: 20, Output: 87}),
	)
	turns := scan(t, newCodexAt(root))
	if len(turns) != 2 || totalOut(turns) != 87 || !turns[1].Subagent || turns[1].Usage.Output != 7 || turns[1].ReplayHeuristic {
		t.Fatalf("want only 7 new output tokens on the subagent, got %+v", turns)
	}
}

func TestCodexForkWithMissingParent(t *testing.T) {
	for _, tc := range []struct {
		first, next string
		want        int64
	}{
		{"00.010", "06.000", 11},
		{"00.010", "00.900", 11},
		{"06.000", "06.010", 18},
	} {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "sessions", "rollout-x-c.jsonl"),
			codexMeta("c", "p", "user", "gpt-5.6-terra"),
			codexTokens("2026-08-01T10:00:"+tc.first+"Z", 100, 0, 7),
			codexTokens("2026-08-01T10:00:"+tc.next+"Z", 200, 0, 11),
		)
		if got := totalOut(scan(t, newCodexAt(root))); got != tc.want {
			t.Errorf("%s then %s: got %d output, want %d", tc.first, tc.next, got, tc.want)
		}
	}
}

func TestCodexKeepsLoneFirstCallOnFork(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "02", "rollout-x-s3.jsonl"),
		codexMeta("s3", "s1", "user", "gpt-5.6-terra"),
		codexTokens("2026-08-02T10:00:00.000Z", 100, 0, 7),
		codexTokens("2026-08-02T10:05:00.000Z", 200, 0, 11),
	)
	turns := scan(t, newCodexAt(root))
	if got, want := totalOut(turns), int64(18); got != want {
		t.Errorf("output = %d, want %d", got, want)
	}
}

// timing alone can't tell a copied call from a quick one, so a parent on disk
// decides. The parent spends 100+200+300 = 600 output tokens
func TestCodexForkIsJudgedAgainstItsParent(t *testing.T) {
	count := func(ts string, out, totalOut int64) string {
		return codexSnapshotLine("2026-08-02T"+ts+"Z", codexUsage{Input: out, Output: out}, &codexUsage{Input: 1_000 + totalOut, Output: totalOut})
	}
	parent := []string{
		codexMeta("p", "", "user", "gpt-5.6-terra"),
		count("22:00:00.000", 100, 100), count("22:01:00.000", 200, 300), count("22:02:00.000", 300, 600),
	}
	for name, tc := range map[string]struct {
		child []string
		want  int64 // the child's own output
	}{
		"one copied call":             {[]string{count("22:48:11.650", 300, 600), count("22:53:00.000", 42, 642)}, 42},
		"quick calls after the copy":  {[]string{count("22:48:11.650", 200, 300), count("22:48:11.651", 300, 600), count("22:48:12.100", 7, 607), count("22:48:12.600", 11, 618)}, 18},
		"quick calls, nothing copied": {[]string{count("22:48:12.100", 7, 7), count("22:48:12.600", 11, 18)}, 18},
		"copy with a gap":             {[]string{count("22:48:11.650", 100, 100), count("22:48:11.660", 300, 600), count("22:53:00.000", 42, 642)}, 42},
		"nothing but the copy":        {[]string{count("22:48:11.650", 100, 100), count("22:48:11.651", 200, 300)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			root, cache := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "sessions", "2026", "08", "02")
			writeFile(t, filepath.Join(dir, "rollout-2026-08-02T22-48-11-c.jsonl"),
				append([]string{strings.ReplaceAll(codexMeta("c", "p", "user", "gpt-5.6-terra"), `":`, `": `)}, tc.child...)...)
			run := func() []*model.Record {
				t.Helper()
				res, err := RunCached(context.Background(), []Scanner{newCodexAt(root)}, cache)
				if err != nil || len(res.Errors) > 0 {
					t.Fatalf("scan: %v %v", err, res.Errors)
				}
				return res.Turns
			}
			alone := map[string]time.Time{}
			for _, turn := range run() {
				alone[turn.Key] = turn.Timestamp
			}
			// the parent turning up later has to replace what was cached
			writeFile(t, filepath.Join(dir, "rollout-2026-08-02T22-00-00-p.jsonl"), parent...)
			turns := run()
			if got := totalOut(turns); got != 600+tc.want {
				t.Errorf("output = %d, want the parent's 600 and the fork's %d", got, tc.want)
			}
			for _, turn := range turns {
				if turn.ReplayHeuristic {
					t.Errorf("%s was matched to its parent but is marked as judged on timing", turn.Key)
				}
				if ts, ok := alone[turn.Key]; ok && !ts.Equal(turn.Timestamp) {
					t.Errorf("%s names a different call when the parent is missing", turn.Key)
				}
			}
		})
	}
}

func TestCodexPlainSessionKeepsEverything(t *testing.T) {
	root := t.TempDir()
	ts := "2026-08-01T10:00:02.000Z"
	call := codexUsage{Input: 100, Output: 10}
	lines := []string{codexMeta("s4", "", "user", "gpt-5.6-terra")}
	for i := range int64(3) {
		total := codexUsage{Input: 100 * (i + 1), Output: 10 * (i + 1)}
		lines = append(lines, codexSnapshotLine(ts, call, &total))
	}
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "01", "rollout-x-s4.jsonl"), lines...)
	turns := scan(t, newCodexAt(root))
	if got, want := totalOut(turns), int64(30); got != want {
		t.Errorf("output = %d, want %d", got, want)
	}
}

// a rollout can log usage before the first turn_context with a model
func TestCodexBackfillsModelLoggedLate(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "01", "rollout-x-s5.jsonl"),
		codexMeta("s5", "", "user", ""),
		codexTokens("2026-08-01T10:00:02.000Z", 100, 0, 10),
		codexTurnContext("gpt-5.6-sol"),
		codexSnapshotLine("2026-08-01T10:00:09.000Z", codexUsage{Input: 100, Output: 10}, &codexUsage{Input: 200, Output: 20}),
	)
	turns := scan(t, newCodexAt(root))
	if len(turns) != 2 {
		t.Fatalf("got %d turns, want 2", len(turns))
	}
	for i, x := range turns {
		if x.Model != "gpt-5.6-sol" {
			t.Errorf("turn %d model = %q, want gpt-5.6-sol", i, x.Model)
		}
	}
}

// Every call carries its own clock, which is what lets a session spanning
// midnight split across days.
func TestCodexTurnsCarryOwnTimestamps(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "2026", "08", "01", "rollout-x-s6.jsonl"),
		codexMeta("s6", "", "user", "gpt-5.6-terra"),
		codexTokens("2026-08-01T23:59:00.000Z", 100, 0, 10),
		codexTokens("2026-08-02T00:01:00.000Z", 100, 0, 20),
	)
	turns := scan(t, newCodexAt(root))
	if len(turns) != 2 {
		t.Fatalf("got %d turns, want 2", len(turns))
	}
	if turns[0].Timestamp.Equal(turns[1].Timestamp) {
		t.Error("turns share a timestamp; per-call clocks were lost")
	}
}

func newGeminiAt(root string) *Gemini { return &Gemini{root: root} }

// Gemini counts cached content within prompt input and bills thinking as additional output
func TestGeminiNetsCachedInputAndBillsThoughtsAsOutput(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects.json"), `{"projects":{"/home/u/proj":"project"}}`)
	writeFile(t, filepath.Join(root, "tmp", "project", "chats", "session-1.json"),
		`{"sessionId":"s1","projectHash":"project","kind":"main","messages":[{"type":"gemini","timestamp":"2026-08-01T10:00:00Z","model":"gemini-2.5-pro","tokens":{"input":10000,"output":500,"cached":8000,"thoughts":300,"tool":40,"total":10800}}]}`)

	turns := scan(t, newGeminiAt(root))
	if got, want := len(turns), 1; got != want {
		t.Fatalf("got %d turns, want %d", got, want)
	}
	u := turns[0].Usage
	if u.Input != 2_000 || u.CacheRead != 8_000 {
		t.Errorf("input/cacheRead = %d/%d, want 2000/8000", u.Input, u.CacheRead)
	}
	if u.Output != 800 || u.Reasoning != 300 {
		t.Errorf("output/reasoning = %d/%d, want 800/300", u.Output, u.Reasoning)
	}
	if u.ContextTokens != 10_000 {
		t.Errorf("context = %d, want gross prompt size 10000", u.ContextTokens)
	}
}

func TestGeminiMissingSessionIDDoesNotDedupAcrossFiles(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects.json"), `{"projects":{"/home/u/one":"one","/home/u/two":"two"}}`)
	body := `{"kind":"main","messages":[{"type":"gemini","timestamp":"2026-08-01T10:00:00Z","model":"gemini-2.5-pro","tokens":{"input":10,"output":5}}]}`
	writeFile(t, filepath.Join(root, "tmp", "one", "chats", "session-1.json"), body)
	writeFile(t, filepath.Join(root, "tmp", "two", "chats", "session-2.json"), body)
	res, err := Run(context.Background(), []Scanner{newGeminiAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(res.Turns); got != 2 {
		t.Errorf("kept %d unkeyed turns, want 2", got)
	}
}

// Antigravity shares the Gemini chat tree but uses project hashes absent from the Gemini index
func TestGeminiSkipsProjectHashesNotInProjectsJSON(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects.json"), `{"projects":{"/home/u/known":"known-hash"}}`)
	body := `{"sessionId":"s1","kind":"main","messages":[{"type":"gemini","timestamp":"2026-08-01T10:00:00Z","model":"gemini-2.5-pro","tokens":{"input":10,"output":5}}]}`
	writeFile(t, filepath.Join(root, "tmp", "known-hash", "chats", "session-1.json"), body)
	writeFile(t, filepath.Join(root, "tmp", "antigravity-hash", "chats", "session-1.json"), body)

	turns := scan(t, newGeminiAt(root))
	if got, want := len(turns), 1; got != want {
		t.Fatalf("got %d turns, want %d (only the known-hash project)", got, want)
	}
	cache := t.TempDir()
	for _, project := range []string{"/home/u/known", "/home/u/known", "/work/moved"} {
		writeFile(t, filepath.Join(root, "projects.json"), fmt.Sprintf(`{"projects":{"%s":"known-hash"}}`, project))
		result, err := RunCached(context.Background(), []Scanner{newGeminiAt(root)}, cache)
		if err != nil {
			t.Fatal(err)
		}
		result.Wait()
		if len(result.Turns) != 1 || result.Turns[0].Project != project {
			t.Fatalf("project %q: %+v", project, result.Turns)
		}
	}
}

// Gemini CLI now appends to a jsonl file, names folders by the hash of the
// project path and writes a reply again once its tokens are known. Chats from
// before the kind field are its own whatever folder they sit in.
func TestGeminiReadsAppendedAndOlderChats(t *testing.T) {
	root := t.TempDir()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("/home/u/proj")))
	writeFile(t, filepath.Join(root, "projects.json"), `{"projects":{"/home/u/proj":"proj"}}`)
	reply := `"id":"m1","type":"gemini","timestamp":"2026-12-10T10:00:00Z","model":"gemini-3.1-pro-preview"`
	writeFile(t, filepath.Join(root, "tmp", hash, "chats", "session-1.jsonl"),
		`{"sessionId":"s1","kind":"main","startTime":"2026-12-10T10:00:00Z"}`,
		`{`+reply+`}`,
		`{`+reply+`,"tokens":{"input":100,"output":9,"cached":40}}`,
		`{`+reply+`,"to\u006bens":{"input":100,"output":10,"cached":40}}`,
		`{"$set":{"lastUpdated":"2026-12-10T10:00:01Z"}}`)
	writeFile(t, filepath.Join(root, "tmp", "proj", "chats", "session-3.jsonl"),
		`{"sessionId":"s3","kind":"main"}`,
		`{"$set":{"messages":[{`+reply+`,"tokens":{"input":100,"output":10,"cached":40,"thoughts":5,"tool":30,"total":145}}]}}`)
	writeFile(t, filepath.Join(root, "tmp", "unregistered", "chats", "session-2.json"),
		`{"sessionId":"s2","messages":[{`+reply+`,"tokens":{"input":7,"output":3}}]}`)

	bySession := map[string]model.Turn{}
	for _, turn := range scan(t, newGeminiAt(root)) {
		bySession[turn.SessionID] = turn
	}
	if len(bySession) != 3 || bySession["s1"].Usage.Total() != 110 || bySession["s2"].Usage.Total() != 10 {
		t.Fatalf("turns: %+v", bySession)
	}
	if u := bySession["s3"].Usage; u.Input != 90 || u.CacheRead != 40 || u.Output != 15 || u.Reasoning != 5 || u.ContextTokens != 130 || u.Total() != 145 {
		t.Errorf("tool input: %+v", u)
	}
	if bySession["s1"].Project != "/home/u/proj" {
		t.Errorf("project = %q", bySession["s1"].Project)
	}
}

func TestDecodePiDirTrimsBoundarySeparators(t *testing.T) {
	if got, want := decodePiDir("--home-semyon--"), "/home/semyon"; got != want {
		t.Errorf("decodePiDir = %q, want %q", got, want)
	}
}

// pi's /fork writes a new session holding its parent's entries unchanged
func TestPiForkDoesNotRecountItsParent(t *testing.T) {
	root := t.TempDir()
	call := `{"type":"message","id":"m","timestamp":"2026-09-01T10:00:00Z","message":{"role":"assistant","model":"example","usage":{"input":100}}}`
	writeFile(t, filepath.Join(root, "--p--", "t_parent.jsonl"), `{"type":"session","id":"parent","cwd":"/p"}`, call)
	writeFile(t, filepath.Join(root, "--p--", "t_fork.jsonl"), `{"type":"session","id":"fork","cwd":"/p","parentSession":"t_parent.jsonl"}`, call,
		`{"type":"message","id":"m2","timestamp":"2026-09-01T11:00:00Z","message":{"role":"assistant","model":"example","usage":{"input":7}}}`)
	cache := t.TempDir()
	for pass := range 2 {
		res, err := RunCached(t.Context(), []Scanner{&Pi{root: root}}, cache)
		if err != nil || sumUsage(res.Turns).Total() != 107 || res.Duplicates != 1 || res.CacheHits != pass {
			t.Fatalf("fork pass %d: %+v %v", pass, res, err)
		}
	}
}

func TestPiProjectComesFromTheSessionRecord(t *testing.T) {
	root := t.TempDir()
	call := `{"type":"message","id":"m","timestamp":"2026-09-01T10:00:00Z","message":{"role":"assistant","model":"example","usage":{"input":100}}}`
	writeFile(t, filepath.Join(root, "--code-my-app--", "t_new.jsonl"), `{"type":"session","id":"new","cwd":"/code/my-app"}`, call)
	writeFile(t, filepath.Join(root, "--code-old--", "t_old.jsonl"), call)
	got := map[string]string{}
	for _, turn := range scan(t, &Pi{root: root}) {
		got[turn.SessionID] = turn.Project
	}
	if got["new"] != "/code/my-app" || got["old"] != "/code/old" {
		t.Fatalf("projects = %v", got)
	}
}

// Very long lines are routine: transcripts embed whole files and tool outputs.
// bufio.Scanner would silently stop the scan at 64KB.
func TestHandlesVeryLongLines(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	huge := strings.Repeat("x", 900_000)
	line := `{"type":"assistant","timestamp":"2026-08-01T10:00:00Z","requestId":"r","sessionId":"s","cwd":"/p","pad":"` +
		huge + `","message":{"id":"m","model":"claude-opus-5","usage":{"input_tokens":1,"output_tokens":7,` +
		`"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`
	writeFile(t, filepath.Join(proj, "s.jsonl"), line,
		claudeLine("m2", "r2", "claude-opus-5", "2026-08-01T10:01:00Z", 1, 5, 0, 0))

	turns := scan(t, newClaudeAt(root))
	if got, want := totalOut(turns), int64(12); got != want {
		t.Errorf("output = %d, want %d (a long line must not truncate the scan)", got, want)
	}
}

func TestMissingRootIsNotAnError(t *testing.T) {
	res, err := Run(context.Background(), []Scanner{newClaudeAt(t.TempDir()), newCodexAt(t.TempDir())})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.Turns) != 0 {
		t.Errorf("got %d turns from empty roots", len(res.Turns))
	}
}

// a live log can end mid-write and a corrupt line can claim more tokens than a real call
func TestAbsurdTokenCountIsDropped(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s.jsonl"),
		claudeLine("m1", "r1", "claude-opus-5", "2026-08-01T10:00:00Z", 1, 99_999_999_999_999, 0, 0),
		claudeLine("m2", "r2", "claude-opus-5", "2026-08-01T10:01:00Z", 1, 500, 0, 0),
	)
	turns := scan(t, newClaudeAt(root))
	if got, want := totalOut(turns), int64(500); got != want {
		t.Errorf("output = %d, want %d (the impossible record must be dropped)", got, want)
	}
}

// Negative counts are field-level corruption; zero that field rather than
// discard an otherwise good call, and never let it subtract from the total.
func TestNegativeTokenCountIsClamped(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s.jsonl"),
		claudeLine("m1", "r1", "claude-opus-5", "2026-08-01T10:00:00Z", -999, 10, 0, 0))
	turns := scan(t, newClaudeAt(root))
	if len(turns) != 1 {
		t.Fatalf("got %d turns, want 1", len(turns))
	}
	if turns[0].Usage.Input != 0 {
		t.Errorf("input = %d, want 0 (negatives clamp, never subtract)", turns[0].Usage.Input)
	}
}

func TestCorruptFilesDoNotAbortScan(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "empty.jsonl"), "")
	writeFile(t, filepath.Join(proj, "garbage.jsonl"), "not json", `{"type":"assistant"`, "\x00\x01\xff")
	writeFile(t, filepath.Join(proj, "baddate.jsonl"),
		claudeLine("m1", "r1", "claude-opus-5", "NOT-A-DATE", 1, 9, 0, 0))
	writeFile(t, filepath.Join(proj, "good.jsonl"),
		claudeLine("m2", "r2", "claude-opus-5", "2026-08-01T10:00:00Z", 1, 4, 0, 0))

	turns := scan(t, newClaudeAt(root))
	if got, want := totalOut(turns), int64(13); got != want {
		t.Errorf("output = %d, want %d (good records survive alongside corrupt ones)", got, want)
	}
}

// snapshots of one call can each know something the others don't, and dedup
// dropped the batch tier and fast mode that way. every Turn field either
// survives from a later snapshot or is listed here as kept from the first
var keptFromFirstSnapshot = map[string]bool{
	"Key": true, "SessionID": true, "Agent": true, "Timestamp": true,
	"Model": true, "Provider": true, "Endpoint": true, "Project": true,
	"CommandDir": true, "ProjectRemote": true, "Branch": true, "RuntimeAgent": true, "RuntimeSessionID": true,
	"ExcludedReason": true, "Subagent": true, "Aggregate": true,
	"UnpricedReason": true, "ReplayHeuristic": true,
}

func TestMergeDuplicateDecidesEveryTurnField(t *testing.T) {
	turnType := reflect.TypeFor[model.Turn]()
	for i := range turnType.NumField() {
		name := turnType.Field(i).Name
		if keptFromFirstSnapshot[name] {
			continue
		}
		var kept, later model.Turn
		field := reflect.ValueOf(&later).Elem().Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString("set")
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Pointer:
			field.Set(reflect.New(field.Type().Elem()))
		case reflect.Struct:
			if field.Type() != reflect.TypeFor[model.Usage]() {
				t.Fatalf("Turn.%s: teach this test to set a %s", name, field.Type())
			}
			field.Set(reflect.ValueOf(model.Usage{Output: 1}))
		case reflect.Int64:
			field.SetInt(1)
		default:
			t.Fatalf("Turn.%s: teach this test to set a %s", name, field.Type())
		}
		mergeDuplicate(&kept, &later)
		if reflect.ValueOf(kept).Field(i).IsZero() {
			t.Errorf("mergeDuplicate drops Turn.%s from a later snapshot. merge it in mergeDuplicate, or add it to keptFromFirstSnapshot if the first snapshot should win", name)
		}
	}
}

func BenchmarkCodexScanFile(b *testing.B) {
	path := filepath.Join(b.TempDir(), "rollout-2026-08-01T10-00-00-bench.jsonl")
	output := strings.Repeat("x", 8<<10)
	lines := []string{codexMeta("bench", "", "cli", "gpt-5"), codexTurnContext("gpt-5")}
	var total codexUsage
	for i := range 1000 {
		ts := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		last := codexUsage{Input: 30000, Cached: 28000, Output: 200}
		total.Input += last.Input
		total.Cached += last.Cached
		total.Output += last.Output
		lines = append(lines,
			`{"timestamp":"`+ts+`","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"cd /proj/sub && make test\"]}"}}`,
			`{"timestamp":"`+ts+`","type":"response_item","payload":{"type":"function_call_output","output":"`+output+`"}}`,
			codexSnapshotLine(ts, last, &total),
		)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if got := codexLog(b, path); len(got) != 1000 {
			b.Fatalf("got %d turns", len(got))
		}
	}
}

func turnValues(records []model.Record) []model.Turn {
	var turns []model.Turn
	for i := range records {
		turns = append(turns, records[i].Turn())
	}
	return turns
}

func recordsOf(turns []model.Turn) []model.Record {
	var records []model.Record
	for _, turn := range turns {
		records = model.AppendRecord(records, turn)
	}
	return records
}

func TestPiAuxiliaryUsageAndRoutedModels(t *testing.T) {
	root := t.TempDir()
	const counts = `"usage":{"input":10,"output":5,"cacheRead":20,"cacheWrite":3,"cacheWrite1h":2,"reasoning":2}`
	const ts = `"timestamp":"2026-09-01T10:00:00Z"`
	rows := []string{
		`{"type":"message","id":"a",` + ts + `,"message":{"role":"assistant","provider":"openrouter","model":"auto","responseModel":"actual",` + counts + `}}`,
		`{"type":"message","id":"b",` + ts + `,"message":{"role":"toolResult",` + counts + `}}`,
		`{"type":"compaction","id":"c",` + ts + `,` + counts + `}`,
		`{"type":"branch_summary","id":"d",` + ts + `,` + counts + `}`,
		`{"type":"usage","id":"e",` + ts + `,"provider":"openai","model":"other",` + counts + `}`,
		`{"type":"usage","id":"f",` + ts + `,"provider":"faux","model":"fake",` + counts + `}`,
		`{"type":"get_session_stats","id":"g",` + ts + `,` + counts + `}`,
	}
	for _, s := range []string{"parent", "copy"} {
		writeFile(t, filepath.Join(root, "p", s+".jsonl"), rows...)
	}
	res, err := Run(t.Context(), []Scanner{&Pi{root: root}})
	if err != nil || len(res.Turns) != 5 || res.Duplicates != 5 || sumUsage(res.Turns).Total() != 190 {
		t.Fatalf("usage: %+v %v", res, err)
	}
	for i, turn := range res.Turns {
		if turn.Usage.CacheWrite1h != 2 || turn.Usage.Reasoning != 2 || turn.Usage.ContextTokens != 33 {
			t.Errorf("usage: %+v", turn.Usage)
		}
		if i == 0 && turn.Model != "actual" || i == 4 && turn.Model != "other" || i > 0 && i < 4 && turn.UnpricedReason == "" {
			t.Errorf("model %d: %+v", i, turn)
		}
	}
}
