package ingest

import (
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// A second observation can expose an aggregate alongside its components,
// even though each reader already reconciled its own files
func (r *Result) reconcileHistory() {
	type group struct {
		snapshots []*model.Record
		residual  *model.Record
		requests  []model.Turn
	}
	if stale := replacedRecords(slices.Values(r.Turns)); len(stale) > 0 {
		r.Turns = slices.DeleteFunc(r.Turns, func(t *model.Record) bool { return stale[t] })
	}
	var covered map[string]bool
	var shutdown map[string]*group
	for _, t := range r.Turns {
		switch t.Agent {
		case model.AgentGrok:
			if t.Coverage == nil {
				continue
			}
			if covered == nil {
				covered = map[string]bool{}
			}
			for _, key := range t.Coverage.Included {
				covered[key] = true
			}
		case model.AgentCopilot:
			if !strings.HasPrefix(t.Key, "copilot-shutdown") {
				continue
			}
			if shutdown == nil {
				shutdown = map[string]*group{}
			}
			k := copilotSessionModelKey(t.SessionID, t.Model)
			g := shutdown[k]
			if g == nil {
				g = new(group)
				shutdown[k] = g
			}
			if strings.HasPrefix(t.Key, "copilot-shutdown-residual|") {
				g.residual = t
			} else {
				g.snapshots = append(g.snapshots, t)
			}
		}
	}
	if len(covered) > 0 {
		r.Turns = slices.DeleteFunc(r.Turns, func(t *model.Record) bool { return t.Agent == model.AgentGrok && covered[t.Key] })
	}
	if len(shutdown) == 0 {
		return
	}
	for _, t := range r.Turns {
		if t.Agent == model.AgentCopilot && !t.Aggregate && (strings.HasPrefix(t.Key, "copilot-store|") || strings.HasPrefix(t.Key, "copilot-event|")) {
			if g := shutdown[copilotSessionModelKey(t.SessionID, t.Model)]; g != nil {
				g.requests = append(g.requests, t.Turn())
			}
		}
	}
	drop := map[*model.Record]bool{}
	for _, g := range shutdown {
		if len(g.requests) == 0 {
			continue
		}
		latest := g.residual
		var snapshots []model.Turn
		if n := len(g.snapshots); n != 0 && (latest == nil || g.snapshots[n-1].Timestamp.After(latest.Timestamp)) {
			latest = g.snapshots[n-1]
			for _, t := range g.snapshots {
				snapshots = append(snapshots, t.Turn())
			}
		} else if latest != nil && latest.Coverage != nil && latest.Coverage.Shutdown != nil {
			row := latest.Turn()
			row.Usage = *latest.Coverage.Shutdown
			snapshots = []model.Turn{row}
		} else {
			continue
		}
		// one form can already leave out requests that the other counts
		requests := slices.DeleteFunc(g.requests, func(t model.Turn) bool {
			return slices.ContainsFunc(snapshots, func(s model.Turn) bool { return s.Coverage != nil && slices.Contains(s.Coverage.Included, t.Key) })
		})
		exact, ok := copilotUsageThrough(requests, latest.Timestamp)
		if !ok || exact.IsZero() && (g.residual == nil || len(g.snapshots) == 0) {
			continue
		}
		residual, err := copilotShutdownResidual(latest.SessionID, latest.Model, exact, snapshots)
		if err != nil {
			r.Errors = append(r.Errors, err)
		}
		for _, t := range g.snapshots {
			drop[t] = true
		}
		if g.residual != nil {
			drop[g.residual] = true
		}
		if residual != nil {
			latest.Set(residual)
			delete(drop, latest)
		}
	}
	if len(drop) > 0 {
		r.Turns = slices.DeleteFunc(r.Turns, func(t *model.Record) bool { return drop[t] })
	}
}

// some readers fall back to a total until the individual calls turn up, or
// back to the total once their log is gone. After one scan saw each form,
// only one of them can count
func replacedRecords(turns iter.Seq[*model.Record]) map[*model.Record]bool {
	type pair struct {
		totals, parts []*model.Record
		since         time.Time
	}
	type session struct {
		agent model.Agent
		id    string
	}
	groups := map[session]*pair{}
	var sides []*model.Record
	for t := range turns {
		var total, part bool
		id := t.SessionID
		switch t.Agent {
		case model.AgentClaude:
			if t.Coverage != nil && t.Coverage.Copy {
				sides = append(sides, t)
			}
			continue
		case model.AgentHermes:
			total = strings.HasPrefix(t.Key, "hermes-aggregate|") && strings.HasSuffix(t.Key, `,""]`)
			part = strings.HasPrefix(t.Key, "hermes-call|") || strings.HasSuffix(t.Key, `,""]|reasoning`)
			id = identityKey("", t.SessionID, t.Model, t.Provider)
		case model.AgentCopilot:
			total = strings.HasPrefix(t.Key, "copilot-otel|")
			part = !total
		case "cline-cli":
			total = strings.HasSuffix(t.Key, "|rollup")
			part = !total
		case model.AgentGrok:
			total = strings.HasPrefix(t.Key, "grok-legacy|")
			part = strings.HasPrefix(t.Key, "grok-usage-model|")
		case "zed":
			// a live thread carries its whole account, so compare that
			// with what was saved from an earlier version of it
			total, part = t.Retained, !t.Retained
		}
		if !total && !part {
			continue
		}
		g := groups[session{t.Agent, id}]
		if g == nil {
			g = new(pair)
			groups[session{t.Agent, id}] = g
		}
		if total {
			g.totals = append(g.totals, t)
			continue
		}
		g.parts = append(g.parts, t)
		if g.since.IsZero() || t.Timestamp.Before(g.since) {
			g.since = t.Timestamp
		}
	}
	var stale map[*model.Record]bool
	drop := func(turns ...*model.Record) {
		if stale == nil {
			stale = map[*model.Record]bool{}
		}
		for _, t := range turns {
			stale[t] = true
		}
	}
	for _, g := range groups {
		if len(g.totals) == 0 || len(g.parts) == 0 {
			continue
		}
		switch g.totals[0].Agent {
		case model.AgentHermes:
			// calls only give way to a total that has grown past them
			totals, parts := usageOf(g.totals), usageOf(g.parts)
			if coversUsage(parts, totals) {
				drop(g.totals...)
			} else if coversUsage(totals, parts) {
				drop(g.parts...)
			}
		case "zed":
			if coversUsage(usageOf(g.parts), usageOf(g.totals)) {
				drop(g.totals...)
			}
		case model.AgentGrok:
			// the newer ledger can start partway through a session. The two
			// stamp the end of a turn separately
			for _, t := range g.totals {
				if !t.Timestamp.IsZero() && !t.Timestamp.Before(g.since.Add(-5*time.Second)) ||
					slices.ContainsFunc(g.parts, func(p *model.Record) bool { return p.Usage.Total() == t.Usage.Total() && p.Model == t.Model }) {
					drop(t)
				}
			}
		default:
			drop(g.totals...)
		}
	}
	if len(sides) == 0 {
		return stale
	}
	originals := make(map[claudeReply]bool, len(sides))
	for _, t := range sides {
		originals[replyOf(t)] = false
	}
	for t := range turns {
		if t.Agent == model.AgentClaude && !t.Subagent && (t.Coverage == nil || !t.Coverage.Copy) {
			if _, ok := originals[replyOf(t)]; ok {
				originals[replyOf(t)] = true
			}
		}
	}
	for _, t := range sides {
		if r := replyOf(t); r.message != "" && originals[r] {
			drop(t)
		}
	}
	return stale
}

func usageOf(turns []*model.Record) (sum model.Usage) {
	for _, t := range turns {
		sum.Input += t.Usage.Input
		sum.Output += t.Usage.Output
		sum.CacheRead += t.Usage.CacheRead
		sum.CacheWrite += t.Usage.CacheWrite
	}
	return sum
}

func coversUsage(a, b model.Usage) bool {
	return a.Input >= b.Input && a.Output >= b.Output && a.CacheRead >= b.CacheRead && a.CacheWrite >= b.CacheWrite
}
