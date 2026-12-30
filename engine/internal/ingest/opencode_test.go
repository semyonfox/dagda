package ingest

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestOpenCodeModernRowsMaskFrozenLegacyAndKeepOldHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, true, true)
	insertKiloCurrent(t, db, "new", "ses_child", "assistant", 1788256800000, `{"model":{"id":"m","providerID":"openai"},"tokens":{"input":100,"output":20,"cache":{"read":700,"write":50}}}`)
	insertKiloLegacy(t, db, "new", "ses_child", 1788256800000, `{"role":"assistant","modelID":"old","tokens":{"input":999,"output":999}}`)
	insertKiloLegacy(t, db, "old", "ses_main", 1788256800000, `{"role":"assist\u0061nt","modelID":"old","to\u006bens":{"input":10,"output":5}}`)
	turns := scan(t, &OpenCode{dbPath: path})
	if len(turns) != 2 {
		t.Fatal(turns)
	}
	var input, output int64
	var children int
	for _, turn := range turns {
		input += turn.Usage.Input
		output += turn.Usage.Output
		if turn.Subagent {
			children++
		}
		if string(turn.Agent) != "opencode" {
			t.Fatal(turn)
		}
	}
	if input != 110 || output != 25 || children != 1 {
		t.Fatalf("modern/legacy reconciliation failed: %d %d %d", input, output, children)
	}
	if _, err := db.Exec(`ALTER TABLE session RENAME TO session_v2; DROP TABLE message`); err != nil {
		t.Fatal(err)
	}
	turns = scan(t, &OpenCode{dbPath: path})
	if len(turns) != 1 || turns[0].Project != "/work/child" {
		t.Fatal(turns)
	}
}

func TestOpenCodeKeepsBinaryIDsDistinctFromText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`PRAGMA encoding='UTF-16be';
        CREATE TABLE session(id TEXT PRIMARY KEY, directory TEXT, parent_id TEXT);
        CREATE TABLE session_message(id TEXT PRIMARY KEY, session_id TEXT, type TEXT, time_created INTEGER, data TEXT);
        INSERT INTO session VALUES ('ab','/work/child','root');
        INSERT INTO session_message VALUES
            ('m1', 'ab', 'assistant', 1788256800000, '{"model":{"id":"m"},"tokens":{"output":1}}'),
            ('m2', X'6162', 'assistant', 1788256800001, '{"model":{"id":"m"},"tokens":{"output":2}}');`)
	if err != nil {
		t.Fatal(err)
	}
	calls := scan(t, &OpenCode{dbPath: path})
	if len(calls) != 2 || calls[0].Project != "/work/child" || !calls[0].Subagent {
		t.Fatal("the text session should match the child project")
	}
	if calls[1].SessionID != "ab" || calls[1].Project != "" || calls[1].Subagent {
		t.Fatal("the binary id should keep its bytes without joining to a text session")
	}
}

