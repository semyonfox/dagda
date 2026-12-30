package ingest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestRunCachedIgnoresSQLiteSHMButBypassesNestedSymlink(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	db := filepath.Join(root, "history.db")
	writeFile(t, db, "db")
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	if _, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil {
		t.Fatal(err)
	}
	writeFile(t, db+"-shm", "reader bookkeeping")
	if result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil || result.CacheHits != 1 {
		t.Fatalf("SHM result=%+v err=%v", result, err)
	}

	target := filepath.Join(t.TempDir(), "target.jsonl")
	writeFile(t, target, "target")
	link := filepath.Join(root, "nested.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	for range 2 {
		result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil || result.CacheHits != 0 || result.CacheMisses != 1 {
			t.Fatalf("nested symlink result=%+v err=%v", result, err)
		}
	}
}

func TestRunCachedNestedSymlinkKeepsFileCache(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	chats := filepath.Join(root, "tmp", "app", "chats")
	if err := os.MkdirAll(chats, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "history.jsonl")
	header := `{"sessionId":"s1"}`
	reply := `{"id":"a","type":"gemini","model":"m","tokens":{"output":4}}`
	writeFile(t, target, header, reply)
	if err := os.Symlink(target, filepath.Join(chats, "session-1.jsonl")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	check := func(output int64, hits int) {
		t.Helper()
		result, err := RunCached(context.Background(), []Scanner{newGeminiAt(root)}, cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		result.Wait()
		if result.CacheHits != hits || len(result.Turns) != 1 || result.Turns[0].Usage.Output != output {
			t.Fatalf("want output %d, hits %d, got %+v", output, hits, result)
		}
	}
	check(4, 0)
	check(4, 1)
	writeFile(t, target, header, reply, `{"id":"a","type":"gemini","model":"m","tokens":{"output":12}}`)
	check(12, 0)
	check(12, 1)
}

func TestRunCachedRootSymlinkTracksResolvedTarget(t *testing.T) {
	target, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(target, "source"), "one")
	parent := t.TempDir()
	link := filepath.Join(parent, "linked-root")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	scanner := &cacheTestScanner{agent: "cache-test", inputs: []string{link}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	if _, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil {
		t.Fatal(err)
	}
	if result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil || result.CacheHits != 1 {
		t.Fatalf("warm result=%+v err=%v", result, err)
	}
	writeFile(t, filepath.Join(target, "source"), "changed-size")
	if result, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir); err != nil || result.CacheMisses != 1 {
		t.Fatalf("retarget result=%+v err=%v", result, err)
	}
}

func BenchmarkRunCachedWarm(b *testing.B) {
	root, cacheDir := b.TempDir(), b.TempDir()
	if err := os.WriteFile(filepath.Join(root, "source"), []byte("one"), 0o600); err != nil {
		b.Fatal(err)
	}
	scanner := &cacheTestScanner{agent: "cache-bench", inputs: []string{root}, turns: []model.Turn{cacheTestTurn("one", 1)}}
	_, _ = RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	b.ResetTimer()
	for range b.N {
		_, _ = RunCached(context.Background(), []Scanner{scanner}, cacheDir)
	}
}

func TestWriteScanCacheReplacesVersionOneJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "providers", "claude-abc.gob")
	legacy := filepath.Join(dir, "providers", "claude-abc.json")
	writeFile(t, legacy, `{"version":1}`)
	turns := []model.Turn{{Key: "k", Agent: model.AgentClaude, Usage: model.Usage{Input: 3, Output: 4}}}
	batch := scanBatch{logs: [][]model.Record{recordsOf(turns)}}
	if err := batch.writeScanCache(path, "ns", "fp"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("version 1 cache was left behind: %v", err)
	}
	got, ok := loadScanCache(path, "ns", "fp")
	if !ok || len(got) != 1 || got[0].Usage.Total() != 7 {
		t.Fatalf("round trip: %v %+v", ok, got)
	}
	if _, ok := loadScanCache(path, "ns", "other"); ok {
		t.Fatal("a different fingerprint must miss")
	}
}

