package ingest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func structuredLine(owner, turn, response, ts string, u codexUsage) string {
	b, err := json.Marshal(map[string]interface{}{
		"type": "token_usage_record", "timestamp": ts, "payload": map[string]interface{}{
			"thread_id": owner, "turn_id": turn, "response_id": response, "session_id": owner, "root_turn_id": turn,
			"usage": u, "turn_token_usage": u, "thread_token_usage": u,
		},
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func codexContextWithID(id, modelID string) string {
	return `{"type":"turn_context","payload":{"turn_id":"` + id + `","model":"` + modelID + `","cwd":"/example"}}`
}

func TestCodexStructuredFastCallsAndRepeatedCounters(t *testing.T) {
	root := t.TempDir()
	u := codexUsage{Input: 1000, Cached: 600, Output: 20}
	writeFile(t, filepath.Join(root, "sessions", "rollout-child.jsonl"),
		codexMeta("child", "parent", "subagent", "example"),
		codexContextWithID("turn-a", "example"),
		structuredLine("child", "turn-a", "r1", "2026-09-01T12:00:00.100Z", u),
		codexTokens("2026-09-01T12:00:00.101Z", 1000, 600, 20),
		structuredLine("child", "turn-a", "r2", "2026-09-01T12:00:00.200Z", u),
		codexTokens("2026-09-01T12:00:00.201Z", 1000, 600, 20),
	)
	turns := codexAccounted(t, root)
	if len(turns) != 2 || sumUsage(turns).Total() != 2040 || sumUsage(turns).Input != 800 {
		t.Fatalf("structured calls: %+v", turns)
	}
	for _, v := range turns {
		if v.ReplayHeuristic || !v.Subagent {
			t.Fatalf("wrong attribution: %+v", v)
		}
	}
}

func TestCodexStructuredCopiedParentAndDuplicateFiles(t *testing.T) {
	root := t.TempDir()
	parent := structuredLine("parent", "p-turn", "r1", "2026-09-01T23:59:00Z", codexUsage{Input: 100, Output: 10})
	writeFile(t, filepath.Join(root, "sessions", "rollout-parent.jsonl"), codexMeta("parent", "", "user", "model-a"), codexContextWithID("p-turn", "model-a"), parent)
	writeFile(t, filepath.Join(root, "sessions", "rollout-parent-copy.jsonl"), codexMeta("parent", "", "user", "model-a"), codexContextWithID("p-turn", "model-a"), parent)
	writeFile(t, filepath.Join(root, "sessions", "rollout-child.jsonl"),
		codexMeta("child", "parent", "subagent", "model-b"),
		codexContextWithID("p-turn", "model-a"),
		structuredLine("parent", "p-turn", "r1", "2026-09-02T12:00:00Z", codexUsage{Input: 100, Output: 10}),
		codexTokens("2026-09-02T12:00:00Z", 100, 0, 10),
		codexContextWithID("c-turn", "model-b"),
		structuredLine("child", "c-turn", "r2", "2026-09-02T12:00:00.100Z", codexUsage{Input: 200, Output: 20}),
	)
	turns := codexAccounted(t, root)
	if len(turns) != 2 || sumUsage(turns).Total() != 330 {
		t.Fatalf("copy counted: %+v", turns)
	}
	for _, v := range turns {
		if v.SessionID == "parent" && (v.Model != "model-a" || v.Timestamp.UTC().Day() != 1 || v.Subagent) {
			t.Fatalf("copied ownership: %+v", v)
		}
	}
}

func TestCodexStructuredUpgradeKeepsLegacyHistory(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "rollout-upgrade.jsonl"),
		codexMeta("s", "", "user", "old"),
		codexContextWithID("old-turn", "old"),
		codexTokens("2026-09-01T12:00:00Z", 100, 0, 10),
		codexContextWithID("new-turn", "new"),
		codexTokens("2026-09-02T12:00:00Z", 200, 0, 20),
		structuredLine("s", "new-turn", "r2", "2026-09-02T12:00:00Z", codexUsage{Input: 200, Output: 20}),
	)
	turns := codexAccounted(t, root)
	if len(turns) != 2 || sumUsage(turns).Total() != 330 {
		t.Fatalf("upgrade lost or doubled history: %+v", turns)
	}
	if turns[0].Model != "old" || turns[1].Model != "new" {
		t.Fatalf("model switch lost: %+v", turns)
	}
}

func TestCodexInvalidStructuredUsageDoesNotSuppressLegacy(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "sessions", "rollout-invalid.jsonl"),
		codexMeta("s", "", "user", "example"), codexContextWithID("turn-a", "example"),
		structuredLine("s", "turn-a", "r1", "2026-09-01T12:00:00Z", codexUsage{Input: 100, Cached: 200, Output: 10}),
		codexTokens("2026-09-01T12:00:00Z", 100, 0, 10),
	)
	turns := codexAccounted(t, root)
	if len(turns) != 1 || sumUsage(turns).Total() != 110 {
		t.Fatalf("legacy fallback lost: %+v", turns)
	}
}

