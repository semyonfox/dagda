package ingest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// the usage block is Anthropic's own compaction example: the top-level counts
// match the message step and leave the compaction step out
const claudeCompactedCall = `{"type":"assistant","timestamp":"2026-10-01T10:00:00Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":23000,"output_tokens":1000,"speed":"fast","iterations":[{"type":"compaction","input_tokens":180000,"output_tokens":3500},{"type":"message","input_tokens":23000,"output_tokens":1000}]}}}`

func TestClaudeCountsCompactionStepsAndFastMode(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "a.jsonl"), claudeCompactedCall)
	// a resumed transcript replays the call, compaction step included
	writeFile(t, filepath.Join(proj, "b.jsonl"), claudeCompactedCall)

	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 2 || res.Duplicates != 2 {
		t.Fatalf("want 2 turns and 2 duplicates, got %d and %d: %+v", len(res.Turns), res.Duplicates, res.Turns)
	}
	var input, output int64
	for _, turn := range res.Turns {
		input += turn.Usage.Input
		output += turn.Usage.Output
		if turn.Model != "claude-opus-5-fast" {
			t.Fatalf("fast mode must price at the -fast rates: %q", turn.Model)
		}
	}
	// 180000 + 23000 and 3500 + 1000, the documented billed totals
	if input != 203000 || output != 4500 {
		t.Fatalf("billed input %d output %d", input, output)
	}
}

func TestClaudeCountsCompactionOnlyCall(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "-proj", "a.jsonl"),
		`{"type":"assistant","timestamp":"2026-10-01T10:00:00Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":0,"output_tokens":0,"iterations":[{"type":"c\u006fmpaction","input_tokens":144,"output_tokens":276}]}}}`)
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 1 || res.Turns[0].Usage.Input != 144 || res.Turns[0].Usage.Output != 276 {
		t.Fatalf("compaction-only call: %+v", res.Turns)
	}
}

func TestClaudeCountsAdvisorStepsAtTheirOwnModel(t *testing.T) {
	root := t.TempDir()
	call := `{"type":"assistant","timestamp":"2026-10-01T10:00:00Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-sonnet-5","usage":{"input_tokens":400,"output_tokens":50,"iterations":[{"type":"message","input_tokens":300,"output_tokens":20},{"type":"advisor_message","model":"claude-opus-5","input_tokens":1200,"cache_read_input_tokens":800,"output_tokens":90},{"type":"advisor_message","model":"<synthetic>","input_tokens":7,"output_tokens":7},{"type":"message","input_tokens":100,"output_tokens":30}]}}}`
	writeFile(t, filepath.Join(root, "projects", "-proj", "a.jsonl"), call)
	writeFile(t, filepath.Join(root, "projects", "-proj", "b.jsonl"), call)
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 2 || res.Duplicates != 2 {
		t.Fatalf("want executor and advisor turns once each, got %+v (dups %d)", res.Turns, res.Duplicates)
	}
	byModel := map[string]int64{}
	for _, turn := range res.Turns {
		byModel[turn.Model] += turn.Usage.Input + turn.Usage.CacheRead + turn.Usage.Output
	}
	// executor 400 + 50, advisor 1200 + 800 + 90
	if byModel["claude-sonnet-5"] != 450 || byModel["claude-opus-5"] != 2090 {
		t.Fatalf("usage by model: %v", byModel)
	}
}

func TestClaudeFastModeSurvivesSnapshotOrder(t *testing.T) {
	root := t.TempDir()
	early := `{"type":"assistant","timestamp":"2026-10-01T10:00:00Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":1}}}`
	final := `{"type":"assistant","timestamp":"2026-10-01T10:00:02Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":90,"speed":"fast"}}}`
	writeFile(t, filepath.Join(root, "projects", "-proj", "a.jsonl"), early, final)
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 1 || res.Turns[0].Model != "claude-opus-5-fast" || res.Turns[0].Usage.Output != 90 {
		t.Fatalf("snapshots: %+v", res.Turns)
	}
}

func TestClaudeBatchTierSurvivesSnapshotOrder(t *testing.T) {
	root := t.TempDir()
	standard := `{"type":"assistant","timestamp":"2026-10-01T09:59:59Z","requestId":"req_0","sessionId":"s","message":{"id":"msg_0","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":4}}}`
	early := `{"type":"assistant","timestamp":"2026-10-01T10:00:00Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":1}}}`
	full := `{"type":"assistant","timestamp":"2026-10-01T10:00:02Z","requestId":"req_1","sessionId":"s","message":{"id":"msg_1","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":90,"service_tier":"batch"}}}`
	laterSmall := `{"type":"assistant","timestamp":"2026-10-01T10:00:03Z","requestId":"req_2","sessionId":"s","message":{"id":"msg_2","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":1,"service_tier":"batch"}}}`
	earlyLarge := `{"type":"assistant","timestamp":"2026-10-01T10:00:01Z","requestId":"req_2","sessionId":"s","message":{"id":"msg_2","model":"claude-opus-5","usage":{"input_tokens":5,"output_tokens":90}}}`
	writeFile(t, filepath.Join(root, "projects", "-proj", "a.jsonl"), standard, early, full, earlyLarge, laterSmall)
	cache := t.TempDir()
	for range 2 {
		res, err := RunCached(context.Background(), []Scanner{newClaudeAt(root)}, cache)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Turns) != 3 {
			t.Fatalf("got %d calls, want 3", len(res.Turns))
		}
		if first := res.Turns[0]; first.ServiceTier != "" || first.Usage.Output != 4 {
			t.Fatalf("batch update changed the preceding call: %+v", first.Turn())
		}
		for _, turn := range res.Turns[1:] {
			if turn.ServiceTier != "batch" || turn.Usage.Output != 90 {
				t.Fatalf("snapshot lost batch tier or usage: %+v", turn.Turn())
			}
		}
	}
}

