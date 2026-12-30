package ingest

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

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
	space                                    *turnSpace
	exact                                    []model.Record
	model, project, active                   string
	start                                    int
	previous                                 model.Usage
	anonymous, pending, unverified, baseline int
	observed, covered, missing               bool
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

func (c *codexResponses) accept(records []codexSnapshot, r *codexRecord, session codexSession, dir, tier string) {
	p := &r.Payload
	if p.Usage == nil || r.Timestamp.IsZero() {
		return
	}
	usage, ok := structuredCodexUsage(*p.Usage)
	if !ok {
		return
	}
	// a response copied into a fork belongs to its original rollout
	owner := cmp.Or(p.ThreadID, session.id)
	if owner == "" {
		return
	}
	previous := c.previous
	c.previous = usage
	if session.id != "" && owner != session.id {
		c.covered = true
		return
	}
	if c.active != "" && p.TurnID != "" && c.active != p.TurnID {
		return
	}
	var key string
	if p.ResponseID == "" {
		// hold anonymous requests until a snapshot accounts for the gap
		if c.covered {
			c.end(records)
			c.start = len(records)
			c.covered, c.observed = false, false
		}
		if c.pending == 0 {
			c.baseline = len(records)
		}
		c.anonymous++
		c.pending++
		key = codexKey(owner, c.anonymous) + "|anonymous"
	} else {
		// an upgrade can leave a turn with both formats. Keep a distinct
		// earlier call even when the first response has the same timestamp
		if !c.covered && c.observed {
			for i := c.start; i < len(records); i++ {
				before := &records[i]
				if before.header != nil || before.covered {
					continue
				}
				if earlier, valid := structuredCodexUsage(before.count.last); valid && earlier == usage {
					break
				} else if valid && earlier == previous {
					// a turn can open by repeating the last request's count
					before.covered = true
					continue
				}
				if before.count.hasTotal && before.count.total != before.count.last || !before.at.IsZero() && before.at.Before(r.Timestamp.Time) {
					c.missing = true
					c.start = i + 1
				}
			}
		}
		c.covered = true
		c.pending = 0
		key = identityKey("codex-response", owner, p.ResponseID)
	}
	if c.space == nil {
		c.space = newTurnSpace()
		c.exact = c.space.free
	}
	c.exact = model.AppendRecord(c.exact, model.Turn{
		Key:       key,
		SessionID: owner, Agent: model.AgentCodex, Timestamp: r.Timestamp.Time,
		Model: c.model, Provider: session.provider, Project: c.project, Branch: session.branch,
		CommandDir: dir, Usage: usage, Subagent: session.subagent, ServiceTier: tier,
	})
}

// a rate-limit refresh can repeat the previous cumulative reading while
// requests are still outstanding. It does not settle any of them
func (c *codexResponses) reconcile(records []codexSnapshot, count codexCount, at time.Time) bool {
	records = records[:c.baseline]
	start := len(c.exact) - c.pending
	pending := c.exact[start:]
	var sum codexUsage
	known := false
	if n := len(records); n > 0 && records[n-1].count.hasTotal {
		sum, known = records[n-1].count.total, true
		if count.hasTotal && (count.total == sum || !at.IsZero() && at.Before(records[n-1].at) && count.total.lowerThan(sum)) {
			return false
		}
	} else if start > 0 && (len(records) == 0 || len(records) == 1 && records[0].header != nil) {
		// a turn can end with only an identified request and no counter
		for i := range c.exact[:start] {
			sum.include(c.exact[i].Usage)
		}
		known = true
	}
	last, ok := structuredCodexUsage(count.last)
	final := pending[len(pending)-1].Usage
	if ok && last == final && len(pending) == 1 {
		c.pending = 0
		return true
	}
	// The final request may include more than last (for instance after
	// an interruption). Keep the original calls if every bucket balances
	if ok && known && count.hasTotal && final.Input >= last.Input && final.CacheRead >= last.CacheRead &&
		final.CacheWrite >= last.CacheWrite && final.Reasoning >= last.Reasoning && final.Output-last.Output >= final.Reasoning-last.Reasoning {
		for i := range pending {
			sum.include(pending[i].Usage)
		}
		sum.Total = count.total.Total
		if sum == count.total {
			c.pending = 0
			return true
		}
	}
	c.dropPending()
	// the counter itself will supply this one
	if ok && last == final {
		c.unverified--
	}

	return false
}

// an interrupted turn can leave identified requests between two counters
func bridgesCounter(records []codexSnapshot, count codexCount, between []model.Record) bool {
	n := len(records)
	if n == 0 || !count.hasTotal || !records[n-1].count.hasTotal {
		return false
	}
	sum := records[n-1].count.total.plus(count.last)
	for i := range between {
		sum.include(between[i].Usage)
	}
	sum.Total = count.total.Total
	return sum == count.total
}

func (u *codexUsage) include(v model.Usage) {
	u.Input += v.ContextTokens
	u.Cached += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.Output += v.Output
	u.Reasoning += v.Reasoning
}

func (c *codexResponses) dropPending() {
	c.unverified += c.pending
	c.exact = c.exact[:len(c.exact)-c.pending]
	c.pending = 0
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
