package ingest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func TestExportMatchesCopiesAcrossHomesButNotPositionalKeys(t *testing.T) {
	chat := filepath.Join(".config", "manicode", "projects", "p", "chats", "chat-1", "chat-messages.json")
	lingtai := t.TempDir()
	machine := func(lingtaiInput string) []Scanner {
		home := t.TempDir()
		testhome.Set(t, home)
		writeFile(t, filepath.Join(home, chat), `[{"variant":"assistant","timestamp":"2026-09-01T00:00:00Z","metadata":{"model":"m","usage":{"inputTokens":7}}}]`)
		writeFile(t, filepath.Join(lingtai, "agent", "logs", "token_ledger.jsonl"), `{"ts":"2026-09-01T00:00:00Z","input":`+lingtaiInput+`,"model":"m"}`)
		return []Scanner{newCodebuffAt(filepath.Join(home, ".config", "manicode")), newLingTaiAt(lingtai)}
	}

	laptop, err := Run(context.Background(), machine("3"))
	if err != nil {
		t.Fatal(err)
	}
	const endpoint = "https://example.org/v1/messages"
	laptop.Turns[0].Endpoint = endpoint
	var export bytes.Buffer
	if err := WriteRecords(&export, laptop.Turns); err != nil {
		t.Fatal(err)
	}
	server, err := Run(context.Background(), machine("5"))
	if err != nil {
		t.Fatal(err)
	}
	imported, sameReaders, err := ReadRecords(&export)
	if err != nil || !sameReaders {
		t.Fatalf("read: %v sameReaders=%v", err, sameReaders)
	}
	if laptop.Turns[0].Endpoint != endpoint || imported[0].Endpoint != "https://example.org" {
		t.Fatal("only the exported call should have its endpoint reduced to the origin")
	}
	server.Import(imported)

	// 7 once for the copied chat, 5 and 3 for the two unrelated ledger rows
	var input int64
	for _, turn := range server.Turns {
		input += turn.Usage.Input
	}
	if input != 15 || server.ImportedDuplicates != 1 || server.ImportedUnkeyed != 1 {
		t.Fatalf("input=%d imported duplicates=%d unkeyed=%d, want 15, 1 and 1", input, server.ImportedDuplicates, server.ImportedUnkeyed)
	}
}

// macOS and Windows runners fold case and Linux does not, so between them the
// CI machines cover both halves
func TestStoreIdentityFollowsTheDisksCase(t *testing.T) {
	base := t.TempDir()
	upper, lower := filepath.Join(base, "Store"), filepath.Join(base, "store")
	addHermesRow(t, hermesFixture(t, upper, true), model.Usage{Input: 100})
	want := int64(100) // one store under two spellings
	if _, err := os.Stat(lower); err != nil {
		addHermesRow(t, hermesFixture(t, lower, true), model.Usage{Input: 40})
		want = 140 // two stores holding the same session id
	}
	res, err := Run(context.Background(), []Scanner{&Hermes{root: upper}, &Hermes{root: lower}})
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("scan: %v %v", err, res.Errors)
	}
	if got := sumUsage(res.Turns).Input; got != want {
		t.Fatalf("input = %d with %d duplicates, want %d", got, res.Duplicates, want)
	}
}

func TestReadRecordsRejectsOtherFiles(t *testing.T) {
	for _, data := range []string{"", `{"format":"dagda-records","version":1,"turns":[]}`} {
		if _, _, err := ReadRecords(bytes.NewBufferString(data)); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
}

func TestReadRecordsRequiresCompleteExport(t *testing.T) {
	var record model.Record
	record.Set(&model.Turn{Agent: model.AgentCodex, Usage: model.Usage{Input: 7}})
	var buf bytes.Buffer
	if err := WriteRecords(&buf, []*model.Record{&record}); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if turns, _, err := ReadRecords(bytes.NewReader(data)); err != nil || len(turns) != 1 {
		t.Fatalf("complete export: %d records, %v", len(turns), err)
	}
	bad := bytes.Clone(data)
	bad[len(bad)-8] ^= 1
	for name, input := range map[string][]byte{
		"truncated": data[:len(data)-1],
		"checksum":  bad,
		"joined":    bytes.Repeat(data, 2),
	} {
		if _, _, err := ReadRecords(bytes.NewReader(input)); err == nil {
			t.Errorf("accepted %s export", name)
		}
	}
}

func TestImportPreservesUnkeyedMultiplicity(t *testing.T) {
	row := model.Turn{Agent: "lingtai", SessionID: "one", Model: "m", Usage: model.Usage{Input: 30}}
	calls := []model.Turn{row, row}
	var result Result
	result.Import(calls[:1])
	result.Import(calls)
	result.Import(calls)
	if len(result.Turns) != 2 || sumUsage(result.Turns).Total() != 60 || result.ImportedDuplicates != 3 {
		t.Fatalf("want two distinct 30-token calls no matter how many imports, got %+v", result.Turns)
	}
}