func BenchmarkClaudeScanFile(b *testing.B) {
	path := filepath.Join(b.TempDir(), "session.jsonl")
	output := strings.Repeat("x", 8<<10)
	var lines []string
	for i := range 1000 {
		id := strconv.Itoa(i)
		usage := `"usage":{"input_tokens":10,"output_tokens":200,"cache_read_input_tokens":30000,"cache_creation_input_tokens":500,"cache_creation":{"ephemeral_1h_input_tokens":0},"service_tier":"standard"}`
		lines = append(lines,
			`{"type":"assistant","timestamp":"2026-08-01T10:00:00.000Z","requestId":"req_`+id+`","sessionId":"s1","cwd":"/proj","message":{"id":"msg_`+id+`","model":"claude-opus-5","content":[{"type":"text","text":"`+strings.Repeat("words ", 100)+`"}],`+usage+`}}`,
			`{"type":"assistant","timestamp":"2026-08-01T10:00:00.000Z","requestId":"req_`+id+`","sessionId":"s1","cwd":"/proj","message":{"id":"msg_`+id+`","model":"claude-opus-5","content":[{"type":"text","text":"running it"},{"type":"tool_use","id":"tu_`+id+`","name":"Bash","input":{"command":"cd /proj/sub && make test"}}],`+usage+`}}`,
			`{"type":"user","timestamp":"2026-08-01T10:00:01.000Z","sessionId":"s1","cwd":"/proj","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_`+id+`","content":"`+output+`"}]}}`,
		)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if got := claudeLog(b, path); len(got) != 1000 {
			b.Fatalf("got %d turns", len(got))
		}
	}
}

func TestClaudeCountsAReplyDeclinedPartway(t *testing.T) {
	root := t.TempDir()
	call := func(id string, declinedOutput int64) string {
		return `{"type":"assistant","timestamp":"2026-12-10T10:00:00Z","requestId":"req_` + id + `","sessionId":"s","message":{"id":"msg_` + id + `","model":"claude-opus-4-8","usage":{"input_tokens":103,"output_tokens":20,"iterations":[{"type":"message","model":"claude-opus-5-5","input_tokens":100,"output_tokens":` + itoa(declinedOutput) + `},{"type":"fallback_message","model":"claude-opus-4-8","input_tokens":103,"output_tokens":20}]}}}`
	}
	writeFile(t, filepath.Join(root, "projects", "-proj", "a.jsonl"), call("partway", 3), call("before_output", 0))
	byModel := map[string]int64{}
	for _, turn := range scan(t, newClaudeAt(root)) {
		byModel[turn.Model] += turn.Usage.Total()
	}
	// both answers count, 2 * (103 + 20), and only the decline that wrote something, 100 + 3
	if byModel["claude-opus-4-8"] != 246 || byModel["claude-opus-5-5"] != 103 {
		t.Fatalf("usage by model: %v", byModel)
	}
}

func TestClaudeSideQuestionDoesNotRecountItsParent(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "-proj")
	writeFile(t, filepath.Join(proj, "s1.jsonl"), claudeLine("msg_1", "req_1", "claude-opus-5", "2026-12-10T10:00:00Z", 1000, 500, 0, 0))
	writeFile(t, filepath.Join(proj, "s1", "subagents", "agent-aside_question-1.jsonl"),
		claudeLine("msg_1", "req_side", "claude-opus-5", "2026-12-10T10:00:05Z", 1000, 480, 0, 0),
		claudeLine("msg_2", "req_side", "claude-opus-5", "2026-12-10T10:00:09Z", 100, 50, 0, 0))
	if got := sumUsage(scan(t, newClaudeAt(root))).Total(); got != 1650 {
		t.Fatalf("total = %d, want the parent's 1500 once and the side question's own 150", got)
	}
}

func TestClaudeThinkingIsASubsetOfOutput(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "projects", "proj", "s1.jsonl"),
		`{"type":"assistant","timestamp":"2026-09-10T12:00:00Z","message":{"id":"m","model":"claude-opus-5","usage":{"input_tokens":10,"output_tokens":30,"output_tokens_details":{"thinking_tokens":12},"iterations":[{"type":"advisor_message","model":"claude-sonnet-4-6","input_tokens":5,"output_tokens":7,"output_tokens_details":{"thinking_tokens":8}}]}}}`)
	got := sumUsage(scan(t, newClaudeAt(root)))
	if got.Total() != 52 || got.Output != 37 || got.Reasoning != 19 {
		t.Fatalf("got %#v, want 19 of 37 output tokens for thinking", got)
	}
}

func TestClaudeSideCopiesDoNotHideGatewayCalls(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "projects", "proj")
	agent := filepath.Join(proj, "s1", "subagents")
	line := func(req string, input int64) string {
		return claudeLine("reused", req, "claude-opus-5", "2026-12-10T10:00:00Z", input, 5, 0, 0)
	}
	writeFile(t, filepath.Join(agent, "agent-work.jsonl"), line("one", 1000), line("two", 2000))
	writeFile(t, filepath.Join(agent, "agent-aside_question-1.jsonl"), line("a", 10), line("a2", 40))
	writeFile(t, filepath.Join(agent, "agent-aside_question-2.jsonl"), line("b", 10))
	for _, present := range []bool{false, true} {
		if present {
			writeFile(t, filepath.Join(proj, "s1.jsonl"), line("parent", 10))
		}
		if got := sumUsage(scan(t, newClaudeAt(root))).Total(); got != 3070 {
			t.Fatalf("parent present %t: got %d, want 1005 + 2005 + 15 + 45", present, got)
		}
	}
}