func TestCodexStructuredCacheBucketsDoNotOverlap(t *testing.T) {
	u, ok := structuredCodexUsage(codexUsage{Input: 1000, Cached: 600, CacheWrite: 100, Output: 20, Reasoning: 5})
	if !ok || u.Input != 300 || u.Total() != 1020 || u.Reasoning != 5 {
		t.Fatalf("bad normalization: %+v", u)
	}
}

func codexAccounted(t *testing.T, root string) []*model.Record {
	t.Helper()
	res, err := Run(context.Background(), []Scanner{newCodexAt(root)})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("scan: %v %v", err, res.Errors)
	}
	return res.Turns
}

func TestCodexLegacyCacheWritesAreNotFreshInput(t *testing.T) {
	root := t.TempDir()
	line := codexTokens("2026-09-01T12:00:00Z", 1000, 600, 20)
	line = strings.ReplaceAll(line, `"cache_write_input_tokens":0`, `"cache_write_input_tokens":100`)
	writeFile(t, filepath.Join(root, "sessions", "rollout-cache.jsonl"), codexMeta("s", "", "user", "example"), line)
	turns := codexAccounted(t, root)
	if len(turns) != 1 || turns[0].Usage.Input != 300 || turns[0].Usage.Total() != 1020 {
		t.Fatalf("cache write double counted: %+v", turns)
	}
}

func TestCodexRepeatAfterStructuredTurnIsNotCounted(t *testing.T) {
	root := t.TempDir()
	u := codexUsage{Input: 1000, Cached: 600, Output: 20}
	next := codexUsage{Input: 500, Output: 7}
	nextTotal := codexUsage{Input: 1500, Cached: 600, Output: 27}
	writeFile(t, filepath.Join(root, "sessions", "rollout-s.jsonl"),
		codexMeta("s", "", "user", "example"),
		codexContextWithID("turn-a", "example"),
		structuredLine("s", "turn-a", "r1", "2026-10-16T08:57:34.000Z", u),
		codexSnapshotLine("2026-10-16T08:57:34.100Z", u, &u),
		codexContextWithID("turn-b", "example"),
		codexSnapshotLine("2026-10-16T09:01:46.000Z", u, &u),
		codexContextWithID("turn-c", "example"),
		codexSnapshotLine("2026-10-16T09:05:00.000Z", next, &nextTotal),
	)
	turns := codexAccounted(t, root)
	if len(turns) != 2 || sumUsage(turns).Output != 27 {
		t.Fatalf("turns: %+v", turns)
	}
	// the dropped repeat still holds sequence 1, so the call keeps the key it
	// had before repeats were dropped
	for _, v := range turns {
		if strings.HasPrefix(v.Key, "codex|") && v.Key != "codex|s|2" {
			t.Fatalf("legacy key shifted: %+v", v)
		}
	}
}

func TestCodexArchivedRolloutKeepsUsageAcrossMove(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	testhome.Set(t, root)
	live := filepath.Join(root, "sessions", "2026", "11", "14", "rollout-a.jsonl")
	archived := filepath.Join(root, "archived_sessions", "rollout-a.jsonl")
	lines := []string{
		codexMeta("a", "", "user", "example"),
		codexTokens("2026-11-14T12:00:00Z", 1000, 600, 20),
		codexTokens("2026-11-14T12:05:00Z", 500, 0, 10),
	}
	// 400 input + 600 cache read + 20 output, then 500 input + 10 output
	const want = 1530
	total := func(t *testing.T, stage string) {
		t.Helper()
		res, err := RunCached(context.Background(), []Scanner{newCodexAt(root)}, cacheDir)
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("%s: %v %v", stage, err, res.Errors)
		}
		if got := sumUsage(res.Turns).Total(); got != want || len(res.Turns) != 2 {
			t.Fatalf("%s: %d tokens over %d turns, want %d over 2", stage, got, len(res.Turns), want)
		}
	}
	writeFile(t, live, lines...)
	total(t, "live")
	writeFile(t, archived, lines...)
	total(t, "in both")
	if err := os.Remove(live); err != nil {
		t.Fatal(err)
	}
	total(t, "archived")
	t.Run("linked archive", func(t *testing.T) {
		dir := filepath.Dir(archived)
		offload := filepath.Join(root, "history")
		if err := os.Rename(dir, offload); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(offload, dir); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		total(t, "offloaded")
		total(t, "offloaded from cache")
	})
}

func codexSettings(ts, tier string) string {
	return `{"timestamp":"` + ts + `","type":"event_msg","payload":{"type":"thread_settings_applied","thread_id":"t","thread_settings":{"model":"example","service_tier":"` + tier + `"}}}`
}

