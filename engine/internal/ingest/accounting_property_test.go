package ingest

import (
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
	turns := (&Codex{}).scanFile(path, nil)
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
