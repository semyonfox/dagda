package ingest

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// fixtures follow each vendor's source where it is open, and otherwise the
// samples other usage tools test against
func TestFixtureOnlyReadersSplitUsage(t *testing.T) {
	const when = "2026-12-10T10:00:00Z"
	piHeader := `{"type":"session","version":3,"id":"s","timestamp":"` + when + `","cwd":"/proj"}`
	piReply := `{"type":"message","id":"e1","timestamp":"` + when + `","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-5","usage":{"input":2,"output":49,"cacheRead":40625,"cacheWrite":332}}}`
	for name, tc := range map[string]struct {
		files map[string][]string
		scan  func(root string) Scanner
		want  model.Usage
		model string
	}{
		"command code prompt total includes the cache": {
			files: map[string][]string{
				"p/a.jsonl": {`{"type":"session","version":3,"id":"s","cwd":"/proj"}`, `{"type":"model_change","model":"deepseek/deepseek-v4"}`,
					`{"type":"message","id":"e1","timestamp":"` + when + `","message":{"role":"assistant"},"usage":{"inputTokens":100,"outputTokens":10,"cacheReadTokens":60,"cacheWriteTokens":15}}`},
				// /fork copies the entry
				"p/b.jsonl": {`{"type":"session","version":3,"id":"fork","cwd":"/proj"}`,
					`{"type":"message","id":"e1","timestamp":"` + when + `","model":"deepseek/deepseek-v4","message":{"role":"assistant"},"usage":{"inputTokens":100,"outputTokens":10,"cacheReadTokens":60,"cacheWriteTokens":15}}`},
			},
			scan:  func(root string) Scanner { return &CommandCode{root: root} },
			want:  model.Usage{Input: 25, Output: 10, CacheRead: 60, CacheWrite: 15},
			model: "deepseek/deepseek-v4",
		},
		"codebuddy repeats usage on each part of a reply": {
			files: map[string][]string{"p/a.jsonl": {
				`{"id":"a1","timestamp":1796896800000,"type":"message","role":"assistant","status":"completed","sessionId":"s","cwd":"/proj","providerData":{"model":"glm-5.2","messageId":"m1"},"message":{"usage":{"input_tokens":24486,"output_tokens":3,"total_tokens":24489,"cache_read_input_tokens":14720}}}`,
				`{"id":"a2","timestamp":1796896800000,"type":"function_call","sessionId":"s","cwd":"/proj","providerData":{"requestModelId":"glm-5.2","messageId":"m1","rawUsage":{"prompt_tokens":24486,"completion_tokens":3,"prompt_cache_hit_tokens":14720}}}`}},
			scan:  func(root string) Scanner { return &Tencent{agent: "codebuddy", root: root} },
			want:  model.Usage{Input: 9766, Output: 3, CacheRead: 14720},
			model: "glm-5.2",
		},
		"reasonix skips turn markers and estimates": {
			files: map[string][]string{"2026-12-10.jsonl": {
				`{"ts":"` + when + `","model":"deepseek/deepseek-v4","prompt":100,"completion":20,"reasoning":5,"cache_hit":30,"cache_miss":70,"cache_write":10,"total":120,"requests":1,"estimated":false}`,
				`{"ts":"` + when + `","model":"deepseek/deepseek-v4","prompt":900,"completion":90,"total":990,"requests":1,"estimated":true}`,
				`{"ts":"` + when + `","turn":true}`}},
			scan:  func(root string) Scanner { return &Reasonix{root: root} },
			want:  model.Usage{Input: 60, Output: 20, CacheRead: 30, CacheWrite: 10, Reasoning: 5},
			model: "deepseek-v4",
		},
		"junie": {
			files: map[string][]string{"session-1/events.jsonl": {
				`{"kind":"SessionA2uxEvent","event":{"agentEvent":{"kind":"AgentStateUpdatedEvent","text":"LlmResponseMetadataEvent"}},"timestampMs":1796896800000}`,
				`{"kind":"SessionA2uxEvent","event":{"agentEvent":{"kind":"LlmResponseMetad\u0061taEvent","modelUsage":[{"model":"claude-sonnet-4-6","cost":0.00125,"inputTokens":100,"cacheInputTokens":20,"cacheCreateTokens":30,"outputTokens":40,"time":1}]}},"timestampMs":1796896800000}`}},
			scan:  func(root string) Scanner { return &Junie{root: root} },
			want:  model.Usage{Input: 100, Output: 40, CacheRead: 20, CacheWrite: 30},
			model: "claude-sonnet-4-6",
		},
		"senpi": {
			files: map[string][]string{"p/a.jsonl": {piHeader, piReply}},
			scan:  func(root string) Scanner { return &Senpi{roots: []string{root}} },
			want:  model.Usage{Input: 2, Output: 49, CacheRead: 40625, CacheWrite: 332},
			model: "claude-opus-5",
		},
		"gajae code": {
			files: map[string][]string{"p/a.jsonl": {piHeader, piReply}},
			scan:  func(root string) Scanner { return &OMP{root: root, fork: "gajae-code"} },
			want:  model.Usage{Input: 2, Output: 49, CacheRead: 40625, CacheWrite: 332},
			model: "claude-opus-5",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for path, lines := range tc.files {
				writeFile(t, filepath.Join(root, path), lines...)
			}
			scanner := tc.scan(root)
			res, err := Run(context.Background(), []Scanner{scanner})
			if err != nil || len(res.Errors) > 0 || len(res.Turns) != 1 {
				t.Fatalf("turns: %+v errors: %v %v", res.Turns, err, res.Errors)
			}
			got := res.Turns[0]
			got.Usage.ContextTokens = 0
			if got.Usage != tc.want || got.Model != tc.model || got.Agent != scanner.Agent() || got.Timestamp.IsZero() {
				t.Fatalf("got %+v, want %+v on %s", got, tc.want, tc.model)
			}
		})
	}
}

