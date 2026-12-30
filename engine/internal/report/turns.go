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
	RetainedRecords int           `json:"retained_records,omitempty"`
	Expensive       []TurnRow     `json:"expensive"`
	CacheMisses     []CacheMiss   `json:"cache_misses"`
	MissCount       int           `json:"cache_miss_count"`
	MissExtraCost   float64       `json:"cache_miss_extra_cost"`
	MatchedTurns    int           `json:"matched_turns"`
	FilterMatches   []FilterMatch `json:"filter_matches,omitempty"`
	PricingUpdated  pricing.Date  `json:"pricing_updated"`
}

type pricedTurn struct {
	turn    *model.Record
	usd     float64
	model   string
	project string
}

// Turns ranks individual calls by list cost. The limit caps both lists
// while the totals include every cache miss
func Turns(turns []*model.Record, tbl *pricing.Table, f Filter, lineage model.ProjectLineage, limit int) *TurnReport {
	out := &TurnReport{PricingUpdated: tbl.Updated}
	type stream struct {
		agent   model.Agent
		session string
		model   string
	}
	// keep the source calls and their resolved price, and only expand
	// the rows the report will show
	rows := make([]pricedTurn, 0, len(turns))
	ordered := true
	sel := newSelection(turns, tbl, f, newProjectCatalog(turns, lineage))
	sel.each(func(in *call) {
		t, c := in.turn, in.cost
		out.MatchedTurns++
		if t.Retained {
			out.RetainedRecords++
		}
		if !c.Priced() || t.Aggregate {
			return
		}
		if n := len(rows); n > 0 && t.Timestamp.Before(rows[n-1].turn.Timestamp) {
			ordered = false
		}
		rows = append(rows, pricedTurn{t, c.USD, c.Model, in.project})
	})
	out.FilterMatches = sel.matches

	indices := topCalls(len(rows), limit, func(i, j int) int {
		a, b := &rows[i], &rows[j]
		if v := cmp.Compare(b.usd, a.usd); v != 0 {
			return v
		}
		return a.turn.Timestamp.Compare(b.turn.Timestamp)
	})
	out.Expensive = make([]TurnRow, len(indices))
	for i, j := range indices {
		r := &rows[j]
		out.Expensive[i] = r.row()
	}

	// ranking uses the original order to break ties. Compare prompts chronologically
	if !ordered {
		slices.SortStableFunc(rows, func(a, b pricedTurn) int { return a.turn.Timestamp.Compare(b.turn.Timestamp) })
	}
	var misses []CacheMiss
	type prior struct{ turn *model.Record }
	last := map[stream]*prior{}
	var recent stream
	var prev *prior
	for i := range rows {
		cur := &rows[i]
		t := cur.turn
		// a subagent has its parent's session id but a different prompt
		if t.SessionID == "" || t.Subagent || t.Timestamp.IsZero() {
			continue
		}
		key := stream{t.Agent, t.SessionID, cur.model}
		if recent != key {
			recent, prev = key, last[key]
			if prev == nil {
				prev = &prior{t}
				last[key] = prev
				continue
			}
		}
		misses = appendMiss(misses, prev.turn, cur, tbl)
		prev.turn = t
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

// for a short list most calls lose to the last place. Keep the
// full sort for ties so they come out in the same order at any limit
func topCalls(n, limit int, compare func(int, int) int) []int {
	if limit > 0 && limit <= 32 && n > limit {
		best := make([]int, 0, limit)
		for i := range n {
			if len(best) == limit && compare(i, best[limit-1]) > 0 {
				continue
			}
			pos, tie := slices.BinarySearchFunc(best, i, compare)
			if tie {
				best = nil
				break
			}
			if len(best) == limit {
				best = best[:limit-1]
			}
			best = slices.Insert(best, pos, i)
		}
		if best != nil {
			return best
		}
	}
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, compare)
	return capped(order, limit)
}

// Call is one matched call for line-by-line export. Cost is zero when
// Unpriced is set, which is not the same as free
type Call struct {
	TurnRow
	Billing  string `json:"billing,omitempty"`
	Unpriced bool   `json:"unpriced,omitempty"`
	Subagent bool   `json:"subagent,omitempty"`
	Retained bool   `json:"retained,omitempty"`
}

// Calls visits every call the filters keep, in log order
func Calls(turns []*model.Record, tbl *pricing.Table, f Filter, lineage model.ProjectLineage, visit func(Call)) []FilterMatch {
	sel := newSelection(turns, tbl, f, newProjectCatalog(turns, lineage))
	sel.each(func(in *call) {
		t, c := in.turn, in.cost
		priced := pricedTurn{t, c.USD, c.Model, in.project}
		call := Call{TurnRow: priced.row(), Unpriced: !c.Priced(), Subagent: t.Subagent, Retained: t.Retained}
		if c.Priced() {
			call.Billing = c.Billing.String()
		}
		visit(call)
	})
	return sel.matches
}

func (p pricedTurn) row() TurnRow {
	t := p.turn
	return TurnRow{
		Timestamp: t.Timestamp, Agent: t.Agent, SessionID: t.SessionID,
		Model: displayModel(t, p.model), Project: p.project, Branch: t.Branch, Usage: t.Usage, Cost: p.usd,
	}
}

func prompt(u model.Usage) int64 { return u.Input + u.CacheRead + u.CacheWrite }

// appendMiss compares a call with the one before it in the same session and
// model. The previous call left its whole prompt cached, so the next one
// should read about that much back. A miss reads far less while the prompt
// stayed as large, which rules out compaction and a fresh conversation
func appendMiss(misses []CacheMiss, prev *model.Record, next *pricedTurn, tbl *pricing.Table) []CacheMiss {
	cur := next.turn
	before, now := prompt(prev.Usage), prompt(cur.Usage)
	if prev.Usage.CacheRead+prev.Usage.CacheWrite < minCachedPrefix || now*5 < before*4 {
		return misses
	}
	resent := min(before, now) - cur.Usage.CacheRead
	if resent < minResent || resent*2 < before {
		return misses
	}
	// price the same call as if the re-sent tokens had come from cache,
	// taking them from cache writes first, as Anthropic bills a rebuilt
	// prefix, then from plain input, as OpenAI does
	hit := cur.Turn()
	move := min(resent, hit.Usage.CacheWrite)
	hit.Usage.CacheWrite -= move
	hit.Usage.CacheWrite1h = min(hit.Usage.CacheWrite1h, hit.Usage.CacheWrite)
	rest := min(resent-move, hit.Usage.Input)
	hit.Usage.Input -= rest
	hit.Usage.CacheRead += move + rest
	extra := next.usd - cost.Of(hit, tbl).USD
	if extra <= 0 {
		return misses
	}
	return append(misses, CacheMiss{
		TurnRow: next.row(), PreviousPrompt: before, Resent: resent, ExtraCost: extra,
		IdleSeconds: int64(cur.Timestamp.Sub(prev.Timestamp).Seconds()),
	})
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
