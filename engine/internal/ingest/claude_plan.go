package ingest

import (
	"context"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/planstore"
)

func (c *Claude) PlanWindows(ctx context.Context) ([]model.PlanWindow, error) {
	if c.planDir == "" {
		return nil, nil
	}
	return planstore.Read(c.planDir, model.AgentClaude)
}