func TestMiMoCodeLeavesImportedRepliesToTheirOwnAgent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mimocode.db")
	db := openKiloFixture(t, path, false, true)
	reply := `{"role":"assistant","modelID":"mimo-v2.5","providerID":"xiaomi","tokens":{"input":10,"output":5}}`
	insertKiloLegacy(t, db, "copied", "ses_main", 1796896800000, reply)
	insertKiloLegacy(t, db, "own", "ses_main", 1796896800000, reply)
	if _, err := db.Exec(`CREATE TABLE external_import(source TEXT, source_key TEXT, message_ids TEXT); INSERT INTO external_import VALUES('cc','s1','["copied"]')`); err != nil {
		t.Fatal(err)
	}
	linked := map[string]string{}
	for _, turn := range scan(t, &MiMoCode{dbPaths: []string{path}}) {
		if turn.Agent != "mimo-code" {
			t.Fatalf("agent = %s", turn.Agent)
		}
		linked[turn.Key] = turn.RuntimeSessionID
	}
	if len(linked) != 2 || linked["mimo-code|copied"] != "s1" || linked["mimo-code|own"] != "" {
		t.Fatalf("links: %v", linked)
	}
}

func TestMuseReadsCompletionsOncePerStream(t *testing.T) {
	isolateProviderDiscovery(t)
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	root := filepath.Join(data, "muse", "sessions", "2026", "12", "10", "parent")
	record := func(stream, identity, kind, name, counts string, micros int) string {
		return fmt.Sprintf(`{"schema_version":1,"stream":{"kind":"session","id":%q},%s,"recorded_at":1796896800000%03d,"record_type":"event","payload_type":"runtime.session","payload_schema_version":1,"payload":{"kind":"run","event":{"kind":%q,"model":%s,"usage":{%s}}}}`, stream, identity, micros, kind, name, counts)
	}
	const spark = `"muse-spark-1.3-contributor"`
	const usage = `"input_tokens":100,"cached_tokens":30,"cache_read_tokens":30,"output_tokens":20,"reasoning_tokens":8`
	modelCall := record("parent", `"id":"e1"`, "model_completed", spark, usage, 1)
	review := record("parent", `"sequence":0`, "automated_review_completed", `{"model_id":"other"}`, `"input_tokens":50,"cached_input_tokens":10,"cache_write_tokens":5,"output_tokens":2,"total_tokens":52`, 2)
	writeFile(t, filepath.Join(root, "session.jsonl"),
		`{"schema_version":1,"stream":{"kind":"session","id":"parent"},"record_type":"event","payload_type":"runtime.session.metadata","payload_schema_version":1,"payload":{"kind":"metadata","record":{"workspace_root":"/project","provider_id":"meta","model_id":"muse-spark-1.3-contributor"}}}`,
		modelCall, modelCall, review, review,
		record("parent", `"id":"e2"`, "workflow_child_lifecycle", spark, usage, 3),
		record("parent", `"id":"e3"`, "model_completed", spark, usage+`,"cache_write_tokens":5`, 4),
		record("parent", `"id":"e4"`, "model_completed", spark, usage+`,"cached_input_tokens":31`, 5),
		record("parent", `"id":"e5"`, "model_completed", spark, usage+`,"total_tokens":119`, 6))
	writeFile(t, filepath.Join(root, "subagent", "child", "session.jsonl"),
		record("child", `"id":"e1"`, "model_completed", spark, usage+`,"cache_write_tokens":5,"total_tokens":125`, 7))

	cache := t.TempDir()
	for pass := range 2 {
		res, err := RunCached(t.Context(), Available("muse"), cache)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Errors) != 0 || len(res.Turns) != 3 || res.CacheHits != pass {
			t.Fatalf("pass %d: %d calls, %d hits, errors %v", pass, len(res.Turns), res.CacheHits, res.Errors)
		}
		call, review, child := res.Turns[0], res.Turns[1], res.Turns[2]
		if call.Agent != "muse" || call.SessionID != "parent" || call.Subagent || call.Provider != "meta" || call.Project != "/project" || call.Timestamp.UnixMicro() != 1796896800000001 ||
			call.Usage != (model.Usage{Input: 70, CacheRead: 30, Output: 20, Reasoning: 8, ContextTokens: 100}) {
			t.Fatalf("model call: %+v", call)
		}
		if review.Model != "other" || review.Provider != "" || review.Usage != (model.Usage{Input: 35, CacheRead: 10, CacheWrite: 5, Output: 2, ContextTokens: 50}) {
			t.Fatalf("review: %+v", review)
		}
		if child.SessionID != "child" || !child.Subagent || child.Usage != (model.Usage{Input: 70, CacheRead: 30, CacheWrite: 5, Output: 20, Reasoning: 8, ContextTokens: 105}) {
			t.Fatalf("child: %+v", child)
		}
	}
}

