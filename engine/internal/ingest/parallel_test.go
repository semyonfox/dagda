package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func TestUnreadableFileIsReportedAndOthersAreKept(t *testing.T) {
	root := realDir(t.TempDir())
	bad, good := filepath.Join(root, "projects", "p", "bad.jsonl"), filepath.Join(root, "projects", "p", "good.jsonl")
	writeFile(t, bad, claudeLine("m1", "r1", "m", "2026-08-01T10:00:00Z", 10, 1, 0, 0))
	writeFile(t, good, claudeLine("m2", "r2", "m", "2026-08-01T10:00:00Z", 20, 2, 0, 0))
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(bad); err == nil {
		f.Close()
		t.Skip("this user can read a mode 0 file")
	}
	res, err := Run(context.Background(), []Scanner{newClaudeAt(root)})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Turns) != 1 || res.Turns[0].Usage.Input != 20 {
		t.Fatalf("turns = %+v, want only the readable file's", res.Turns)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), bad) {
		t.Fatalf("errors = %v, want one naming %s", res.Errors, bad)
	}
}

type planReporter struct {
	Scanner
	windows []model.PlanWindow
	err     error
}

func (p planReporter) Agent() model.Agent { return "plan-test" }
func (p planReporter) PlanWindows(context.Context) ([]model.PlanWindow, error) {
	return p.windows, p.err
}

func TestOneFailedPlanReporterDoesNotHideTheNext(t *testing.T) {
	want := model.PlanWindow{Agent: model.AgentCodex, Window: "7d", UsedPercent: 20}
	broken := errors.New("snapshot unreadable")
	windows, errs := PlanWindows(context.Background(), []Scanner{
		planReporter{err: broken}, planReporter{windows: []model.PlanWindow{want}},
	})
	if len(windows) != 1 || windows[0] != want {
		t.Errorf("windows = %+v, want the second reporter's", windows)
	}
	if len(errs) != 1 || !errors.Is(errs[0], broken) {
		t.Errorf("errs = %v, want the first reporter's failure", errs)
	}
}

// logs offloaded to a drive that isn't mounted leave links behind
func TestLinksToMissingLogsAreReported(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rollout-a.jsonl", "rollout-b.jsonl"} {
		if err := os.Symlink(filepath.Join(home, "unmounted", name), filepath.Join(dir, name)); err != nil {
			t.Skip(err)
		}
	}
	res, err := Run(context.Background(), []Scanner{NewCodex()})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), "2 log files link to") {
		t.Fatalf("errors = %v, want one warning covering both links", res.Errors)
	}
}

func TestLinkedLogsAndDirectoryLoop(t *testing.T) {
	root, disk := t.TempDir(), t.TempDir()
	project := filepath.Join(root, "projects", "p")
	writeFile(t, filepath.Join(project, "a.jsonl"), claudeLine("a", "1", "m", "2026-08-01T10:00:00Z", 10, 1, 0, 0))
	writeFile(t, filepath.Join(disk, "other", "b.jsonl"), claudeLine("b", "2", "m", "2026-08-01T10:00:01Z", 20, 2, 0, 0))
	writeFile(t, filepath.Join(disk, "third"), claudeLine("c", "3", "m", "2026-08-01T10:00:02Z", 30, 3, 0, 0))
	for from, to := range map[string]string{
		filepath.Join(project, "linked"):      filepath.Join(disk, "other"),
		filepath.Join(project, "alias.jsonl"): filepath.Join(disk, "other", "b.jsonl"),
		filepath.Join(disk, "other", "loop"):  project,
		filepath.Join(project, "file.jsonl"):  filepath.Join(disk, "third"),
	} {
		if err := os.Symlink(to, from); err != nil {
			t.Skip(err)
		}
	}
	cache := t.TempDir()
	for pass := range 2 {
		res, err := RunCached(t.Context(), []Scanner{newClaudeAt(root)}, cache)
		if err != nil || len(res.Errors) != 0 || res.Duplicates != 0 || sumUsage(res.Turns).Total() != 66 || res.CacheHits != pass {
			t.Fatalf("pass %d: %+v %v", pass, res, err)
		}
	}
}

func TestUnreadableRolloutDirectoryKeepsSiblings(t *testing.T) {
	root := realDir(t.TempDir())
	dir := filepath.Join(root, "sessions", "unreadable")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("directory is readable")
	}
	writeFile(t, filepath.Join(root, "sessions", "rollout-a.jsonl"), `{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}}`)
	res, err := Run(t.Context(), []Scanner{newCodexAt(root)})
	if err != nil || len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Error(), dir) || sumUsage(res.Turns).Total() != 12 {
		t.Fatalf("got %+v %v", res, err)
	}
}