func TestOpenCodeOrdersSimultaneousCallsByMessageID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, true, false)
	// vary counts across several batches to catch a reused buffer switching ids
	_, err := db.Exec(`WITH RECURSIVE ids(i) AS (VALUES(2051) UNION ALL SELECT i-1 FROM ids WHERE i>1)
		INSERT INTO session_message(id, session_id, type, seq, time_created, data)
		SELECT printf('m%04d',i), 'ses_main', 'assistant', i, 1788256800000,
			printf('{"model":{"id":"m"},"tokens":{"output":%d}}',i) FROM ids`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Run(t.Context(), []Scanner{&OpenCode{dbPath: path}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Turns) != 2051 {
		t.Fatalf("got %d calls, want 2051", len(result.Turns))
	}
	for i, call := range result.Turns {
		if call.Key != fmt.Sprintf("opencode|m%04d", i+1) || call.Usage.Output != int64(i+1) {
			t.Fatalf("call %d has key %q and %d output tokens", i+1, call.Key, call.Usage.Output)
		}
	}
}

// reasoning is outside OpenCode output, so add it to billed output before retaining the subset
func TestOpenCodeCountsReasoningAsOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, true, true)
	// 100 + 20 + 30 + 700 + 50 = 900
	insertKiloCurrent(t, db, "modern", "ses_main", "assistant", 1788256800000, `{"model":{"id":"m","providerID":"openai"},"tokens":{"total":900,"input":100,"output":20,"reasoning":30,"cache":{"read":700,"write":50}}}`)
	// 10 + 5 + 8 + 40 = 63, and output below reasoning cannot hold it
	insertKiloLegacy(t, db, "legacy", "ses_main", 1788256800000, `{"role":"assistant","modelID":"old","tokens":{"total":63,"input":10,"output":5,"reasoning":8,"cache":{"read":40,"write":0}}}`)
	turns := scan(t, &OpenCode{dbPath: path})
	if len(turns) != 2 {
		t.Fatal(turns)
	}
	var sum model.Usage
	for _, turn := range turns {
		sum.Add(turn.Usage)
	}
	want := model.Usage{Input: 110, Output: 63, Reasoning: 38, CacheRead: 740, CacheWrite: 50}
	if sum != want {
		t.Fatalf("usage = %+v, want %+v", sum, want)
	}
	if sum.Total() != 900+63 {
		t.Fatalf("total = %d, want %d", sum.Total(), 900+63)
	}
}

func TestOpenCodeLegacyForkRetainsOneOrphanAndIndependentPeers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, false, true)
	_, err := db.Exec(`ALTER TABLE session ADD COLUMN time_created INTEGER;
      UPDATE session SET time_created=100;
      INSERT INTO session VALUES ('a','/work',NULL,300),('b','/work',NULL,400)`)
	if err != nil {
		t.Fatal(err)
	}
	const reply = `{"role":"assistant","modelID":"m","cost":0.1,"time":{"created":200},"tokens":{"input":10,"output":2}}`
	insertKiloLegacy(t, db, "copy1", "a", 350, reply)
	insertKiloLegacy(t, db, "copy2", "b", 450, reply)
	for _, s := range []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}, &MiMoCode{dbPaths: []string{path}}} {
		if turns := scan(t, s); len(turns) != 1 || turns[0].Usage.Total() != 12 {
			t.Errorf("%s orphan: %+v", s.Agent(), turns)
		}
	}
	// the original can be left in the older files alone
	files := t.TempDir()
	writeFile(t, filepath.Join(files, "ses_old", "original.json"), reply)
	if turns := scan(t, &OpenCode{dbPaths: []string{path}, jsonDirs: []string{files}}); len(turns) != 1 || turns[0].SessionID != "ses_old" {
		t.Errorf("original in a file: %+v", turns)
	}
	insertKiloLegacy(t, db, "first", "ses_main", 200, reply)
	insertKiloLegacy(t, db, "peer", "ses_child", 200, reply)
	insertKiloLegacy(t, db, "model", "a", 350, strings.Replace(reply, `"m"`, `"n"`, 1))
	for _, s := range []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}, &MiMoCode{dbPaths: []string{path}}} {
		if turns := scan(t, s); len(turns) != 3 || turns[0].Usage.Total()+turns[1].Usage.Total()+turns[2].Usage.Total() != 36 {
			t.Errorf("%s peers: %+v", s.Agent(), turns)
		}
	}
}