func TestPiInstallationsAndSideChats(t *testing.T) {
	isolateProviderDiscovery(t)
	home, cache := homeDir(), t.TempDir()
	const header = `{"type":"session","version":3,"id":"s","timestamp":"2026-12-10T10:00:00Z","cwd":"/work/app"}`
	const reply = `{"type":"message","id":"a","timestamp":"2026-12-10T10:00:01Z","message":{"role":"assistant","provider":"anthropic","model":"claude-opus-4-8","usage":{"input":100,"output":20,"cacheRead":700,"cacheWrite":50,"cacheWrite1h":20,"reasoning":7,"totalTokens":870}}}`
	kimchi := filepath.Join(home, ".config", "kimchi", "harness", "sessions", "--work-app--")
	writeFile(t, filepath.Join(kimchi, "t_s.jsonl"), header, reply)
	writeFile(t, filepath.Join(kimchi, "side-chats", "s", "side.jsonl"),
		`{"type":"session","version":3,"id":"side","cwd":"/work/app","parentSession":"t_s.jsonl"}`,
		`{"type":"message","id":"b","timestamp":"2026-12-10T10:01:00Z","message":{"role":"assistant","model":"example","usage":{"input":7,"output":5}}}`)
	writeFile(t, filepath.Join(home, ".free-pi", "agent", "sessions", "--work-[app]--", "t_s.jsonl"), header, reply)
	writeFile(t, filepath.Join(home, ".pi", "agent", "sessions", "--work-app--", "t_s.jsonl"), header, reply)
	scanners := Available("pi", "free-pi", "kimchi")
	for pass := range 2 {
		res, err := RunCached(t.Context(), scanners, cache)
		if err != nil || len(res.Errors) > 0 || len(res.Turns) != 4 || res.CacheHits != pass*3 {
			t.Fatalf("pass %d: %+v %v", pass, res, err)
		}
		got := map[model.Agent]int64{}
		for _, u := range res.Turns {
			got[u.Agent] += u.Usage.Total()
			if u.Project != "/work/app" || u.SessionID != "side" && (u.Usage.CacheWrite1h != 20 || u.Usage.Reasoning != 7) {
				t.Fatalf("usage or project lost: %+v", u)
			}
		}
		if got["pi"] != 870 || got["free-pi"] != 870 || got["kimchi"] != 882 {
			t.Fatalf("want 870, 870 and 882 tokens, got %+v", got)
		}
	}
}

