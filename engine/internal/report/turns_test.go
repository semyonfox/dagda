package report

import (
	"math"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func TestTurnsFindsCacheMisses(t *testing.T) {
	table := &pricing.Table{Updated: pricing.MustParseDate("2026-09-01"), Models: map[string]*pricing.Model{
		"m": {ID: "m", Rates: []pricing.Rate{{From: pricing.MustParseDate("2026-01-01"), In: 3, Out: 15, CacheRead: 0.3, CacheWrite: 3.75}}},
	}}
	at := func(min int) time.Time { return time.Date(2026, 9, 1, 10, min, 0, 0, time.UTC) }
	call := func(key, agent, session string, min int, u model.Usage) *model.Turn {
		return &model.Turn{Key: key, Agent: model.Agent(agent), SessionID: session, Model: "m", Timestamp: at(min), Usage: u}
	}
	sub := call("sub", "claude", "s1", 5, model.Usage{Input: 500})
	sub.Subagent = true
	turns := []*model.Turn{
		call("t1", "claude", "s1", 0, model.Usage{Input: 100, CacheWrite: 100_000, Output: 1000}),
		call("t2", "claude", "s1", 1, model.Usage{Input: 100, CacheRead: 100_100, CacheWrite: 2000}),
		sub,
		// nine idle minutes later the whole prefix is written again
		call("t3", "claude", "s1", 10, model.Usage{Input: 100, CacheWrite: 103_000}),
		// compaction shrinks the prompt, which is not a miss
		call("t4", "claude", "s1", 11, model.Usage{Input: 100, CacheWrite: 20_000}),
		call("c1", "codex", "s2", 0, model.Usage{Input: 50_000}),
		call("c2", "codex", "s2", 1, model.Usage{Input: 5000, CacheRead: 50_000}),
		call("c3", "codex", "s2", 21, model.Usage{Input: 60_000}),
	}
	got := Turns(recordsOf(turns), table, Filter{}, model.ProjectLineage{}, 0)

	// worked by hand: t3 re-sent 102,200 tokens (t2's whole prompt) as cache
	// writes, 102,200 * (3.75 - 0.3) / 1M = $0.35259. c3 re-sent c2's 55,000
	// as plain input, 55,000 * (3 - 0.3) / 1M = $0.1485
	if got.MissCount != 2 || len(got.CacheMisses) != 2 {
		t.Fatalf("misses = %+v", got.CacheMisses)
	}
	first, second := got.CacheMisses[0], got.CacheMisses[1]
	if first.SessionID != "s1" || first.Resent != 102_200 || !near(first.ExtraCost, 0.35259) || first.IdleSeconds != 540 {
		t.Errorf("claude miss = %+v", first)
	}
	if second.SessionID != "s2" || second.Resent != 55_000 || !near(second.ExtraCost, 0.1485) || second.IdleSeconds != 1200 {
		t.Errorf("codex miss = %+v", second)
	}
	if !near(got.MissExtraCost, 0.50109) {
		t.Errorf("extra cost = %v", got.MissExtraCost)
	}
	// t1 is 300 + 375,000 + 15,000 micro-dollars = $0.3903, ahead of t3's
	// 300 + 386,250 = $0.38655
	if len(got.Expensive) != 8 || !got.Expensive[0].Timestamp.Equal(at(0)) || !near(got.Expensive[0].Cost, 0.3903) || !near(got.Expensive[1].Cost, 0.38655) {
		t.Errorf("expensive = %+v", got.Expensive[:2])
	}
	capped := Turns(recordsOf(turns), table, Filter{}, model.ProjectLineage{}, 1)
	if len(capped.Expensive) != 1 || !near(capped.Expensive[0].Cost, 0.3903) ||
		len(capped.CacheMisses) != 1 || capped.MissCount != 2 || !near(capped.MissExtraCost, 0.50109) {
		t.Errorf("a limit must cap the lists but not the totals: %+v", capped)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }
