package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

type cacheTestScanner struct {
	agent  model.Agent
	inputs []string
	turns  []model.Turn
	calls  int
	err    error
	mutate func()
}

func (s *cacheTestScanner) Agent() model.Agent    { return s.agent }
func (s *cacheTestScanner) Roots() []string       { return append([]string(nil), s.inputs...) }
func (s *cacheTestScanner) cacheInputs() []string { return append([]string(nil), s.inputs...) }
func (s *cacheTestScanner) Scan(_ context.Context, emit func(model.Turn)) error {
	s.calls++
	for _, turn := range s.turns {
		emit(turn)
	}
	if s.mutate != nil {
		s.mutate()
	}
	return s.err
}

func cacheTestTurn(key string, output int64) model.Turn {
	return model.Turn{Key: key, SessionID: key, Agent: model.Agent("cache-test"), Timestamp: time.Unix(1_700_000_000, 0).UTC(), Model: "test-model", Project: "/work", Usage: model.Usage{Output: output}}
}

func TestRunCachedWarmHitAvoidsScanner(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "session.jsonl"), `{"usage":1}`)
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}

	cold, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if scanner.calls != 1 || cold.CacheMisses != 1 || cold.CacheHits != 0 || warm.CacheHits != 1 || warm.CacheMisses != 0 {
		t.Fatalf("calls=%d cold=%+v warm=%+v", scanner.calls, cold, warm)
	}
	if !reflect.DeepEqual(cold.Turns, warm.Turns) {
		t.Fatalf("cold turns = %+v, warm turns = %+v", cold.Turns, warm.Turns)
	}
	entries, err := filepath.Glob(filepath.Join(cacheDir, "providers", "*.gob"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("cache entries = %v, err = %v", entries, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Dir(entries[0])); err != nil {
			t.Fatal(err)
		} else if info.Mode().Perm() != 0o700 {
			t.Fatalf("cache dir mode = %v", info.Mode().Perm())
		}
		if info, err := os.Stat(entries[0]); err != nil {
			t.Fatal(err)
		} else if info.Mode().Perm() != 0o600 {
			t.Fatalf("cache file mode = %v", info.Mode().Perm())
		}
	}
}

func TestRunCachedInvalidatesAppendAddDeleteAndWAL(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "history.db")
	writeFile(t, path, "db")
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{path}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	run := func() *Result {
		result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	run()
	if got := run().CacheHits; got != 1 {
		t.Fatalf("initial warm hits = %d", got)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("append")
	_ = f.Close()
	if got := run().CacheMisses; got != 1 {
		t.Fatalf("append misses = %d", got)
	}
	writeFile(t, path+"-wal", "committed-wal")
	if got := run().CacheMisses; got != 1 {
		t.Fatalf("WAL misses = %d", got)
	}
	if err := os.Remove(path + "-wal"); err != nil {
		t.Fatal(err)
	}
	if got := run().CacheMisses; got != 1 {
		t.Fatalf("WAL deletion misses = %d", got)
	}
	if scanner.calls != 4 {
		t.Fatalf("scanner calls = %d, want four cold parses", scanner.calls)
	}
}

func TestRunCachedTracksSQLiteWALAtCustomPath(t *testing.T) {
	path, cache := filepath.Join(t.TempDir(), "history"), t.TempDir()
	db := openKiloFixture(t, path, true, false)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	sources := []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}}
	for _, step := range []struct {
		id   string
		want int64
	}{{"one", 3}, {"two", 6}} {
		insertKiloCurrent(t, db, step.id, "ses_main", "assistant", 1788256800000, `{"model":{"id":"m"},"tokens":{"output":3}}`)
		for _, s := range sources {
			result, err := RunCached(t.Context(), []Scanner{s}, cache)
			if err != nil {
				t.Fatal(err)
			}
			if got := totalOut(result.Turns); got != step.want || len(result.Errors) > 0 {
				t.Errorf("%s after %s: output %d, want %d, errors %v", s.Agent(), step.id, got, step.want, result.Errors)
			}
		}
	}
}

func TestRunCachedDirectoryMembershipInvalidates(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "a.jsonl"), "a")
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	run := func() *Result {
		result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	run()
	writeFile(t, filepath.Join(root, "b.jsonl"), "b")
	if run().CacheMisses != 1 {
		t.Fatal("added source did not invalidate cache")
	}
	if err := os.Remove(filepath.Join(root, "b.jsonl")); err != nil {
		t.Fatal(err)
	}
	if run().CacheMisses != 1 {
		t.Fatal("deleted source did not invalidate cache")
	}
}

func TestRunCachedCorruptEntryFallsBackFresh(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "source"), "one")
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	if _, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil {
		t.Fatal(err)
	}
	entries, _ := filepath.Glob(filepath.Join(cacheDir, "providers", "*.gob"))
	if len(entries) != 1 {
		t.Fatalf("entries = %v", entries)
	}
	if err := os.WriteFile(entries[0], []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if scanner.calls != 2 || result.CacheMisses != 1 || len(result.Turns) != 1 {
		t.Fatalf("calls=%d result=%+v", scanner.calls, result)
	}
}

