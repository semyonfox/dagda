package ingest

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func identityKey(kind string, parts ...string) string {
	if !slices.ContainsFunc(parts, needsEscape) {
		if len(parts) == 2 {
			return kind + `|["` + parts[0] + `","` + parts[1] + `"]`
		}
		return kind + `|["` + strings.Join(parts, `","`) + `"]`
	}
	b, _ := json.Marshal(parts) // strings are always JSON-encodable
	return kind + "|" + string(b)
}

func needsEscape(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return true
		}
	}
	return false
}

// ADR-0002
// exact responses can be kept as we go. Only legacy counts need to wait
// until the end of their turn, as a later response can still replace them
type codexResponses struct {
	space                      *turnSpace
	exact                      []model.Record
	model, project, active     string
	start                      int
	observed, covered, missing bool
}

func (c *codexResponses) begin(records []codexSnapshot, id, modelID, cwd string) {
	if id == "" || id != c.active {
		c.end(records)
		c.start = len(records)
		c.covered, c.observed = false, false
	}
	c.active = id
	c.model, c.project = cmp.Or(modelID, c.model), cmp.Or(cwd, c.project)
}

func (c *codexResponses) end(records []codexSnapshot) {
	if !c.covered {
		c.missing = c.missing || c.observed
		return
	}
	for i := c.start; i < len(records); i++ {
		records[i].covered = true
	}
}

func (c *codexResponses) accept(r *codexRecord, session codexSession, dir, tier string) {
	p := &r.Payload
	if p.Usage == nil || p.ThreadID == "" || p.ResponseID == "" || r.Timestamp.IsZero() {
		return
	}
	usage, ok := structuredCodexUsage(*p.Usage)
	if !ok {
		return
	}
	// a response copied into a fork belongs to its original rollout
	if p.ThreadID != session.id {
		c.covered = true
		return
	}
	if c.active != "" && p.TurnID != "" && c.active != p.TurnID {
		return
	}
	c.covered = true
	if c.space == nil {
		c.space = newTurnSpace()
		c.exact = c.space.free
	}
	c.exact = model.AppendRecord(c.exact, model.Turn{
		Key:       identityKey("codex-response", p.ThreadID, p.ResponseID),
		SessionID: session.id, Agent: model.AgentCodex, Timestamp: r.Timestamp.Time,
		Model: c.model, Provider: session.provider, Project: c.project, Branch: session.branch,
		CommandDir: dir, Usage: usage, Subagent: session.subagent, ServiceTier: tier,
	})
}

func structuredCodexUsage(u codexUsage) (model.Usage, bool) {
	// Input is gross and includes both cache buckets in the upstream usage schema.
	if u.Input < 0 || u.Cached < 0 || u.CacheWrite < 0 || u.Output < 0 || u.Reasoning < 0 || u.Cached > u.Input || u.CacheWrite > u.Input-u.Cached {
		return model.Usage{}, false
	}
	v := model.Usage{Input: u.Input - u.Cached - u.CacheWrite, Output: u.Output, CacheRead: u.Cached, CacheWrite: u.CacheWrite, Reasoning: u.Reasoning, ContextTokens: u.Input}
	v, ok := v.Sanitize()
	return v, ok && !v.IsZero()
}
