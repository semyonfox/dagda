package ingest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// resume only a single format. A legacy log needs its last cumulative
// reading and sequence number. A structured log needs the active turn
// whose token counts are already covered by per-response records.
type rolloutProgress struct {
	TurnID   string     `json:",omitempty"`
	Sequence int        `json:",omitempty"`
	HasTotal bool       `json:",omitempty"`
	Snapshot codexUsage `json:",omitzero"`
	prior    *model.Record
	ready    bool
}

func (p *rolloutProgress) last(tail []model.Record) *model.Record {
	if len(tail) > 0 {
		return &tail[len(tail)-1]
	}
	return p.prior
}

func (p *rolloutProgress) matches(tail []model.Record, name, project string) bool {
	t := p.last(tail)
	return t != nil && t.SessionID != "" && name != "" && t.Model == name && t.Project == project
}

// previous calls supply the context for the next scan. An outstanding
// tool call or changed thread settings need the full rollout instead.
func (p *rolloutProgress) finish(tail []model.Record, pending, tier string, modelKnown bool) {
	p.ready = p.ready && pending == "" && modelKnown && p.last(tail).ServiceTier == tier
}

func (p *rolloutProgress) stamp(r *transcript) string {
	if !p.ready {
		return ""
	}
	sum := r.checksum()
	if sum == "" {
		return ""
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	return sum + string(raw)
}

// only reuse calls when the entire prefix and the parser state still
// agree. Otherwise the new records can change earlier accounting.
func (c *Codex) resume(r *transcript, old logPrefix) ([]model.Record, string, bool) {
	n := r.hash.Size()
	var progress rolloutProgress
	if len(old.check) <= n || json.Unmarshal([]byte(old.check[n:]), &progress) != nil {
		return nil, "", false
	}
	if progress.Sequence < 0 || int64(progress.Sequence) >= old.size {
		return nil, "", false
	}
	old.check = old.check[:n]
	if !r.matches(&old) {
		return nil, "", false
	}
	before := old.calls.turnsExtra(8)
	if old.calls.err != nil || old.calls.buf != "" || len(before) == 0 {
		return nil, "", false
	}
	progress.prior = &before[len(before)-1]
	tail, _, err := c.scanLog(r, nil, &progress, c.windows.resume(r.f, old))
	if err != nil || !progress.ready {
		return nil, "", false
	}
	return append(before, tail...), progress.stamp(r), true
}

func (c *Codex) growingLog(log *cachedLog, f *os.File, old logPrefix, parent func(string) func() []codexCount) ([]model.Record, error) {
	r := &transcript{f: f}
	if old.check != "" {
		if turns, stamp, ok := c.resume(r, old); ok {
			log.check = stamp
			return turns, r.err
		}
		if err := r.restart(); err != nil {
			return nil, err
		}
	}
	var progress rolloutProgress
	hint := c.windows.track(log.path)
	if hint != nil {
		*hint = limitCandidate{}
	}
	turns, thread, err := c.scanLog(r, parent, &progress, hint)
	log.parent = thread
	if err != nil {
		return turns, fmt.Errorf("codex %s: %w", filepath.Base(log.path), err)
	}
	log.check = progress.stamp(r)
	return turns, r.err
}
