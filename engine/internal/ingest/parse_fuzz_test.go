package ingest

import (
	"bytes"
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func assertParsedUsage(t *testing.T, turns []model.Turn) {
	t.Helper()
	for _, turn := range turns {
		u := turn.Usage
		if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.CacheWrite1h < 0 || u.Reasoning < 0 || u.ContextTokens < 0 || u.Unclassified < 0 || u.Total() < 0 {
			t.Fatalf("usage went negative: %+v", u)
		}
		if u.CacheWrite1h > u.CacheWrite {
			t.Fatalf("1h cache is not a subset of cache writes: %+v", u)
		}
		limit := int64(model.MaxPerCallTokens)
		if turn.Aggregate {
			limit = math.MaxInt64 / 16
		}
		for _, v := range []int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.Reasoning, u.Unclassified} {
			if v > limit {
				t.Fatalf("bucket %d over limit %d in %+v", v, limit, turn)
			}
		}
	}
}

func sameParse(t *testing.T, a, b []model.Turn) {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("parse length %d then %d", len(a), len(b))
	}
	for i := range a {
		if a[i].Key != b[i].Key || a[i].Usage != b[i].Usage || a[i].Model != b[i].Model {
			t.Fatalf("parse changed at %d: %+v vs %+v", i, a[i], b[i])
		}
	}
}

func fuzzBytes(data []byte) []byte {
	if len(data) > 8<<10 {
		return data[:8<<10]
	}
	return data
}

func fuzzDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dagda-fuzz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func writeFuzz(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func FuzzClaudeJSONL(f *testing.F) {
	f.Add([]byte(claudeLine("msg_1", "req_1", "claude-opus-5", "2026-08-01T10:00:00Z", 10, 100, 1000, 50) + "\n"))
	f.Add([]byte("{"))
	f.Add([]byte("{\"usage\":\n{\"type\":\"assistant\",\"usage\":null}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "s.jsonl")
		writeFuzz(t, path, data)
		claude := &Claude{}
		first := claude.scanFile(path, false)
		second := claude.scanFile(path, false)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzCodexJSONL(f *testing.F) {
	f.Add([]byte(codexMeta("sess", "", "user", "gpt-5") + "\n" + codexTokens("2026-08-01T10:00:03Z", 100, 40, 7) + "\n"))
	f.Add([]byte("{\"type\":\"event_msg\",\"payload\":{\"type\":\"token_count\",\"info\":{\"last_token_usage\":{\"input_tokens\":100,\"cached_input_tokens\":-50,\"output_tokens\":10}}}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "archived_sessions", "rollout.jsonl")
		writeFuzz(t, path, data)
		codex := &Codex{}
		first := codex.scanFile(path, nil)
		second := codex.scanFile(path, nil)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzGeminiSession(f *testing.F) {
	f.Add([]byte(`{"sessionId":"s","kind":"main","messages":[{"type":"gemini","model":"gemini-2.5-pro","tokens":{"input":100,"output":10,"cached":25,"thoughts":3}}]}`))
	f.Add([]byte(`{"kind":"main","messages":[{"type":"gemini","model":"m","tokens":{"input":100,"cached":-40,"output":10}}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "session.json")
		writeFuzz(t, path, data)
		gemini := &Gemini{}
		first := gemini.scanFile(path)
		second := gemini.scanFile(path)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzGrokUsage(f *testing.F) {
	f.Add([]byte(`{"sessionId":"s","turns":[{"turnNumber":1,"endedAt":"2026-09-18T12:00:00Z","inputTokens":100,"outputTokens":10,"cachedReadTokens":40,"cacheCreationTokens":10,"reasoningTokens":2,"totalTokens":110,"modelCalls":1,"modelUsage":{"grok-4":{"inputTokens":100,"outputTokens":10,"cachedReadTokens":40,"cacheCreationTokens":10,"reasoningTokens":2,"totalTokens":110,"modelCalls":1}}}]}`))
	f.Add([]byte("{"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		root := fuzzDir(t)
		writeFuzz(t, filepath.Join(root, "sessions", "g", "s", "usage.json"), data)
		read := func() []model.Turn {
			var turns []model.Turn
			_ = newGrokAt(root).Scan(context.Background(), func(turn model.Turn) { turns = append(turns, turn) })
			return turns
		}
		first := read()
		second := read()
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzAntigravityStream(f *testing.F) {
	f.Add([]byte("{\"event\":\"result\",\"result\":{\"conversation_id\":\"c\",\"num_turns\":1,\"usage\":{\"input_tokens\":10,\"output_tokens\":4,\"cache_read_tokens\":3,\"thinking_tokens\":1}}}\n"))
	f.Add([]byte("not json\n{\"event\":\"step_update\"}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		root := fuzzDir(t)
		writeFuzz(t, filepath.Join(root, "conversation.jsonl"), data)
		read := func() []model.Turn {
			var turns []model.Turn
			_ = scanAntigravityStreams(context.Background(), root, func(turn model.Turn) { turns = append(turns, turn) })
			return turns
		}
		first := read()
		second := read()
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzAntigravityProto(f *testing.F) {
	f.Add([]byte{0x08, 0x01})
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		_, _, _, _, usages, _ := parseAntigravityGeneration(data)
		for _, usage := range usages {
			assertParsedUsage(t, []model.Turn{{Usage: usage.usage}})
		}
		if usage, ok := parseAntigravityUsage(data); ok {
			assertParsedUsage(t, []model.Turn{{Usage: usage.usage}})
		}
		_, _ = parseAntigravityStepTimestamp(data)
	})
}

func FuzzPiJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"message\",\"id\":\"m\",\"timestamp\":\"2026-09-01T00:00:00Z\",\"message\":{\"role\":\"assistant\",\"model\":\"m\",\"provider\":\"openai\",\"usage\":{\"input\":10,\"output\":4,\"cacheRead\":3,\"cacheWrite\":2}}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "proj", "session.jsonl")
		writeFuzz(t, path, data)
		pi := &Pi{}
		first := pi.scanFile(path)
		second := pi.scanFile(path)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzOpenClaudeJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"assistant\",\"sessionId\":\"s\",\"timestamp\":\"2026-09-01T12:00:00Z\",\"message\":{\"id\":\"m\",\"model\":\"requested\",\"usage\":{\"input_tokens\":10,\"output_tokens\":2,\"cache_read_input_tokens\":4,\"cache_creation_input_tokens\":3}}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "s.jsonl")
		writeFuzz(t, path, data)
		first := scanOpenClaudeFile(path)
		second := scanOpenClaudeFile(path)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzOMPJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"session\",\"id\":\"s\",\"cwd\":\"/work\"}\n{\"type\":\"message\",\"id\":\"e\",\"timestamp\":\"2026-09-01T00:01:00Z\",\"message\":{\"role\":\"assistant\",\"model\":\"m\",\"usage\":{\"input\":10,\"output\":2,\"cacheRead\":3,\"cacheWrite\":4}}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "p", "s.jsonl")
		writeFuzz(t, path, data)
		omp := &OMP{root: filepath.Dir(filepath.Dir(path))}
		first := omp.scanFile(path)
		second := omp.scanFile(path)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzQwenJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"assistant\",\"uuid\":\"u\",\"sessionId\":\"s\",\"timestamp\":\"2026-09-01T00:00:00Z\",\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":10,\"thoughtsTokenCount\":3,\"cachedContentTokenCount\":25}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "chat.jsonl")
		writeFuzz(t, path, data)
		qwen := &Qwen{}
		read := func() []model.Turn {
			var turns []model.Turn
			_ = qwen.scanFile(path, func(turn model.Turn) { turns = append(turns, turn) })
			return turns
		}
		first := read()
		second := read()
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzDroidSession(f *testing.F) {
	f.Add([]byte("{\"type\":\"session_start\",\"id\":\"s\",\"timestamp\":\"2026-09-01T00:00:00Z\",\"cwd\":\"/work/repo\"}\n"), []byte(`{"model":"m","tokenUsage":{"inputTokens":100,"outputTokens":20,"cacheReadTokens":40,"cacheCreationTokens":30,"thinkingTokens":5}}`))
	f.Fuzz(func(t *testing.T, transcript, settings []byte) {
		transcript, settings = fuzzBytes(transcript), fuzzBytes(settings)
		dir := fuzzDir(t)
		writeFuzz(t, filepath.Join(dir, "session.jsonl"), transcript)
		writeFuzz(t, filepath.Join(dir, "session.settings.json"), settings)
		droid := &Droid{root: "/dagda-fuzz-root"}
		first := droid.scanFile(filepath.Join(dir, "session.jsonl"))
		second := droid.scanFile(filepath.Join(dir, "session.jsonl"))
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzOpenCodeMessage(f *testing.F) {
	f.Add(`{"role":"assistant","modelID":"m","providerID":"openai","tokens":{"input":10,"output":4,"reasoning":1,"cache":{"read":3,"write":2}}}`)
	f.Fuzz(func(t *testing.T, body string) {
		if len(body) > 4<<10 {
			body = body[:4<<10]
		}
		path := filepath.Join(fuzzDir(t), "opencode.db")
		db := openKiloFixture(t, path, false, true)
		_, _ = db.Exec(`INSERT INTO message(id, session_id, time_created, data) VALUES('row', 'ses_main', 1788256800000, ?)`, body)
		read := func() []model.Turn {
			var turns []model.Turn
			_ = (&OpenCode{dbPath: path}).Scan(context.Background(), func(turn model.Turn) { turns = append(turns, turn) })
			return turns
		}
		first := read()
		second := read()
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzReadRecords(f *testing.F) {
	var buf bytes.Buffer
	if err := WriteRecords(&buf, []model.Turn{{Key: "claude|m|r", Agent: model.AgentClaude, Model: "m", Usage: model.Usage{Input: 10, Output: 4}}}); err != nil {
		f.Fatal(err)
	}
	f.Add(buf.Bytes())
	f.Add([]byte("not an export"))
	f.Fuzz(func(t *testing.T, data []byte) {
		turns, _, err := ReadRecords(bytes.NewReader(data))
		if err != nil {
			return
		}
		assertParsedUsage(t, turns)
		for _, turn := range turns {
			if turn.Agent == "" {
				t.Fatal("export accepted a turn with no agent")
			}
		}
	})
}

func TestJSONLinesKeepsALongLineAndTheLineAfterAnOversizeOne(t *testing.T) {
	long := bytes.Repeat([]byte("a"), 300<<10)
	// the limit is checked while a line is buffered and again on its tail, so
	// one line goes over early and the other only at the end
	over := bytes.Repeat([]byte("b"), maxLine+(512<<10))
	next := []byte(`{"ok":true}`)
	nl := []byte{'\n'}
	var parts []io.Reader
	for _, part := range [][]byte{long, nl, over, nl, over[:maxLine+8], nl, next} {
		parts = append(parts, bytes.NewReader(part))
	}
	var lines [][]byte
	for line := range jsonLines(io.MultiReader(parts...)) {
		lines = append(lines, append([]byte(nil), line...))
	}
	if len(lines) != 2 || !bytes.Equal(lines[0], long) || !bytes.Equal(lines[1], next) {
		t.Fatalf("got %d lines, last %q", len(lines), lastLine(lines))
	}
}

func lastLine(lines [][]byte) []byte {
	if len(lines) == 0 {
		return nil
	}
	return lines[len(lines)-1]
}