// Sets every Turn field, so a field added to Turn but not to the cache codec
// comes back zero and fails here instead of silently dropping from reports.
func TestCacheCodecRoundTripsEveryTurnField(t *testing.T) {
	var turn model.Turn
	n := 0
	fill(t, reflect.ValueOf(&turn).Elem(), &n)
	shared := turn
	shared.Key = "second"
	plain := shared
	plain.Credits = nil
	switched := plain
	switched.Model, switched.CommandDir = "other", "/other"
	switched.Usage, switched.Copies = model.Usage{Input: 4}, 0
	regular := switched
	regular.Subagent, regular.Aggregate, regular.ReplayHeuristic = false, false, false
	want := []model.Turn{turn, shared, plain, switched, regular, {}, turn}
	record := scanCacheRecord{Version: scanCacheVersion, Namespace: "ns", Fingerprint: "fp", Turns: recordsOf(want)}
	raw, _, err := encodeCacheRecord(record.Namespace, record.Fingerprint, record.Turns[:1], record.Turns[1:])
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeCacheRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(turnValues(got.Turns), want) || got.Namespace != "ns" || got.Fingerprint != "fp" || got.Version != scanCacheVersion {
		t.Fatalf("round trip changed the record:\n got %+v\nwant %+v", got, record)
	}
	for n := range raw {
		if _, err := decodeCacheRecord(raw[:n]); err == nil {
			t.Fatalf("accepted a record cut to %d of %d bytes", n, len(raw))
		}
	}
}

// fill gives every field a distinct value, so two fields swapped in the codec
// also fail the comparison
func fill(t *testing.T, v reflect.Value, n *int) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 11, 28, 17, 0, 0, 123, time.FixedZone("", 3600))))
			return
		}
		for i := range v.NumField() {
			fill(t, v.Field(i), n)
		}
		return
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := range v.Len() {
			fill(t, v.Index(i), n)
		}
		return
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), n)
		return
	}
	*n++
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("value-%d", *n))
	case reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Float64:
		v.SetFloat(float64(*n) + 0.5)
	default:
		t.Fatalf("fill does not handle %s; extend it and the cache codec", v.Type())
	}
}

type panicTestScanner struct {
	root  string
	calls int
}

func (s *panicTestScanner) Agent() model.Agent    { return "cache-test" }
func (s *panicTestScanner) Roots() []string       { return []string{s.root} }
func (s *panicTestScanner) cacheInputs() []string { return []string{s.root} }
func (s *panicTestScanner) Scan(ctx context.Context, emit func(model.Turn)) error {
	s.calls++
	paths := []string{filepath.Join(s.root, "bad"), filepath.Join(s.root, "good")}
	return mapFiles(ctx, paths, func(path string) []model.Turn {
		if filepath.Base(path) == "bad" {
			panic("boom")
		}
		return []model.Turn{cacheTestTurn("good", 5)}
	}, emit)
}

// a parser panic loses only its own file, is reported, and keeps the
// incomplete result out of the cache
func TestParserPanicIsReportedAndNotCached(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(root, "bad"), "x")
	writeFile(t, filepath.Join(root, "good"), "y")
	scanner := &panicTestScanner{root: root}
	for run := range 2 {
		res, err := RunCached(context.Background(), []Scanner{scanner}, cacheDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Turns) != 1 || res.Turns[0].Usage.Output != 5 {
			t.Fatalf("run %d turns = %+v, want only the good file's", run, res.Turns)
		}
		if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), filepath.Join(root, "bad")+": parser panicked: boom") {
			t.Fatalf("run %d errors = %v", run, res.Errors)
		}
	}
	if scanner.calls != 2 {
		t.Fatalf("scanned %d times, want 2: the incomplete result must not be cached", scanner.calls)
	}
}