func TestSableCountsDisjointBucketsOncePerEvent(t *testing.T) {
	isolateProviderDiscovery(t)
	t.Setenv("SABLE_HOME", "~/state")
	p := filepath.Join(homeDir(), "state", "usage.jsonl")
	const row = `{"schema_version":1,"timestamp":"2026-12-10T10:00:00.123456+00:00","session_id":"session-x","model":"test-model",`
	// 225 with separate cache buckets, 140 with both subsets, 150 with extra reasoning
	const a = row + `"provider":"anthropic","event_id":"a","usage":{"input_tokens":100,"output_tokens":40,"total_tokens":225,"cache_read_tokens":60,"cache_write_tokens":25,"reasoning_tokens":0}}`
	writeFile(t, p, a, a,
		row+`"provider":"openai","event_id":"b","usage":{"input_tokens":100,"output_tokens":40,"total_tokens":140,"cache_read_tokens":60,"reasoning_tokens":10}}`,
		row+`"provider":"google-vertex","event_id":"c","usage":{"input_tokens":100,"output_tokens":40,"total_tokens":150,"cache_read_tokens":60,"reasoning_tokens":10}}`,
		row+`"provider":"groq","event_id":"d","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":8}}`,
		row+`"provider":"openai","event_id":"f","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"cache_read_tokens":6}}`,
		row+`"provider":"openai","event_id":"g","usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7,"reasoning_tokens":-1}}`,
		row+`"provider":"deterministic","event_id":"e","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}`)
	writeFile(t, filepath.Join(homeDir(), "state", "metadata.json"), a)
	scanners := Available("sable")
	t.Setenv("SABLE_HOME", "state")
	if len(Available("sable")) != 0 {
		t.Fatal("accepted a relative SABLE_HOME")
	}
	cache := t.TempDir()
	for pass := range 2 {
		res, err := RunCached(t.Context(), scanners, cache)
		if err != nil || len(res.Errors) > 0 || len(res.Turns) != 3 || res.Duplicates != 1 || res.CacheHits != pass {
			t.Fatalf("pass %d: %+v %v", pass, res, err)
		}
		got := sumUsage(res.Turns)
		if got.Total() != 515 || got.Input != 180 || got.Output != 130 || got.CacheRead != 180 || got.CacheWrite != 25 || got.Reasoning != 20 {
			t.Fatalf("disjoint usage: %+v", got)
		}
	}
}

func TestRavenCountsProviderCallsAndSkipsDelegatedCopies(t *testing.T) {
	isolateProviderDiscovery(t)
	t.Setenv("RAVEN_HOME", "~/work/raven")
	root := filepath.Join(homeDir(), "work", "raven", "telemetry")
	const row = `{"ts":"2026-12-10T12:33:21.000321+00:00","schema_version":2,"model":"claude-opus-4-8","root_session_key":"root","input_tokens":100,"cache_read_tokens":700,"cache_write_tokens":50,"reasoning_tokens":8,`
	const direct = row + `"session_key":"root","output_tokens":20,"finish_reason":"stop"}`
	const child = row + `"session_key":"root:subagent:a","output_tokens":40,"finish_reason":"tool_calls"}`
	const delegated = row + `"session_key":"root:subagent:b","output_tokens":40,"finish_reason":null}`
	path := filepath.Join(root, "usage-2026-12-10.jsonl")
	writeFile(t, path, direct, child, delegated,
		row+`"session_key":"root","_type":"tool_call","output_tokens":40}`,
		row+`"session_key":"root","output_tokens":null,"cost_usd":3}`,
		row+`"session_key":"root","output_tokens":-1}`)
	writeFile(t, filepath.Join(root, "usage-2026-12-10-copy.jsonl"), direct)
	writeFile(t, filepath.Join(homeDir(), ".raven", "telemetry", "usage-2026-12-10.jsonl"), direct)
	scanners := Available("raven")
	cache := t.TempDir()
	for pass, want := range []int64{1760, 1760, 2630} {
		if pass == 2 {
			writeFile(t, path, direct, child, delegated, direct)
		}
		res, err := RunCached(t.Context(), scanners, cache)
		if err != nil || len(res.Errors) > 0 || res.Duplicates != 0 || res.CacheHits != pass%2 {
			t.Fatalf("pass %d: %+v %v", pass, res, err)
		}
		var total int64
		var children int
		for _, r := range res.Turns {
			total += r.Usage.Total()
			if r.Model != "claude-opus-4-8" || r.Usage.Input != 100 || r.Usage.CacheRead != 700 || r.Usage.CacheWrite != 50 || r.Usage.Reasoning != 8 || r.SessionID != "root" {
				t.Fatalf("pass %d: %+v", pass, r)
			}
			if r.Subagent {
				children++
			}
		}
		if total != want || children != 1 {
			t.Fatalf("pass %d: %d tokens, %d children, want %d and one child", pass, total, children, want)
		}
	}
}

