package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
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
		first := claudeLog(t, path)
		second := claudeLog(t, path)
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
		first := codexLog(t, path)
		second := codexLog(t, path)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzGeminiSession(f *testing.F) {
	f.Add([]byte(`{"sessionId":"s","kind":"main","messages":[{"type":"gemini","model":"gemini-2.5-pro","tokens":{"input":100,"output":10,"cached":25,"thoughts":3}}]}`))
	f.Add([]byte(`{"kind":"main","messages":[{"type":"gemini","model":"m","tokens":{"input":100,"cached":-40,"output":10}}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		first := turnValues(scanGemini(bytes.NewReader(data), true, "", true))
		second := turnValues(scanGemini(bytes.NewReader(data), true, "", true))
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
		m, _ := parseAntigravityGeneration(data)
		for _, usage := range append(m.retries, m.primary) {
			assertParsedUsage(t, []model.Turn{{Usage: usage.usage}})
		}
		if usage, ok := parseAntigravityUsage(data); ok {
			assertParsedUsage(t, []model.Turn{{Usage: usage.usage}})
		}
		step, _ := parseAntigravityStep(data)
		for _, usage := range append(step.retries, step.primary) {
			assertParsedUsage(t, []model.Turn{{Usage: usage.usage}})
		}
	})
}

func FuzzPiJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"message\",\"id\":\"m\",\"timestamp\":\"2026-09-01T00:00:00Z\",\"message\":{\"role\":\"assistant\",\"model\":\"m\",\"provider\":\"openai\",\"usage\":{\"input\":10,\"output\":4,\"cacheRead\":3,\"cacheWrite\":2}}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		path := filepath.Join(fuzzDir(t), "proj", "session.jsonl")
		writeFuzz(t, path, data)
		pi := &Pi{root: filepath.Dir(filepath.Dir(path))}
		first := scan(t, pi)
		second := scan(t, pi)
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
		first := scan(t, omp)
		second := scan(t, omp)
		assertParsedUsage(t, first)
		sameParse(t, first, second)
	})
}

func FuzzQwenJSONL(f *testing.F) {
	f.Add([]byte("{\"type\":\"assistant\",\"uuid\":\"u\",\"sessionId\":\"s\",\"timestamp\":\"2026-09-01T00:00:00Z\",\"usageMetadata\":{\"promptTokenCount\":100,\"candidatesTokenCount\":10,\"thoughtsTokenCount\":3,\"cachedContentTokenCount\":25}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		data = fuzzBytes(data)
		read := func() []model.Turn {
			turns, _, _ := parseQwen("chat.jsonl", bytes.NewReader(data))
			return turnValues(turns)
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
	var item model.Record
	item.Set(&model.Turn{Key: "claude|m|r", Agent: model.AgentClaude, Model: "m", Usage: model.Usage{Input: 10, Output: 4}})
	if err := WriteRecords(&buf, []*model.Record{&item}); err != nil {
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

func TestJSONLinesKeepsUsageAfterLargeEmbeddedStrings(t *testing.T) {
	head := `{"type":"assistant","message":{"content":[{"text":"`
	tail := `","type":"text"}],"model":"m","usage":{"input_tokens":10,"output_tokens":5}},"timestamp":"2026-09-10T00:00:00Z"}`
	// split an escaped quote exactly at a read boundary
	chunk := bytes.Repeat([]byte("x"), 256<<10)
	var parts []io.Reader
	parts = append(parts, strings.NewReader(head), bytes.NewReader(chunk[len(head)+1:]), strings.NewReader(`\`))
	for range 256 {
		parts = append(parts, strings.NewReader(`"`), bytes.NewReader(chunk[2:]), strings.NewReader(`\`))
	}
	parts = append(parts, strings.NewReader(`"`+tail))
	turns := (&Claude{}).scanLog(io.MultiReader(parts...), "s.jsonl")
	if len(turns) != 1 || turns[0].Usage.Total() != 15 {
		t.Fatalf("expected 15 tokens after the embedded text, got %#v", turns)
	}
}

func lastLine(lines [][]byte) []byte {
	if len(lines) == 0 {
		return nil
	}
	return lines[len(lines)-1]
}

// the narrow readers skip most of a line, so what they do read has to match a
// full decode, and anything unusual has to be left to one
func TestNarrowReadersMatchAFullDecode(t *testing.T) {
	const usage = `{"input_tokens":3,"output_tokens":4,"cache_read_input_tokens":5,"cache_creation_input_tokens":6,"cache_creation":{"ephemeral_1h_input_tokens":2},"service_tier":"batch","speed":"fast","inference_geo":"us","iterations":[{"type":"message","input_tokens":3}]}`
	const counts = `{"input_tokens":9,"cached_input_tokens":4,"cache_write_input_tokens":1,"output_tokens":7,"reasoning_output_tokens":2,"total_tokens":16}`
	claude := func(content, tail string) string {
		return `{"type":"assistant","timestamp":"2026-03-01T10:00:00Z","requestId":"r","sessionId":"s","cwd":"/work/café","gitBranch":"a\/b","isSidechain":true,"message":{"id":"m","model":"claude-x","content":` + content + `,"usage":` + usage + `}` + tail
	}
	var narrow, full claudeRecord
	var last claudeRepeats
	for name, line := range map[string]string{
		"text":            claude(`[{"type":"text","text":"a \"usage\":{ } ] \\"}]`, `}`),
		"spaced":          strings.NewReplacer(`":`, `" : `, `,"`, ` , "`).Replace(claude(`[]`, `}`)),
		"nested usage":    claude(`[{"type":"tool_use","name":"Bash","input":{"command":"cd \"/x\" && ls","usage":{"input_tokens":99}}}]`, `,"usage":{"input_tokens":88}}`),
		"string content":  claude(`"plain"`, `}`),
		"cut short":       claude(`[]`, ``),
		"trailing text":   claude(`[]`, `}x`),
		"fractional":      strings.Replace(claude(`[]`, `}`), `"input_tokens":3`, `"input_tokens":3.5`, 1),
		"null everywhere": `{"type":null,"cwd":null,"message":{"id":null,"usage":null,"content":null}}`,
	} {
		full = claudeRecord{}
		err := json.Unmarshal([]byte(line), &full)
		valid := err == nil || claudeContentOnly(err)
		if narrow.read([]byte(line), &last) != valid {
			t.Errorf("claude %s: read = %v, full decode valid = %v (%v)", name, !valid, valid, err)
			continue
		}
		if !valid {
			continue
		}
		// a plain step is dropped on purpose, and only tool calls are kept
		full.Message.Usage.Iterations = nil
		full.Message.Content = slices.DeleteFunc(full.Message.Content, func(c claudeToolUse) bool { return c.Type != "tool_use" })
		if len(full.Message.Content) == 0 && len(narrow.Message.Content) == 0 {
			full.Message.Content = narrow.Message.Content
		}
		if !reflect.DeepEqual(narrow, full) {
			t.Errorf("claude %s:\nread %+v\nfull %+v", name, narrow, full)
		}
	}
	// where a line was written is remembered from the line before
	older := func(cwd, side string) string {
		return `{"parentUuid":"p","isSidechain":` + side + `,"cwd":"` + cwd + `","sessionId":"s","gitBranch":"main","type":"assistant","timestamp":"2026-03-01T10:00:00Z","message":{"id":"m"}}`
	}
	newer := func(side, end string) string {
		return `{"parentUuid":"p","isSidechain":` + side + `,"message":{"id":"m"},"type":"assistant","timestamp":"2026-03-01T10:00:00Z"` + end + `}`
	}
	last = claudeRepeats{}
	for i, line := range []string{
		older("/a", "false"), older("/a", "false"), older("/a", "true"), older("/a", "true"), older("/a", "false"), older("/b", "false"), older("/b", "false"),
		newer("false", `,"cwd":"/c","sessionId":"t"`), newer("true", `,"cwd":"/c","sessionId":"t"`), newer("false", `,"cwd":"/c","sessionId":"u"`),
		newer("false", ``), newer("false", `,"cwd":"/d","isSidechain":true`), newer("false", `,"cwd":"/d","isSidechain":true`),
		`{"cwd":"/e","parentUuid":"p","gitBranch":"x","type":"assistant"}`, `{"cwd":"/f","parentUuid":"p","gitBranch":"x","type":"assistant"}`,
		`{"isSidechain":true,` + older("/b", "false")[1:], older("/b", "false"), `{"isSidechain":true,` + older("/b", "false")[1:],
	} {
		var want claudeRecord
		if err := json.Unmarshal([]byte(line), &want); err != nil {
			t.Fatal(err)
		}
		if !narrow.read([]byte(line), &last) || narrow.CWD != want.CWD || narrow.SessionID != want.SessionID ||
			narrow.GitBranch != want.GitBranch || narrow.IsSidechain != want.IsSidechain || narrow.Type != want.Type {
			t.Errorf("claude line %d:\nread %+v\nfull %+v", i, narrow, want)
		}
	}
	for _, text := range []string{
		`"plain"`, `"cd \"/a b\" && ls\n\t\\ \/x"`, `"12345678\\"`, `"1234567\u0041\u00e9"`, `"caf\u0000"`, `"café\n"`,
		`"\q"`, `"\ud83d\ude00\n"`, "\"12345678\x01\"", "\"1234\x1f678\"", "\"bad\xff\\n\"", "\"12345678\xff\"", `"\b\f"`, `null`, `7`,
	} {
		got, want := "before", "before"
		ok := textInto(&got, []byte(text))
		if err := json.Unmarshal([]byte(text), &want); ok != (err == nil) || ok && got != want {
			t.Errorf("text %q = %q, %v, full decode %q, %v", text, got, ok, want, err)
		}
	}
	for name, line := range map[string]string{
		"token count": `{"timestamp":"2026-03-01T10:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":` + counts + `,"last_token_usage":` + counts + `,"model_context_window":200},"rate_limits":{"x":[1,{}]}}}`,
		"no info":     `{"timestamp":"2026-03-01T10:00:00Z","type":"event_msg","payload":{"type":"token_count","info":null}}`,
		"record":      `{"timestamp":"2026-03-01T10:00:00Z","type":"token_usage_record","payload":{"thread_id":"t","turn_id":"u","response_id":"v","usage":` + counts + `}}`,
		"tool call":   `{"timestamp":"2026-03-01T10:00:00Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"cmd\":\"ls \\\"a\\\"\",\"workdir\":\"/w\"}"}}`,
		"settings":    `{"timestamp":"2026-03-01T10:00:00Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"service_tier":"priority"}}}`,
	} {
		var got, want codexRecord
		if err := json.Unmarshal([]byte(line), &want); err != nil {
			t.Fatal(err)
		}
		if head, _ := readCodexHead([]byte(line)); !got.read([]byte(line), head, &codexRepeats{}) || !reflect.DeepEqual(got, want) {
			t.Errorf("codex %s:\nread %+v\nfull %+v", name, got, want)
		}
	}
}
