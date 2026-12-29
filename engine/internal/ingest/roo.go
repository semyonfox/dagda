package ingest

import (
	"cmp"
	"context"

	"github.com/semyonfox/dagda/engine/internal/model"
)

const (
	rooCodeExtensionID = "rooveterinaryinc.roo-cline"
	zooCodeExtensionID = "zoocodeorganization.zoo-code"
)

// apiProtocol marks the Roo rows where tokensIn includes cache activity
type RooCode struct {
	roots []string
	fork  model.Agent
}

func NewRooCode() *RooCode {
	return new(discovery).rooCode()
}

func (d *discovery) rooCode() *RooCode {
	return &RooCode{roots: existingTaskRoots(d.vscodeGlobalStorageRoots(rooCodeExtensionID))}
}

// NewZooCode reads Zoo Code, the fork that carried on after Roo Code closed.
func NewZooCode() *RooCode {
	return new(discovery).zooCode()
}

func (d *discovery) zooCode() *RooCode {
	return &RooCode{roots: existingTaskRoots(d.vscodeGlobalStorageRoots(zooCodeExtensionID)), fork: "zoo-code"}
}

func newRooCodeAt(roots ...string) *RooCode { return &RooCode{roots: roots} }

func (r *RooCode) Agent() model.Agent { return cmp.Or(r.fork, model.Agent("roo-code")) }

func (r *RooCode) Roots() []string { return append([]string(nil), r.roots...) }

func (r *RooCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	return scanLegacyClineTasks(ctx, r.roots, r.Agent(), true, emit)
}