func TestSenpiFindsNewTaskBesideCachedSession(t *testing.T) {
	project, root, cache := t.TempDir(), t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "p", "parent.jsonl"),
		fmt.Sprintf(`{"type":"s\u0065ssion","cwd":%q}`, project),
		`{"type":"message","id":"a","timestamp":"2026-12-10T10:00:00Z","message":{"role":"a\u0073sistant","model":"m","usage":{"input":100,"output":10}}}`)
	scanners := []Scanner{&Senpi{roots: []string{root}}}
	run := func() *Result {
		t.Helper()
		r, err := RunCached(t.Context(), scanners, cache)
		if err != nil || len(r.Errors) > 0 {
			t.Fatalf("senpi scan: %+v %v", r, err)
		}
		return r
	}
	if r := run(); len(r.Turns) != 1 || r.Turns[0].Project != project || r.Turns[0].Subagent {
		t.Fatalf("parent: %+v", r)
	}
	writeFile(t, filepath.Join(project, ".omo", "senpi-task", "children", "b.jsonl"),
		`{"type":"message","id":"b","timestamp":"2026-12-10T10:01:00Z","message":{"role":"assistant","model":"m","usage":{"input":50,"output":2}}}`)
	for pass := range 2 {
		r := run()
		if len(r.Turns) != 2 || !r.Turns[1].Subagent || sumUsage(r.Turns).Total() != 162 || r.CacheHits != pass {
			t.Fatalf("parent and child, pass %d: %+v", pass, r)
		}
	}
}

func TestQoderKeepsOnlyMeasuredCalls(t *testing.T) {
	isolateProviderDiscovery(t)
	home := homeDir()
	root := filepath.Join(home, ".qoder", "projects", "project")
	writeFile(t, filepath.Join(root, "parent.jsonl"),
		`{"type":"assistant","uuid":"a1","sessionId":"parent","timestamp":"2026-12-10T10:00:00Z","cwd":"/proj","message":{"id":"m1","role":"assistant","model":"qwen3.8-max","usage":{"input_tokens":1200,"output_tokens":40,"cache_read_input_tokens":800,"cache_creation_input_tokens":100,"request_id":"r"}}}`,
		`{"type":"assistant","uuid":"a2","sessionId":"parent","timestamp":"2026-12-10T10:00:01Z","cwd":"/proj","message":{"id":"m1","role":"assistant","model":"qwen3.8-max","usage":{"input_tokens":1200,"output_tokens":350,"cache_read_input_tokens":800,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":50,"ephemeral_5m_input_tokens":50},"request_id":"r"}}}`,
		`{"type":"assistant","uuid":"a3","sessionId":"parent","timestamp":"2026-12-10T10:00:02Z","message":{"id":"m2","role":"assistant","model":"auto","usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"credits":3,"context_usage_ratio":0.8}}}`,
		`{"type":"assistant","uuid":"a4","sessionId":"parent","timestamp":"2026-12-10T10:00:03Z","message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"no counters"}]}}`)
	writeFile(t, filepath.Join(root, "parent", "subagents", "agent-b.jsonl"),
		`{"type":"assistant","sessionId":"parent","agentId":"b","timestamp":"2026-12-10T10:01:00Z","message":{"id":"m4","role":"assistant","model":"auto","usage":{"input_tokens":90,"output_tokens":20}}}`)
	writeFile(t, filepath.Join(home, ".qoder-cn", "projects", "p", "cn.jsonl"),
		`{"type":"assistant","sessionId":"cn","timestamp":"2026-12-10T10:02:00Z","message":{"id":"m5","role":"assistant","model":"m","usage":{"input_tokens":100,"output_tokens":30,"cache_read_input_tokens":50,"cache_creation_input_tokens":7}}}`)
	cache := t.TempDir()
	for pass := range 2 {
		res, err := RunCached(t.Context(), Available("qoder"), cache)
		if err != nil || len(res.Errors) > 0 || len(res.Turns) != 3 || res.CacheHits != pass || sumUsage(res.Turns).Total() != 2747 {
			t.Fatalf("Qoder pass %d: %+v %v", pass, res, err)
		}
		parent, child, cn := res.Turns[0], res.Turns[1], res.Turns[2]
		if parent.Agent != "qoder" || parent.Project != "/proj" || parent.Subagent || parent.Usage != (model.Usage{Input: 1200, Output: 350, CacheRead: 800, CacheWrite: 100, CacheWrite1h: 50, ContextTokens: 2100}) {
			t.Fatalf("parent: %+v", parent)
		}
		if !child.Subagent || child.UnpricedReason == "" || child.Model != "auto" || child.Usage.Total() != 110 {
			t.Fatalf("child: %+v", child)
		}
		if cn.SessionID != "cn" || cn.Usage.PromptTokens() != 157 || cn.Usage.Output != 30 {
			t.Fatalf("Qoder CN: %+v", cn)
		}
	}
}