// Each reply is 1,500 tokens. The window starts on 10 December.
func TestRunSavingLeavesOutLogsOlderThanTheWindow(t *testing.T) {
	root, cacheDir := t.TempDir(), t.TempDir()
	reply := func(n, day, request string) string {
		return claudeLine("msg_"+n, "req_"+request, "claude-opus-4-6", day+"T10:00:00Z", 1000, 500, 0, 0)
	}
	write := func(name, lastWritten string, lines ...string) {
		t.Helper()
		path := filepath.Join(root, "p", name)
		writeFile(t, path, lines...)
		at, err := time.Parse(time.DateOnly, lastWritten)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("old.jsonl", "2026-11-01", reply("a", "2026-11-01", "a"))
	write("new.jsonl", "2026-12-12", reply("b", "2026-12-12", "b"))
	// a question asked today copies the reply it's about, under a new request
	write("main.jsonl", "2026-11-02", reply("c", "2026-11-02", "c"))
	write("main/subagents/agent-aside_question-1.jsonl", "2026-12-12", reply("c", "2026-12-12", "d"), reply("e", "2026-12-12", "e"))
	// the date came from an archive
	write("restored.jsonl", "1980-01-01", reply("f", "2026-12-12", "f"))

	since := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	hits := 0
	keys := func(since time.Time, more ...Scanner) string {
		t.Helper()
		res, err := RunSaving(context.Background(), append(more, &Claude{roots: []string{root}}), cacheDir, "", since)
		if err != nil || len(res.Errors) > 0 {
			t.Fatal(err, res.Errors)
		}
		res.Wait()
		hits = res.CacheHits
		var got []string
		for _, turn := range res.Turns {
			if turn.Agent == model.AgentClaude {
				_, request, _ := strings.Cut(turn.Key, "|req_")
				got = append(got, request)
			}
		}
		slices.Sort(got)
		return strings.Join(got, "")
	}
	for range 2 {
		if got := keys(since); got != "bcef" {
			t.Fatalf("window read %q, want bcef", got)
		}
		if got := keys(time.Time{}); got != "abcef" {
			t.Fatalf("all history read %q, want abcef", got)
		}
	}
	if hits != 1 {
		t.Fatal("a windowed run lost the cache of the logs it left out")
	}
	linked := cacheTestTurn("linked", 1)
	linked.Timestamp, linked.RuntimeAgent, linked.RuntimeSessionID = since, model.AgentClaude, "elsewhere"
	if got := keys(since, &cacheTestScanner{agent: "cache-test", turns: []model.Turn{linked}}); got != "abcef" {
		t.Fatalf("a call linked to an unread session read %q, want all history", got)
	}
}

// a release can name a call differently or stop counting one
func TestHistoryFollowsANewReader(t *testing.T) {
	root, cache, state := t.TempDir(), t.TempDir(), t.TempDir()
	line := func(session, request string, second, input int) string {
		return fmt.Sprintf(`{"type":"assistant","sessionId":%q,"requestId":%q,"timestamp":"2026-09-01T00:00:%02dZ","message":{"id":%q,"model":"claude-opus-5","usage":{"input_tokens":%d}}}`, session, request, second, request, input)
	}
	var since time.Time
	total := func() int64 {
		t.Helper()
		res, err := RunSaving(t.Context(), []Scanner{&Claude{roots: []string{root}}}, cache, state, since)
		if err != nil || len(res.Errors)+len(res.Wait()) > 0 {
			t.Fatal(err, res.Errors)
		}
		return sumUsage(res.Turns).Total()
	}
	kept, moved, gone := filepath.Join(root, "p", "a.jsonl"), filepath.Join(root, "p", "b.jsonl"), filepath.Join(root, "p", "c.jsonl")
	writeFile(t, kept, line("a", "a1", 1, 100), line("a", "a2", 2, 7))
	writeFile(t, moved, line("b", "b1", 3, 20))
	writeFile(t, gone, line("c", "c1", 4, 3))
	if got := total(); got != 130 {
		t.Fatalf("%d tokens, want 130", got)
	}

	before := parserVersion
	t.Cleanup(func() { parserVersion = before })
	parserVersion = func() string { return "next release" }
	// the new names stand in for a changed key format, and a2 is left out
	writeFile(t, kept, line("a", "a1-new", 1, 100))
	for _, path := range []string{moved, gone} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(root, "p", "d.jsonl"), line("b", "b1-new", 3, 20))
	// a report by date must not pass over the calls it has to match
	since = time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	total()
	since = time.Time{}
	for range 2 {
		if got := total(); got != 123 {
			t.Fatalf("%d tokens, want 100 and 20 once each and 3 from the deleted log", got)
		}
	}
}