func TestOpenCodeForkBoundaryAndContinuation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, true, false)
	_, err := db.Exec(`ALTER TABLE session RENAME TO session_v2;
        ALTER TABLE session_v2 ADD COLUMN time_created INTEGER;
        ALTER TABLE session_v2 ADD COLUMN fork_session_id TEXT;
        ALTER TABLE session_v2 ADD COLUMN fork_boundary TEXT;
        INSERT INTO session_v2 VALUES ('a','/work',NULL,400,'ses_main','{"type":"through","messageID":"first"}'),
          ('b','/work',NULL,600,'a','{"type":"before","messageID":"next"}')`)
	if err != nil {
		t.Fatal(err)
	}
	const reply = `{"model":{"id":"m"},"tokens":{"input":10,"output":2}}`
	insertKiloCurrent(t, db, "copy2", "b", "assistant", 200, reply)
	insertKiloCurrent(t, db, "copy", "a", "assistant", 200, reply)
	insertKiloCurrent(t, db, "first", "ses_main", "assistant", 200, reply)
	insertKiloCurrent(t, db, "next", "a", "assistant", 500, reply)
	insertKiloCurrent(t, db, "new", "b", "assistant", 650, reply)
	if _, err := db.Exec(`UPDATE session_message SET seq=2 WHERE id IN ('next','new')`); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}, &MiMoCode{dbPaths: []string{path}}} {
		res, err := Run(t.Context(), []Scanner{s})
		if err != nil || len(res.Errors) != 0 || len(res.Turns) != 3 || res.Turns[0].SessionID != "ses_main" || res.Turns[2].Timestamp.UnixMilli() != 650 {
			t.Errorf("%s: %+v %v", s.Agent(), res, err)
		}
	}

	if _, err := db.Exec(`DELETE FROM session_message WHERE id='first';
    UPDATE session_v2 SET fork_session_id='ses_main',fork_boundary='{"type":"through","messageID":"first"}' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}, &MiMoCode{dbPaths: []string{path}}} {
		if turns := scan(t, s); len(turns) != 3 {
			t.Errorf("%s: want one surviving copy and both continuations, got %+v", s.Agent(), turns)
		}
	}
}

func TestOpenCodeCompactionHasItsOwnUsage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db := openKiloFixture(t, path, true, false)
	insertKiloCurrent(t, db, "reply", "ses_main", "assistant", 1788256800000, `{"model":{"id":"m"},"tokens":{"input":100,"output":20}}`)
	insertKiloCurrent(t, db, "compact", "ses_main", "compaction", 1788256800001, `{"model":{"id":"summary"},"tokens":{"input":40000,"output":1500}}`)
	insertKiloCurrent(t, db, "running", "ses_main", "compaction", 1788256800002, `{"status":"running"}`)
	for _, s := range []Scanner{&OpenCode{dbPath: path}, &Kilo{dbPaths: []string{path}}, &MiMoCode{dbPaths: []string{path}}} {
		res, err := Run(t.Context(), []Scanner{s})
		if err != nil || len(res.Errors) > 0 || len(res.Turns) != 2 || res.Turns[1].Model != "summary" || sumUsage(res.Turns).Total() != 41620 {
			t.Errorf("%s: %+v %v", s.Agent(), res, err)
		}
	}
}

func TestOpenCodeMigratedAndUnmigratedJSON(t *testing.T) {
	isolateProviderDiscovery(t)
	old, current := t.TempDir(), t.TempDir()
	t.Setenv("OPENCODE_DATA_DIR", old+", "+current)
	t.Setenv("OPENCODE_DB", "")
	const msg = `{"role":"assistant","modelID":"legacy","time":{"created":1788256800000},"tokens":{"input":10,"output":5}}`
	for _, id := range []string{"a", "b"} {
		writeFile(t, filepath.Join(old, "storage", "message", "sess", id+".json"), msg)
	}
	if turns := scan(t, NewOpenCode()); len(turns) != 2 || turns[0].SessionID != "sess" {
		t.Fatal(turns)
	}
	db, err := sql.Open("sqlite", filepath.Join(current, "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE message(id TEXT,session_id TEXT,data TEXT);
    INSERT INTO message VALUES ('a','sess','{"role":"assistant","model":{"modelID":"current"},"time":{"created":1788256800000},"tokens":{"input":100,"output":5}}')`); err != nil {
		t.Fatal(err)
	}
	turns := scan(t, NewOpenCode())
	if len(turns) != 2 || turns[0].Usage.Total()+turns[1].Usage.Total() != 120 {
		t.Fatal(turns)
	}
	t.Setenv("OPENCODE_DB", filepath.Join(current, "opencode.db"))
	if turns := scan(t, NewOpenCode()); len(turns) != 1 || turns[0].Model != "current" {
		t.Fatal(turns)
	}
}
