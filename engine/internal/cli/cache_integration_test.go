package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/report"
	"github.com/semyonfox/dagda/engine/internal/testhome"
)

func TestCLICacheMatchesFreshReportsAndInvalidatesChangedHistory(t *testing.T) {
	root := t.TempDir()
	testhome.Set(t, root)
	t.Setenv("DAGDA_HISTORY", "")
	for _, name := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "APPDATA", "LOCALAPPDATA", "T3CODE_HOME"} {
		t.Setenv(name, root)
	}
	t.Setenv("CLAUDE_CONFIG_DIRS", "")
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	t.Setenv("DAGDA_OFFLINE", "1")
	t.Setenv("DAGDA_PRICING_FILE", filepath.Join(root, "missing-pricing.json"))
	t.Setenv("DAGDA_PLANS_FILE", filepath.Join(root, "missing-plans.json"))
	project := filepath.Join(root, "projects", "fixture")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(project, "session.jsonl")
	first := `{"type":"assistant","timestamp":"2020-01-01T12:00:00Z","requestId":"r1","sessionId":"s1","message":{"id":"m1","model":"fixture-unknown","usage":{"input_tokens":100}}}` + "\n"
	second := `{"type":"assistant","timestamp":"2020-01-02T12:00:00Z","requestId":"r2","sessionId":"s1","message":{"id":"m2","model":"fixture-unknown","usage":{"input_tokens":200}}}` + "\n"
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(extra ...string) (report.Report, string) {
		t.Helper()
		args := append([]string{"summary", "--all-time", "--agent", "claude", "--json", "--verbose"}, extra...)
		code, stdout, stderr := runCapturedCLI(t, args...)
		if code != 0 {
			t.Fatalf("exit=%d stderr=%s", code, stderr)
		}
		var rep report.Report
		if err := json.Unmarshal([]byte(stdout), &rep); err != nil {
			t.Fatal(err)
		}
		return rep, stderr
	}
	cold, coldDiagnostics := run()
	warm, warmDiagnostics := run()
	fresh, freshDiagnostics := run("--no-cache")
	if cold.Totals.Usage.Total() != 100 || !reflect.DeepEqual(cold, warm) || !reflect.DeepEqual(cold, fresh) {
		t.Fatalf("cache changed report: cold=%+v warm=%+v fresh=%+v", cold, warm, fresh)
	}
	if !strings.Contains(coldDiagnostics, "scan cache:") || !strings.Contains(warmDiagnostics, "1 hit(s)") || strings.Contains(freshDiagnostics, "scan cache:") {
		t.Fatalf("unexpected cache diagnostics: cold=%q warm=%q fresh=%q", coldDiagnostics, warmDiagnostics, freshDiagnostics)
	}
	if err := os.WriteFile(path, []byte(first+second), 0600); err != nil {
		t.Fatal(err)
	}
	changed, _ := run()
	if changed.Totals.Turns != 2 || changed.Totals.Usage.Total() != 300 {
		t.Fatalf("changed history remained stale: %+v", changed.Totals)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	deleted, note := run()
	if deleted.Totals.RetainedRecords != 2 || deleted.Totals.Usage.Total() != 300 || !strings.Contains(note, "saved usage") {
		t.Fatalf("want two retained calls totalling 300, got %+v and %s", deleted.Totals, note)
	}
	live, _ := run("--no-history")
	if live.Totals.Turns != 0 || live.Totals.Usage.Total() != 0 {
		t.Fatalf("deleted usage remained in the scan cache: %+v", live)
	}
	if err := os.WriteFile(path, []byte(second), 0600); err != nil {
		t.Fatal(err)
	}
	rewritten, _ := run("--no-cache")
	if rewritten.Totals.RetainedRecords != 1 || rewritten.Totals.Usage.Total() != 300 {
		t.Fatalf("want 100 saved and 200 live, got %+v", rewritten.Totals)
	}
	if err := os.WriteFile(path, []byte(first+second), 0600); err != nil {
		t.Fatal(err)
	}
	restored, _ := run()
	if restored.Totals.RetainedRecords != 0 || restored.Totals.Usage.Total() != 300 {
		t.Fatalf("restored calls counted twice: %+v", restored.Totals)
	}

	snapshot := filepath.Join(root, "before.dagda")
	if code, _, stderr := runCapturedCLI(t, "export", "--agent", "claude", "-o", snapshot); code != 0 {
		t.Fatal(stderr)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	histories, err := filepath.Glob(filepath.Join(root, ".local", "state", "dagda", "history", "claude-*.dagda"))
	if err != nil || len(histories) != 1 {
		t.Fatalf("want one history for the configured folder, got %v (%v)", histories, err)
	}
	saved := histories[0]
	f, err := os.OpenFile(saved, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("interrupted next write"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, warning := run("--no-cache", "--import", snapshot)
	if recovered.Totals.RetainedRecords != 2 || recovered.Totals.Usage.Total() != 300 || !strings.Contains(warning, "earlier complete snapshot") {
		t.Fatalf("want two saved calls once and a warning after a partial write, got %+v and %s", recovered.Totals, warning)
	}
	if data, err := os.ReadFile(saved); err != nil || !strings.Contains(string(data), "interrupted next write") {
		t.Fatalf("damaged archive was replaced: %v", err)
	}
	if again, warning := run("--no-cache"); again.Totals.Usage.Total() != 300 || strings.Contains(warning, "earlier complete snapshot") {
		t.Fatalf("a partial write should be repaired once, got %+v and %s", again.Totals, warning)
	}
}
