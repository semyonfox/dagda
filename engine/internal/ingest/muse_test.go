package ingest

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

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
		if len(res.Errors) != 0 || len(res.Turns) != 4 || res.CacheHits != pass {
			t.Fatalf("pass %d: %d calls, %d hits, errors %v", pass, len(res.Turns), res.CacheHits, res.Errors)
		}
		call, review, written, child := res.Turns[0], res.Turns[1], res.Turns[2], res.Turns[3]
		if written.Usage != (model.Usage{Input: 65, CacheRead: 30, CacheWrite: 5, Output: 20, Reasoning: 8, ContextTokens: 100}) {
			t.Fatalf("writes without a total: %+v", written)
		}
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

func TestMuseCopiedEnvelopeAndNestedReview(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "2026", "12", "10", "parent")
	child := filepath.Join(parent, "subagent", "child")
	record := func(id, session, source, kind string, version int) string {
		return fmt.Sprintf(`{"schema_version":1,"id":%q,"stream":{"kind":"session","id":%q},"recorded_at":1796896800000000,"record_type":"event","payload_type":"runtime.session","payload_schema_version":%d,"payload":{"source_run_record_id":%q,"event":{"kind":%q,"model":{"model_id":"m"},"usage":{"input_tokens":100,"output_tokens":20}}}}`, id, session, version, source, kind)
	}
	writeFile(t, filepath.Join(parent, "session.jsonl"), record("first", "parent", "one", "model_completed", 1))
	writeFile(t, filepath.Join(child, "session.jsonl"), record("copy", "child", "one", "model_completed", 1))
	writeFile(t, filepath.Join(child, "subagent", "review", "session.jsonl"), record("review", "review", "two", "automated_review_completed", 3))
	res, err := Run(t.Context(), []Scanner{&Muse{root: root}})
	if err != nil || len(res.Turns) != 2 || sumUsage(res.Turns).Total() != 240 {
		t.Fatalf("calls: %+v, %v", res, err)
	}
}