func TestCodexCallsCarryTheServiceTierInForce(t *testing.T) {
	root := t.TempDir()
	u := codexUsage{Input: 100, Output: 10}
	writeFile(t, filepath.Join(root, "sessions", "rollout-structured.jsonl"),
		codexMeta("s", "", "user", "example"),
		codexContextWithID("turn-a", "example"),
		structuredLine("s", "turn-a", "before", "2026-09-01T12:00:00Z", u),
		codexSettings("2026-09-01T12:00:01Z", "priority"),
		structuredLine("s", "turn-a", "priority", "2026-09-01T12:00:02Z", u),
		codexSettings("2026-09-01T12:00:03Z", "default"),
		structuredLine("s", "turn-a", "after", "2026-09-01T12:00:04Z", u),
	)
	writeFile(t, filepath.Join(root, "sessions", "rollout-legacy.jsonl"),
		codexMeta("l", "", "user", "example"),
		codexSettings("2026-09-02T12:00:00Z", "fast"),
		codexTokens("2026-09-02T12:00:01Z", 100, 0, 10),
	)
	tiers := map[string]string{}
	for _, turn := range codexAccounted(t, root) {
		tiers[turn.SessionID+"@"+turn.Timestamp.UTC().Format("15:04:05")] = turn.ServiceTier
	}
	want := map[string]string{"s@12:00:00": "", "s@12:00:02": "priority", "s@12:00:04": "", "l@12:00:01": "priority"}
	if len(tiers) != len(want) {
		t.Fatalf("tiers = %v", tiers)
	}
	for k, v := range want {
		if tiers[k] != v {
			t.Fatalf("tiers = %v, want %v", tiers, want)
		}
	}
}

// the fast path reads a line's header, so a line laid out another way has to
// fall back to the marker search rather than be dropped
func TestCodexReadsRecordsWhateverTheirKeyOrder(t *testing.T) {
	root := t.TempDir()
	usage := `{"input_tokens":100,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":0,"total_tokens":110}`
	writeFile(t, filepath.Join(root, "sessions", "rollout-a.jsonl"),
		`{"timestamp":"2026-09-01T12:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":"a","cwd":"/proj","model_provider":"openai","model":"example"}}`,
		`{"timestamp":"2026-09-01T12:00:01Z","ordinal":1,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+usage+`,"last_token_usage":`+usage+`}}}`,
		`{"payload":{"info":{"total_token_usage":{"input_tokens":200,"cached_input_tokens":0,"cache_write_input_tokens":0,"output_tokens":20,"reasoning_output_tokens":0,"total_tokens":220},"last_token_usage":`+usage+`},"type":"token_count"},"type":"event_msg","timestamp":"2026-09-01T12:00:02Z"}`,
		`{"timestamp":"2026-09-01T12:00:03Z","ordinal":3,"type":"response_item","payload":{"type":"custom_tool_call_output","output":"\"token_count\" \"token_usage_record\""}}`,
	)
	turns := codexAccounted(t, root)
	if len(turns) != 2 || sumUsage(turns).Output != 20 {
		t.Fatalf("turns = %+v", turns)
	}
}

func TestCodexReadsEscapedTokenCounts(t *testing.T) {
	root := t.TempDir()
	const usage = `{"inpu\u0074_tokens":100,"cached_input_tokens":30,"output_tokens":10,"total_tokens":110}`
	writeFile(t, filepath.Join(root, "sessions", "rollout-a.jsonl"),
		codexMeta("a", "", "user", "example"),
		`{"timestamp":"2026-09-01T12:00:01Z","type":"event_msg","payload":{"type":"tok\u0065n_count","i\u006efo":{"total_token_usage":`+usage+`,"last_token_usage":`+usage+`}}}`)
	turns := codexAccounted(t, root)
	if u := sumUsage(turns); len(turns) != 1 || u.Input != 70 || u.CacheRead != 30 || u.Output != 10 {
		t.Fatalf("want 70 fresh input, 30 cached and 10 output, got %+v", u)
	}
}

// codex compresses old rollouts in place, and can leave the model to
// world_state until the first turn_context
func TestCodexReadsCompressedRollouts(t *testing.T) {
	root := t.TempDir()
	lines := []string{codexMeta("s1", "", "cli", ""),
		`{"timestamp":"2026-08-01T10:00:01Z","type":"world_state","payload":{"full":true,"state":{"model":{"model":"gpt-5"}}}}`,
		codexTokens("2026-08-01T10:01:00Z", 100, 40, 10)}
	name := filepath.Join(root, "sessions", "rollout-2026-08-01T10-00-00-s1.jsonl")
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, name+".zst", string(encoder.EncodeAll([]byte(strings.Join(lines, "\n")), nil)))
	turns := scan(t, newCodexAt(root))
	if len(turns) != 1 || turns[0].Usage.Total() != 110 || turns[0].Model != "gpt-5" {
		t.Fatalf("compressed rollout: %+v", turns)
	}
	// codex unpacks a rollout before appending to it, so the plain copy is newer
	writeFile(t, name, append(lines, codexTokens("2026-08-01T10:02:00Z", 200, 0, 20))...)
	if got := sumUsage(scan(t, newCodexAt(root))).Total(); got != 330 {
		t.Fatalf("total = %d, want the plain copy's 330 alone", got)
	}
}
