package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type planStub struct {
	agent   model.Agent
	windows []model.PlanWindow
	err     error
}

func (s planStub) Agent() model.Agent { return s.agent }
func (s planStub) Roots() []string    { return nil }
func (s planStub) Scan(context.Context, func(model.Turn)) error {
	return nil
}
func (s planStub) PlanWindows(context.Context) ([]model.PlanWindow, error) {
	return s.windows, s.err
}

type silentScanner struct{ agent model.Agent }

func (s silentScanner) Agent() model.Agent                           { return s.agent }
func (s silentScanner) Roots() []string                              { return nil }
func (s silentScanner) Scan(context.Context, func(model.Turn)) error { return nil }

func TestPlanWindowsKeepsLaterReportersWhenOneFails(t *testing.T) {
	claude := model.PlanWindow{Agent: model.AgentClaude, Window: "5h", UsedPercent: 10}
	codex := model.PlanWindow{Agent: model.AgentCodex, Window: "7d", UsedPercent: 20}
	windows, errs := PlanWindows(context.Background(), []Scanner{
		planStub{agent: model.AgentClaude, err: errors.New("snapshot unreadable")},
		silentScanner{agent: "plain"},
		planStub{agent: model.AgentCodex, windows: []model.PlanWindow{codex}},
	})
	if len(windows) != 1 || windows[0] != codex {
		t.Fatalf("windows = %+v, want the codex window", windows)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "claude") || !strings.Contains(errs[0].Error(), "snapshot unreadable") {
		t.Fatalf("errs = %v, want the claude snapshot error and no other", errs)
	}

	windows, errs = PlanWindows(context.Background(), []Scanner{
		planStub{agent: model.AgentClaude, windows: []model.PlanWindow{claude}},
		planStub{agent: model.AgentCodex, windows: []model.PlanWindow{codex}},
	})
	if len(errs) != 0 || len(windows) != 2 || windows[0] != claude || windows[1] != codex {
		t.Fatalf("windows = %+v errs = %v, want claude then codex", windows, errs)
	}
}