func TestRunCachedSourceMutationDuringScanIsNotSaved(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "source")
	writeFile(t, path, "one")
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	scanner.mutate = func() {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err == nil {
			_, _ = f.WriteString("x")
			_ = f.Close()
		}
	}
	if _, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil {
		t.Fatal(err)
	}
	scanner.mutate = nil
	if result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil || result.CacheMisses != 1 {
		t.Fatalf("second scan result=%+v err=%v", result, err)
	}
	if result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil || result.CacheHits != 1 {
		t.Fatalf("third scan result=%+v err=%v", result, err)
	}
	if scanner.calls != 2 {
		t.Fatalf("scanner calls = %d", scanner.calls)
	}
}

func TestRunCachedRerunsDedupAndRuntimeOverlap(t *testing.T) {
	cacheDir := t.TempDir()
	nativeRoot, wrapperRoot := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(nativeRoot, "source"), "native")
	writeFile(t, filepath.Join(wrapperRoot, "source"), "wrapper")
	native := cacheTestTurn("shared", 5)
	native.Agent, native.SessionID = model.AgentCodex, "thread"
	duplicate := native
	wrapper := cacheTestTurn("wrapper", 7)
	wrapper.Agent, wrapper.RuntimeAgent, wrapper.RuntimeSessionID = model.Agent("hermes"), model.AgentCodex, "thread"
	a := &cacheTestScanner{agent: model.AgentCodex, inputs: []string{nativeRoot}, turns: []model.Turn{native, duplicate}}
	b := &cacheTestScanner{agent: model.Agent("hermes"), inputs: []string{wrapperRoot}, turns: []model.Turn{wrapper}}

	cold, err := RunCached(context.Background(), []Scanner{a, b}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := RunCached(context.Background(), []Scanner{a, b}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if cold.Duplicates != 1 || warm.Duplicates != 1 || warm.CacheHits != 2 || !reflect.DeepEqual(cold.Turns, warm.Turns) {
		t.Fatalf("cold=%+v warm=%+v", cold, warm)
	}
	if len(warm.Turns) != 2 || !strings.Contains(warm.Turns[1].ExcludedReason, "overlaps") {
		t.Fatalf("overlap not recomputed: %+v", warm.Turns)
	}
	wrapperOnly, err := RunCached(context.Background(), []Scanner{b}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(wrapperOnly.Turns) != 1 || wrapperOnly.Turns[0].ExcludedReason != "" || wrapperOnly.Turns[0].Usage.Output != 7 {
		t.Fatalf("cached runtime marker leaked into wrapper-only scan: %+v", wrapperOnly.Turns)
	}
}

func TestRunCachedSanitizesEndpointWithoutChangingBillingLabel(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "source"), "one")
	turn := cacheTestTurn("one", 1)
	turn.Endpoint = "https://chatgpt.com/backend-api/codex?account=private"
	scanner := &cacheTestScanner{agent: model.AgentCodex, inputs: []string{root}, turns: []model.Turn{turn}}
	cold, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	warm, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if cold.Turns[0].Endpoint != "https://chatgpt.com" || !reflect.DeepEqual(cold.Turns, warm.Turns) || warm.CacheHits != 1 {
		t.Fatalf("cold=%+v warm=%+v", cold, warm)
	}
	if cost.Of(cold.Turns[0].Turn(), &pricing.Table{}).Billing != cost.BillingSubscription ||
		cost.Of(turn, &pricing.Table{}).Billing != cost.BillingSubscription {
		t.Fatal("endpoint sanitization changed billing classification")
	}
}

func TestRunCachedUnsafeEndpointBypassesPersistence(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "source"), "one")
	turn := cacheTestTurn("one", 1)
	turn.Endpoint = "https://user:secret@example.com/private"
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{turn}}
	for range 2 {
		result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil || len(result.Errors) != 0 || result.CacheHits != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
	if scanner.calls != 2 {
		t.Fatalf("scanner calls = %d", scanner.calls)
	}
}

func TestRunCachedScannerErrorBypassesPersistenceAndPreservesWarning(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "source"), "one")
	scanner := &cacheTestScanner{
		agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}, err: errors.New("source warning"),
	}
	for range 2 {
		result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil || len(result.Errors) != 1 || result.Errors[0].Error() != "source warning" || result.CacheHits != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
	if scanner.calls != 2 {
		t.Fatalf("scanner calls = %d", scanner.calls)
	}
}

func TestCacheNoticesAReplacementWithTheSameSizeAndDate(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires a file number in the log stamp")
	}
	root, cache := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "p", "history.jsonl")
	at := time.Unix(1791500000, 0)
	for _, output := range []int64{12, 34} {
		writeFile(t, path+".new", claudeLine("a", "r", "claude-opus-4-6", "2026-10-09T12:00:00Z", 100, output, 0, 0))
		if err := os.Chtimes(path+".new", at, at); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
		res, err := RunCached(context.Background(), []Scanner{&Claude{roots: []string{root}}}, cache)
		if err != nil || len(res.Turns) != 1 {
			t.Fatalf("result %v error %v", res, err)
		}
		if got := res.Turns[0].Usage.Output; got != output {
			t.Fatalf("got %d after replacing the log, want %d", got, output)
		}
	}
}

