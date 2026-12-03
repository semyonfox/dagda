package ingest

import (
	"context"
	"fmt"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// PlanReporter is implemented by scanners whose agent records its own
// subscription rate-limit windows. The windows are the agent's latest snapshot,
// not an estimate from token counts, and the caller shows when they were seen.
type PlanReporter interface {
	PlanWindows(ctx context.Context) ([]model.PlanWindow, error)
}

// PlanWindows collects every reporter's latest windows in scanner order. A
// failing reporter comes back as a warning so one agent never hides the rest.
func PlanWindows(ctx context.Context, scanners []Scanner) ([]model.PlanWindow, []error) {
	var out []model.PlanWindow
	var errs []error
	for _, s := range scanners {
		r, ok := s.(PlanReporter)
		if !ok {
			continue
		}
		windows, err := r.PlanWindows(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: plan windows: %w", s.Agent(), err))
			continue
		}
		out = append(out, windows...)
	}
	return out, errs
}

// planWindowLabel names a rolling window by its length: the two the agents
// actually sell are "5h" and "7d"; anything else is spelled out.
func planWindowLabel(minutes int64) string {
	switch {
	case minutes <= 0:
		return ""
	case minutes%(24*60) == 0:
		return fmt.Sprintf("%dd", minutes/(24*60))
	case minutes%60 == 0:
		return fmt.Sprintf("%dh", minutes/60)
	default:
		return fmt.Sprintf("%dm", minutes)
	}
}