// a copy can be dated inside the window while its original is not
func TestHistoryWindowKeepsTheDatesOfCopies(t *testing.T) {
	root, cache, state := t.TempDir(), t.TempDir(), t.TempDir()
	line := func(session, request, id, date, extra string, input int) string {
		return fmt.Sprintf(`{"type":"assistant","sessionId":%q,"requestId":%q,"timestamp":%q,"message":{"id":%q,"model":"claude-opus-5","usage":{"input_tokens":%d}}%s}`, session, request, date, id, input, extra)
	}
	since := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	total := func() (n int64) {
		t.Helper()
		res, err := RunSaving(t.Context(), []Scanner{&Claude{roots: []string{root}}}, cache, state, since)
		if err != nil || len(res.Errors)+len(res.Wait()) > 0 {
			t.Fatal(err, res.Errors)
		}
		for _, turn := range res.Turns {
			if !turn.Timestamp.Before(since) {
				n += turn.Usage.Total()
			}
		}
		return n
	}
	old, late := "2026-12-01T00:00:00Z", "2026-12-12T00:00:00Z"
	parent, forked := filepath.Join(root, "p", "s1.jsonl"), filepath.Join(root, "p", "s2.jsonl")
	fork := filepath.Join(root, "p", "f.jsonl")
	writeFile(t, parent, line("s1", "r1", "m1", old, "", 1000))
	writeFile(t, forked, line("s2", "r2", "m2", old, "", 500))
	writeFile(t, filepath.Join(root, "p", "s1", "subagents", "agent-aside_question-1.jsonl"), line("s1", "side", "m1", late, "", 1000), line("s1", "r3", "m3", late, "", 30))
	writeFile(t, fork, line("f", "r2", "m2", late, `,"forkedFrom":{"sessionId":"s2"}`, 500), line("f", "r4", "m4", late, "", 7))
	// a fork of the fork can lose the request id, and an old resume can outlive its parent
	writeFile(t, filepath.Join(root, "p", "g.jsonl"), line("g", "", "m2", late, `,"forkedFrom":{"sessionId":"f"}`, 500))
	resumed := filepath.Join(root, "p", "r.jsonl")
	writeFile(t, resumed, line("r", "r1", "m1", old, "", 1000))
	plain := filepath.Join(root, "p", "k.jsonl")
	writeFile(t, plain, line("k", "r6", "m6", old, "", 200))
	for _, path := range []string{parent, forked, resumed, plain} {
		if err := os.Chtimes(path, since.AddDate(0, 0, -9), since.AddDate(0, 0, -9)); err != nil {
			t.Fatal(err)
		}
	}
	window := since
	since = time.Time{}
	total()
	since = window
	for _, gone := range []string{"", parent, fork, forked, plain} {
		if gone != "" {
			if err := os.Remove(gone); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if got := total(); got != 37 {
				t.Fatalf("without %q: %d tokens since 10 December, want 30 and 7", filepath.Base(gone), got)
			}
		}
	}
	// a gateway's id means nothing in another session, even without a request id
	added, own := filepath.Join(root, "p", "h.jsonl"), line("h", "r5", "m5", late, "", 3)
	writeFile(t, added, own, line("h", "", "m6", late, "", 200))
	if got := total(); got != 240 {
		t.Fatalf("%d tokens with another session's m6, want 240", got)
	}

	// a known log can still gain a call from before the window
	root, state, since = t.TempDir(), t.TempDir(), time.Time{}
	plain, added = filepath.Join(root, "p", "k.jsonl"), filepath.Join(root, "p", "h.jsonl")
	writeFile(t, plain, line("k", "r7", "m7", old, "", 100))
	writeFile(t, added, own)
	total()
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	writeFile(t, added, own, line("k", "", "m7", old, "", 100))
	since = window
	total()
	since = time.Time{}
	if got := total(); got != 103 {
		t.Fatalf("%d tokens in all, want 3 and one 100", got)
	}
}
