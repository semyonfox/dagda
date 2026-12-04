package ingest

import (
	"context"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const rooCodeExtensionID = "rooveterinaryinc.roo-cline"

// apiProtocol marks the Roo rows where tokensIn includes cache activity
type RooCode struct {
	roots []string
}

func NewRooCode() *RooCode {
	return &RooCode{roots: existingTaskRoots(vscodeGlobalStorageRoots(rooCodeExtensionID))}
}

func newRooCodeAt(roots ...string) *RooCode { return &RooCode{roots: roots} }

func (r *RooCode) Agent() model.Agent { return model.Agent("roo-code") }

func (r *RooCode) Roots() []string { return append([]string(nil), r.roots...) }

func (r *RooCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	return scanLegacyClineTasks(ctx, r.roots, model.Agent("roo-code"), true, emit)
}
