package ingest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestQwenNetsGrossPromptAndIncludesThoughtsInOutput(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "project", "chats", "s.jsonl"),
		`{"uuid":"u1","sessionId":"s1","timestamp":"2026-09-01T10:00:00Z","type":"assistant","cwd":"/work/qwen","model":"qwen3","usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":80,"thoughtsTokenCount":20,"cachedContentTokenCount":700}}`)
	turns := scan(t, newQwenAt(root))
	if len(turns) != 1 {
		t.Fatalf("turns = %d", len(turns))
	}
	want := model.Usage{Input: 300, Output: 100, CacheRead: 700, Reasoning: 20, ContextTokens: 1000}
	if turns[0].Usage != want || turns[0].Project != "/work/qwen" {
		t.Fatalf("turn = %+v, want usage %+v", turns[0], want)
	}
}

func TestQwenUsesTheRecordedTotalToCountThinkingOnce(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "p", "chats", "s.jsonl"),
		`{"uuid":"u","sessionId":"s","type":"user","executionContext":{"modelId":"m","authType":"openai"}}`,
		`{"uuid":"a","sessionId":"s","type":"assistant","model":"m","timestamp":"2026-09-01T10:00:00Z","usageMetadata":{"promptTokenCount":1000,"cachedContentTokenCount":700,"candidatesTokenCount":80,"thoughtsTokenCount":20}}`,
		`{"uuid":"b","sessionId":"s","type":"assistant","model":"m","timestamp":"2026-09-01T10:01:00Z","usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":80,"thoughtsTokenCount":20,"totalTokenCount":1100}}`,
		`{"uuid":"c","sessionId":"s","type":"assistant","model":"other","timestamp":"2026-09-01T10:02:00Z","usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":80,"thoughtsTokenCount":20,"totalTokenCount":1080}}`,
		`{"uuid":"d","sessionId":"s","type":"assistant","timestamp":"2026-09-01T10:03:00Z","usageMetadata":{"promptTokenCount":1000,"totalTokenCount":1080}}`,
		`{"uuid":"e","sessionId":"s","type":"assistant","timestamp":"2026-09-01T10:04:00Z","usageMetadata":{"totalTokenCount":1080}}`)
	got := scan(t, newQwenAt(root))
	if len(got) != 5 {
		t.Fatalf("got %d calls, want 5", len(got))
	}
	for i, want := range []model.Usage{
		{Input: 300, CacheRead: 700, Output: 80, Reasoning: 20, ContextTokens: 1000},
		{Input: 1000, Output: 100, Reasoning: 20, ContextTokens: 1000},
		{Input: 1000, Output: 80, Reasoning: 20, ContextTokens: 1000},
		{Input: 1000, Output: 80, ContextTokens: 1000},
		{Unclassified: 1080},
	} {
		if got[i].Usage != want {
			t.Errorf("row %d: got %+v, want %+v", i, got[i].Usage, want)
		}
	}
}

func TestQwenKeepsReportingIncompleteFilesBesideCachedCalls(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "p", "chats", "a.jsonl"),
		`{"uuid":"a","sessionId":"s","timestamp":"2026-09-01T10:00:00Z","type":"assistant","usageMetadata":{"promptTokenCount":20}}`)
	writeFile(t, filepath.Join(root, "p", "chats", "b.jsonl"),
		`{"uuid":"b","sessionId":"s","timestamp":"2026-09-01T10:01:00Z","type":"assistant","usageMetadata":{"promptTokenCount":40}}`,
		`{"uuid":"c","sessionId":"s","type":"assistant","usageMetadata":{"promptTokenCount":80}}`)
	for range 2 {
		res, err := RunCached(context.Background(), []Scanner{newQwenAt(root)}, cache)
		if err != nil {
			t.Fatal(err)
		}
		res.Wait()
		if len(res.Errors) != 1 || res.CacheHits != 0 || len(res.Turns) != 2 || res.Turns[1].Usage.Input != 40 {
			t.Fatalf("got %d calls, %d hits and warnings %v", len(res.Turns), res.CacheHits, res.Errors)
		}
	}
}

func TestQwenForkedHistoryDeduplicatesByRecordedOrigin(t *testing.T) {
	root := t.TempDir()
	original := `{"uuid":"u1","sessionId":"parent","timestamp":"2026-09-01T10:00:00Z","type":"assistant","usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":0,"cachedContentTokenCount":3}}`
	fork := `{"uuid":"u1","sessionId":"child","timestamp":"2026-09-01T10:00:00Z","type":"assistant","forkedFrom":{"sessionId":"parent","messageUuid":"u1"},"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":0,"cachedContentTokenCount":3}}`
	writeFile(t, filepath.Join(root, "p", "chats", "a.jsonl"), original)
	writeFile(t, filepath.Join(root, "p", "chats", "archive", "b.jsonl"), fork)
	result, err := Run(context.Background(), []Scanner{newQwenAt(root)})
	if err != nil || len(result.Errors) != 0 || len(result.Turns) != 1 || result.Duplicates != 1 {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
}