func TestClaudeRechecksThePrefixOfAGrowingLog(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	f, err := os.Create(filepath.Join(root, "live.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	write := func(s string) {
		t.Helper()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	call := func(id string, output int64) string {
		return claudeLine(id, "r"+id, "model", "2026-09-01T10:00:00Z", 1, output, 0, 0) + "\n"
	}
	check := func(output int64, dir string) {
		t.Helper()
		res, err := RunCached(context.Background(), []Scanner{&Claude{roots: []string{root}}}, cache)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Errors) != 0 || len(res.Turns) == 0 {
			t.Fatalf("got %d calls and errors %v", len(res.Turns), res.Errors)
		}
		got, first := totalOut(res.Turns), res.Turns[0].CommandDir
		if got != output || first != dir {
			t.Fatalf("got %d output and first directory %q, want %d and %q", got, first, output, dir)
		}
	}

	write(call("a", 2))
	// cross the threshold for reusing a complete transcript prefix
	line := `{"type":"user","text":"` + strings.Repeat("x", 64<<10) + `"}` + "\n"
	for range 128 {
		write(line)
	}
	check(2, "")
	write(call("b", 3))
	check(5, "")
	// a later tool block can supply a directory for the original call
	write(strings.Replace(call("a", 2), `"usage":`, `"content":[{"type":"tool_use","name":"Bash","input":{"command":"cd /work/site && make"}}],"usage":`, 1))
	check(5, "/work/site")
	if _, err := f.WriteAt([]byte(call("a", 7)), 0); err != nil {
		t.Fatal(err)
	}
	next := call("c", 4)
	write(next[:40])
	check(10, "/work/site")
	write(next[40:])
	check(14, "/work/site")
	check(14, "/work/site")
}

func TestCodexReconcilesAChangingRolloutAcrossCachedReads(t *testing.T) {
	root, cache := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "sessions", "rollout-long.jsonl")
	writeFile(t, path, codexMeta("s", "", "user", "gpt-5.4"), codexContextWithID("one", "gpt-5.4"))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	write := func(line string) {
		t.Helper()
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	const ts = "2026-09-01T10:00:00Z"
	line := `{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 64<<10) + `"}}`
	for range 128 {
		write(line)
	}
	check := func(want int64) {
		t.Helper()
		res, err := RunCached(t.Context(), []Scanner{newCodexAt(root)}, cache)
		if err != nil {
			t.Fatal(err)
		}
		if got := totalOut(res.Turns); len(res.Errors) > 0 || got != want {
			t.Fatalf("got %d output tokens, want %d, warnings %v", got, want, res.Errors)
		}
	}

	write(codexTokens(ts, 1, 0, 2))
	check(2)
	write(codexTokens(ts, 1, 0, 3))
	check(5)
	write(codexTokens(ts, 1, 0, 3))
	write(codexTokens(ts, 1, 0, 4))
	check(9)

	// the first per-response record replaces all earlier snapshots
	// of this turn. Its coverage extends to subsequent snapshots too.
	write(structuredLine("s", "one", "r1", ts, codexUsage{Output: 11}))
	check(11)
	write(codexTokens(ts, 1, 0, 8))
	check(11)
	write(structuredLine("s", "other", "r2", ts, codexUsage{Output: 50}))
	write(structuredLine("s", "one", "r3", ts, codexUsage{Output: 5}))
	check(16)
	write(codexContextWithID("two", "gpt-5.4"))
	write(codexTokens(ts, 1, 0, 11))
	check(27)
	write(structuredLine("s", "two", "r4", ts, codexUsage{Output: 7}))
	check(23)
}

func TestLogCacheKeepsLatestRecordAndSurvivesTornWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs.gob")
	put := func(log string, output int64) {
		t.Helper()
		c := openLogCache(path, "ns")
		for name := range c.records {
			if name != log {
				c.load(name, "p", "s", nil)
			}
		}
		c.store(cachedLog{path: log, parser: "p", stamp: "s"}, model.AppendRecord(nil, cacheTestTurn(log, output)))
		if err := c.save(); err != nil {
			t.Fatal(err)
		}
	}
	want := func(namespace, log string, output int64) {
		t.Helper()
		turns, _, ok := openLogCache(path, namespace).load(log, "p", "s", nil)
		if ok != (output > 0) || ok && (len(turns) != 1 || turns[0].Usage.Output != output) {
			t.Fatalf("%s: got %v %+v, want output %d", log, ok, turns, output)
		}
	}
	put("a", 1)
	put("b", 2)
	put("a", 3)
	want("ns", "a", 3)
	want("ns", "b", 2)
	want("other", "a", 0)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// cut into the last record: the older copy of a is all that's left
	if err := os.WriteFile(path, raw[:len(raw)-3], 0o600); err != nil {
		t.Fatal(err)
	}
	want("ns", "b", 2)
	put("c", 4)
	want("ns", "b", 2)
	want("ns", "c", 4)

	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 1
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	want("ns", "c", 0)
}
