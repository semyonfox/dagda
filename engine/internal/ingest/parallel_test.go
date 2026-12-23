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
	root := t.TempDir()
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
