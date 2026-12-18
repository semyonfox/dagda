package ingest

import (
	"bytes"
	"context"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestCodexLegacyNegativeCacheDoesNotCreateInput(t *testing.T) {
	path := t.TempDir() + "/rollout.jsonl"
	writeFile(t, path,
		codexMeta("sess", "", "user", "gpt-5"),
		`{"timestamp":"2026-08-01T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"cached_input_tokens":-50,"cache_write_input_tokens":0,"output_tokens":10,"reasoning_output_tokens":0}}}}`,
		`{"timestamp":"2026-08-01T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":100,"cached_input_tokens":1000,"cache_write_input_tokens":0,"output_tokens":5,"reasoning_output_tokens":0}}}}`,
		codexTokens("2026-08-01T10:00:03Z", 100, 40, 7),
	)
	turns := (&Codex{}).scanFile(path)
	if len(turns) != 1 {
		t.Fatalf("kept %d turns, want the one consistent snapshot: %+v", len(turns), turns)
	}
	got := turns[0].Usage
	want := model.Usage{Input: 60, Output: 7, CacheRead: 40, ContextTokens: 100}
	if got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
}

func TestGeminiNegativeCacheDoesNotCreateInput(t *testing.T) {
	path := t.TempDir() + "/session.json"
	writeFile(t, path, `{
		"sessionId":"s","kind":"main","messages":[
			{"type":"gemini","model":"gemini-2.5-pro","tokens":{"input":100,"output":10,"cached":-40,"thoughts":0}},
			{"type":"gemini","model":"gemini-2.5-pro","tokens":{"input":80,"output":10,"cached":0,"thoughts":-5}},
			{"type":"gemini","model":"gemini-2.5-pro","tokens":{"input":100,"output":10,"cached":25,"thoughts":3}}
		]
	}`)
	turns := (&Gemini{}).scanFile(path)
	if len(turns) != 1 {
		t.Fatalf("kept %d messages, want 1: %+v", len(turns), turns)
	}
	want := model.Usage{Input: 75, Output: 13, CacheRead: 25, Reasoning: 3, ContextTokens: 100}
	if turns[0].Usage != want {
		t.Fatalf("usage = %+v, want %+v", turns[0].Usage, want)
	}
}

func TestNegativeInputDoesNotShrinkPromptContext(t *testing.T) {
	root := t.TempDir()
	line := `{"type":"message","id":"e1","timestamp":"2026-09-01T00:01:00Z","message":{"role":"assistant","model":"m","usage":{"input":-1000,"output":2,"cacheRead":300000,"cacheWrite":0}}}`
	writeFile(t, root+"/-p/s.jsonl", `{"type":"session","id":"s","cwd":"/work"}`, line)
	turns := (&OMP{root: root}).scanFile(root + "/-p/s.jsonl")
	if len(turns) != 1 {
		t.Fatalf("turns %+v", turns)
	}
	if turns[0].Usage.Input != 0 || turns[0].Usage.CacheRead != 300000 || turns[0].Usage.ContextTokens != 300000 {
		t.Fatalf("usage %+v", turns[0].Usage)
	}

	claude := `{"type":"assistant","timestamp":"2026-09-01T00:01:00Z","message":{"model":"m","usage":{"input_tokens":-1000,"output_tokens":2,"cache_read_input_tokens":300000,"cache_creation_input_tokens":0}}}`
	writeFile(t, root+"/c.jsonl", claude)
	open := scanOpenClaudeFile(root + "/c.jsonl")
	if len(open) != 1 || open[0].Usage.ContextTokens != 300000 || open[0].Usage.Input != 0 {
		t.Fatalf("openclaude %+v", open)
	}

	writeFile(t, root+"/thread.json", `{"id":"T","messages":[{"role":"assistant","messageId":"m","usage":{"model":"m","inputTokens":-1000,"outputTokens":2,"cacheReadInputTokens":300000}}]}`)
	amp := scanAmpThread(root + "/thread.json")
	if len(amp) != 1 || amp[0].Usage.ContextTokens != 300000 || amp[0].Usage.CacheRead != 300000 {
		t.Fatalf("amp %+v", amp)
	}
}

func TestOpenClawNegativePrimaryDoesNotHideLegacyCount(t *testing.T) {
	var state openClawState
	raw := []byte(`{"type":"message","id":"e","timestamp":"2026-09-01T00:01:00Z","message":{"role":"assistant","model":"m","usage":{"input":-5,"inputTokens":80,"output":4,"cacheRead":-1,"cacheReadInputTokens":20}}}`)
	turn, ok := parseOpenClawEvent(raw, &state)
	if !ok {
		t.Fatal("event dropped")
	}
	want := model.Usage{Input: 80, Output: 4, CacheRead: 20, ContextTokens: 100}
	if turn.Usage != want {
		t.Fatalf("usage %+v, want %+v", turn.Usage, want)
	}
}

func TestMergeDuplicateKeepsTheLargerSnapshot(t *testing.T) {
	pairs := [][2]model.Usage{
		{{Input: 10, Output: 1}, {Input: 3, Output: 4}},
		{{Input: 5, CacheWrite: 5, CacheWrite1h: 1}, {Input: 5, CacheWrite: 5, CacheWrite1h: 4}},
		{{Output: 9, Reasoning: 1}, {Output: 9, Reasoning: 8}},
	}
	for _, pair := range pairs {
		left := model.Turn{Key: "k", Model: "m", Usage: pair[0]}
		right := model.Turn{Key: "k", Model: "m", Usage: pair[1]}
		mergeDuplicate(&left, right)
		merged := model.Turn{Key: "k", Model: "m", Usage: pair[1]}
		mergeDuplicate(&merged, model.Turn{Key: "k", Model: "m", Usage: pair[0]})
		limit := pair[0].Total()
		if pair[1].Total() > limit {
			limit = pair[1].Total()
		}
		if left.Usage.Total() != limit || merged.Usage.Total() != limit {
			t.Fatalf("merge summed or depended on order: %+v %+v limit %d", left.Usage, merged.Usage, limit)
		}
	}
}

func TestImportCountsAPortableKeyOnce(t *testing.T) {
	original := []model.Turn{
		{Key: "claude|m|r", Agent: model.AgentClaude, Model: "m", Usage: model.Usage{Input: 10, Output: 4}},
		{Key: "local:kind|machine", Agent: model.AgentClaude, Model: "m", Usage: model.Usage{Output: 7}},
	}
	var buf bytes.Buffer
	if err := WriteRecords(&buf, original); err != nil {
		t.Fatal(err)
	}
	decoded, _, err := ReadRecords(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	res := &Result{}
	res.Import(decoded)
	res.Import(decoded)
	var total int64
	keyed := 0
	for _, turn := range res.Turns {
		total += turn.Usage.Total()
		if turn.Key != "" {
			keyed++
		}
	}
	if keyed != 1 || res.ImportedUnkeyed != 2 || total != 28 {
		t.Fatalf("keyed %d unkeyed %d total %d turns %+v", keyed, res.ImportedUnkeyed, total, res.Turns)
	}
	res.Import([]model.Turn{{Key: "claude|m|r", Agent: model.AgentClaude, Model: "m", Usage: model.Usage{Input: 10, Output: 40}}})
	total = 0
	for _, turn := range res.Turns {
		total += turn.Usage.Total()
	}
	if total != 64 || res.ImportedDuplicates != 2 {
		t.Fatalf("fuller import total %d duplicates %d", total, res.ImportedDuplicates)
	}
}

func TestFileCacheAppendCountsOnlyTheNewCall(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/s.jsonl"
	first := claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 10, 100, 0, 0)
	second := claudeLine("msg_2", "req_2", "claude-opus-5", "2026-08-01T10:05:00Z", 5, 40, 0, 0)
	writeFile(t, path, first)
	cacheDir := t.TempDir()
	ctx := withFileCache(context.Background(), cacheDir, "ns", model.AgentClaude)
	claude := &Claude{}
	parses := 0
	read := func() []model.Turn {
		return cachedParsedFile(ctx, path, "claude-jsonl-v1", func() []model.Turn {
			parses++
			return claude.scanFile(path, false)
		})
	}
	if got := totalOut(read()); got != 100 || parses != 1 {
		t.Fatalf("first read output %d parses %d", got, parses)
	}
	if got := totalOut(read()); got != 100 || parses != 1 {
		t.Fatalf("cached read output %d parses %d", got, parses)
	}
	writeFile(t, path, first, second)
	if got := totalOut(read()); got != 140 || parses != 2 {
		t.Fatalf("appended file output %d parses %d", got, parses)
	}
}
