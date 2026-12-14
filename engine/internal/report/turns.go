package report

import (
	"cmp"
	"slices"
	"time"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

// a miss has to re-send at least this much of the previous prompt, so small
// sessions and ordinary cache churn don't show up
const (
	minCachedPrefix = 20_000
	minResent       = 10_000
)

type TurnRow struct {
	Timestamp time.Time   `json:"timestamp"`
	Agent     model.Agent `json:"agent"`
	SessionID string      `json:"session_id"`
	Model     string      `json:"model"`
	Project   string      `json:"project,omitempty"`
	Branch    string      `json:"branch,omitempty"`
	Usage     model.Usage `json:"usage"`
	Cost      float64     `json:"cost"`
}

// CacheMiss is a call whose cached prefix collapsed, so most of the previous
// prompt was sent again at full price
type CacheMiss struct {
	TurnRow
	PreviousPrompt int64 `json:"previous_prompt_tokens"`
	Resent         int64 `json:"resent_tokens"`
	// ExtraCost is what the call cost above the same tokens read from cache
	ExtraCost float64 `json:"extra_cost"`
	// IdleSeconds is the gap since the previous call, the usual reason a
	// cache expires
	IdleSeconds int64 `json:"idle_seconds"`
}

type TurnReport struct {
	Expensive      []TurnRow     `json:"expensive"`
	CacheMisses    []CacheMiss   `json:"cache_misses"`
	MissCount      int           `json:"cache_miss_count"`
	MissExtraCost  float64       `json:"cache_miss_extra_cost"`
	MatchedTurns   int           `json:"matched_turns"`
	FilterMatches  []FilterMatch `json:"filter_matches,omitempty"`
	PricingUpdated pricing.Date  `json:"pricing_updated"`
}

// Turns ranks single calls by list cost and finds cache misses. limit caps
// both lists; the miss totals cover every miss
func Turns(turns []model.Turn, tbl *pricing.Table, f Filter, lineage model.ProjectLineage, limit int) *TurnReport {
	out := &TurnReport{PricingUpdated: tbl.Updated}
	type stream struct {
		agent   model.Agent
		session string
		model   string
	}
	var rows []TurnRow
	streams := map[stream][]model.Turn{}
	sel := selectTurns(turns, tbl, f, lineage, func(t model.Turn, c cost.Cost, _ string) {
		out.MatchedTurns++
		if !c.Priced() || t.Aggregate {
			return
		}
		rows = append(rows, row(t, c))
		// subagents share their parent's session id but not its prompt, so
		// only the main thread has a prefix to compare against
		if t.SessionID != "" && !t.Subagent && !t.Timestamp.IsZero() {
			k := stream{t.Agent, t.SessionID, c.Model}
			streams[k] = append(streams[k], t)
		}
	})
	out.FilterMatches = sel.matches

	slices.SortFunc(rows, func(a, b TurnRow) int {
		return cmp.Or(cmp.Compare(b.Cost, a.Cost), a.Timestamp.Compare(b.Timestamp))
	})
	out.Expensive = capped(rows, limit)

	var misses []CacheMiss
	for _, calls := range streams {
		slices.SortStableFunc(calls, func(a, b model.Turn) int { return a.Timestamp.Compare(b.Timestamp) })
		for i := 1; i < len(calls); i++ {
			if m, ok := cacheMiss(calls[i-1], calls[i], tbl); ok {
				misses = append(misses, m)
			}
		}
	}
	slices.SortFunc(misses, func(a, b CacheMiss) int {
		return cmp.Or(cmp.Compare(b.ExtraCost, a.ExtraCost), a.Timestamp.Compare(b.Timestamp))
	})
	out.MissCount = len(misses)
	for _, m := range misses {
		out.MissExtraCost += m.ExtraCost
	}
	out.CacheMisses = capped(misses, limit)
	return out
}

// Call is one matched call for line-by-line export. Cost is zero when
// Unpriced is set, which is not the same as free
type Call struct {
	TurnRow
	Billing  string `json:"billing,omitempty"`
	Unpriced bool   `json:"unpriced,omitempty"`
	Subagent bool   `json:"subagent,omitempty"`
}

// Calls visits every call the filters keep, in log order
func Calls(turns []model.Turn, tbl *pricing.Table, f Filter, lineage model.ProjectLineage, visit func(Call)) []FilterMatch {
	sel := selectTurns(turns, tbl, f, lineage, func(t model.Turn, c cost.Cost, _ string) {
		call := Call{TurnRow: row(t, c), Unpriced: !c.Priced(), Subagent: t.Subagent}
		if c.Priced() {
			call.Billing = c.Billing.String()
		}
		visit(call)
	})
	return sel.matches
}

func row(t model.Turn, c cost.Cost) TurnRow {
	return TurnRow{
		Timestamp: t.Timestamp, Agent: t.Agent, SessionID: t.SessionID,
		Model: displayModel(t, c), Project: t.Project, Branch: t.Branch, Usage: t.Usage, Cost: c.USD,
	}
}

func prompt(u model.Usage) int64 { return u.Input + u.CacheRead + u.CacheWrite }

// cacheMiss compares a call with the one before it in the same session and
// model. The previous call left its whole prompt cached, so the next one
// should read about that much back. A miss reads far less while the prompt
// stayed as large, which rules out compaction and a fresh conversation
func cacheMiss(prev, cur model.Turn, tbl *pricing.Table) (CacheMiss, bool) {
	before, now := prompt(prev.Usage), prompt(cur.Usage)
	if prev.Usage.CacheRead+prev.Usage.CacheWrite < minCachedPrefix || now*5 < before*4 {
		return CacheMiss{}, false
	}
	resent := min(before, now) - cur.Usage.CacheRead
	if resent < minResent || resent*2 < before {
		return CacheMiss{}, false
	}
	c := cost.Of(cur, tbl)
	// price the same call as if the re-sent tokens had come from cache,
	// taking them from cache writes first, as Anthropic bills a rebuilt
	// prefix, then from plain input, as OpenAI does
	hit := cur
	move := min(resent, hit.Usage.CacheWrite)
	hit.Usage.CacheWrite -= move
	hit.Usage.CacheWrite1h = min(hit.Usage.CacheWrite1h, hit.Usage.CacheWrite)
	rest := min(resent-move, hit.Usage.Input)
	hit.Usage.Input -= rest
	hit.Usage.CacheRead += move + rest
	extra := c.USD - cost.Of(hit, tbl).USD
	if extra <= 0 {
		return CacheMiss{}, false
	}
	return CacheMiss{
		TurnRow: row(cur, c), PreviousPrompt: before, Resent: resent, ExtraCost: extra,
		IdleSeconds: int64(cur.Timestamp.Sub(prev.Timestamp).Seconds()),
	}, true
}

func capped[T any](items []T, limit int) []T {
	if limit > 0 && len(items) > limit {
		return items[:limit]
	}
	if items == nil {
		return []T{}
	}
	return items
}
