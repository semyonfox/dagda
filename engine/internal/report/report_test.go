package report

import (
	"strconv"
	"testing"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

func tbl() *pricing.Table {
	return &pricing.Table{
		Updated: pricing.MustParseDate("2026-08-27"),
		Models: map[string]*pricing.Model{
			"cheap": {ID: "cheap", Rates: []pricing.Rate{{From: pricing.MustParseDate("2026-01-01"), Out: 1}}},
			"dear":  {ID: "dear", Rates: []pricing.Rate{{From: pricing.MustParseDate("2026-01-01"), Out: 100}}},
		},
		ByProvider: map[string]*pricing.Model{},
		Aliases:    map[string]string{},
	}
}

func turn(id, m, project string, ts time.Time, out int64) *model.Turn {
	return &model.Turn{
		Key: id, SessionID: "sess", Agent: model.AgentClaude,
		Timestamp: ts, Model: m, Project: project,
		Usage: model.Usage{Output: out},
	}
}

func local(y int, mo time.Month, d, h, mi int) time.Time {
	return time.Date(y, mo, d, h, mi, 0, 0, time.Local)
}

func find(rows []Bucket, key string) (Bucket, bool) {
	for _, r := range rows {
		if r.Key == key {
			return r, true
		}
	}
	return Bucket{}, false
}

// session-level bucketing would assign all calls to the last day
func TestSessionSpanningMidnightSplitsAcrossDays(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 1, 23, 50), 1_000_000),
		turn("b", "cheap", "/p", local(2026, 8, 2, 0, 10), 3_000_000),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil)

	d1, ok1 := find(rep.Series, "2026-08-01")
	d2, ok2 := find(rep.Series, "2026-08-02")
	if !ok1 || !ok2 {
		t.Fatalf("expected both days, got %v", rep.Series)
	}
	if d1.Usage.Output != 1_000_000 || d2.Usage.Output != 3_000_000 {
		t.Errorf("split = %d/%d, want 1000000/3000000", d1.Usage.Output, d2.Usage.Output)
	}
}

// Day keys are LOCAL days. Formatting a local midnight through UTC rolls it
// back a day for anyone east of Greenwich.
func TestDayBucketsAreLocal(t *testing.T) {
	ts := local(2026, 8, 2, 0, 30)
	rep := Build(recordsOf([]*model.Turn{turn("a", "cheap", "/p", ts, 1)}), tbl(), Filter{}, Daily, 0, nil)
	if got := rep.Series[0].Key; got != "2026-08-02" {
		t.Errorf("bucket = %q, want 2026-08-02 (local)", got)
	}
}

func TestPerTurnModelAttribution(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1_000_000),
		turn("b", "dear", "/p", local(2026, 8, 1, 11, 0), 1_000_000),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil)
	if rep.Totals.Cost != 101 {
		t.Errorf("cost = %v, want 101 (1 + 100, not 2 or 200)", rep.Totals.Cost)
	}
	cheap, _ := find(rep.ByModel, "cheap")
	dear, _ := find(rep.ByModel, "dear")
	if cheap.Cost != 1 || dear.Cost != 100 {
		t.Errorf("per-model = %v/%v, want 1/100", cheap.Cost, dear.Cost)
	}
}

func TestAliasGroupsUsageUnderCanonicalModel(t *testing.T) {
	table := tbl()
	table.Aliases["masked-model"] = "cheap"
	rep := Build(recordsOf([]*model.Turn{
		turn("a", "masked-model", "/p", local(2026, 8, 1, 10, 0), 1_000_000),
	}), table, Filter{Models: []string{"cheap"}}, Daily, 0, nil)
	if len(rep.ByModel) != 1 || rep.ByModel[0].Key != "cheap" {
		t.Fatalf("model rows = %+v, want canonical cheap", rep.ByModel)
	}
	if rep.MatchedTurns != 1 || rep.ByModel[0].Cost != 1 {
		t.Errorf("alias report = %+v, want one $1 turn", rep)
	}
}

func TestModelFilter(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1_000_000),
		turn("b", "dear", "/p", local(2026, 8, 1, 11, 0), 1_000_000),
	}
	for query, how := range map[string]string{"dear": "exact", "DEA": "contains", "deer": "typo"} {
		rep := Build(recordsOf(turns), tbl(), Filter{Models: []string{query}}, Daily, 0, nil)
		if rep.MatchedTurns != 1 || rep.Totals.Cost != 100 || rep.FilterMatches[0].How != how {
			t.Errorf("%q: matched=%d cost=%v via %+v, want 1/100 via %s", query, rep.MatchedTurns, rep.Totals.Cost, rep.FilterMatches, how)
		}
	}
}

func TestModelRowsCarryFirstAndLastUsedDay(t *testing.T) {
	undated := turn("c", "cheap", "/p", time.Time{}, 1)
	turns := []*model.Turn{
		turn("b", "cheap", "/p", local(2026, 8, 3, 23, 30), 1),
		turn("a", "cheap", "/p", local(2026, 8, 1, 0, 15), 1),
		undated,
	}
	row, ok := find(Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil).ByModel, "cheap")
	if !ok || row.FirstUsed != "2026-08-01" || row.LastUsed != "2026-08-03" {
		t.Errorf("cheap row = %+v, want first 2026-08-01 last 2026-08-03", row)
	}
}

func TestSessionFilterMatchesIDPrefix(t *testing.T) {
	a := turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1)
	a.SessionID = "5e2c0a91-7b3d"
	b := turn("b", "cheap", "/p", local(2026, 8, 1, 11, 0), 1)
	b.SessionID = "5e2d44f0-1c8a"
	if got := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{Sessions: []string{"5E2C0A"}}, Daily, 0, nil).MatchedTurns; got != 1 {
		t.Errorf("session prefix matched %d turns, want 1", got)
	}
}

func TestProjectFilterMatchesBasename(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/home/u/code/alpha", local(2026, 8, 1, 10, 0), 1_000_000),
		turn("b", "cheap", "/home/u/code/beta", local(2026, 8, 1, 11, 0), 2_000_000),
	}
	for _, q := range []string{"alpha", "/home/u/code/alpha"} {
		rep := Build(recordsOf(turns), tbl(), Filter{Projects: []string{q}}, Daily, 0, nil)
		if rep.MatchedTurns != 1 {
			t.Errorf("query %q matched %d turns, want 1", q, rep.MatchedTurns)
		}
	}
}

func TestDateRangeFilterIsInclusive(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1),
		turn("b", "cheap", "/p", local(2026, 8, 2, 10, 0), 1),
		turn("c", "cheap", "/p", local(2026, 8, 3, 10, 0), 1),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{From: "2026-08-02", To: "2026-08-03"}, Daily, 0, nil)
	if rep.MatchedTurns != 2 {
		t.Errorf("matched %d turns, want 2 (bounds inclusive)", rep.MatchedTurns)
	}
}

func TestSubagentFilter(t *testing.T) {
	a := turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1_000_000)
	b := turn("b", "cheap", "/p", local(2026, 8, 1, 11, 0), 2_000_000)
	b.Subagent = true
	turns := []*model.Turn{a, b}

	for mode, want := range map[string]int{"include": 2, "only": 1, "exclude": 1} {
		rep := Build(recordsOf(turns), tbl(), Filter{Subagents: mode}, Daily, 0, nil)
		if rep.MatchedTurns != want {
			t.Errorf("--subagents %s matched %d, want %d", mode, rep.MatchedTurns, want)
		}
	}
}

func TestUnpricedUsageIsExcludedAndReported(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1_000_000),
		turn("b", "mystery-model", "/p", local(2026, 8, 1, 11, 0), 50_000_000),
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, nil)
	if rep.Totals.Cost != 1 {
		t.Errorf("cost = %v, want 1 (unpriced usage must not be estimated)", rep.Totals.Cost)
	}
	if rep.Totals.UnpricedTurns != 1 {
		t.Errorf("unpriced turns = %d, want 1", rep.Totals.UnpricedTurns)
	}
	if len(rep.Totals.UnpricedModels) != 1 || rep.Totals.UnpricedModels[0] != "mystery-model" {
		t.Errorf("unpriced models = %v, want [mystery-model]", rep.Totals.UnpricedModels)
	}
}

func TestMonthlyAndWeeklyBuckets(t *testing.T) {
	turns := []*model.Turn{
		turn("a", "cheap", "/p", local(2026, 8, 3, 10, 0), 1), // Monday
		turn("b", "cheap", "/p", local(2026, 8, 6, 10, 0), 1), // Thursday, same week
		turn("c", "cheap", "/p", local(2026, 9, 1, 10, 0), 1),
	}
	monthly := Build(recordsOf(turns), tbl(), Filter{}, Monthly, 0, nil)
	if len(monthly.Series) != 2 {
		t.Errorf("monthly buckets = %d, want 2", len(monthly.Series))
	}
	weekly := Build(recordsOf(turns), tbl(), Filter{}, Weekly, 0, nil)
	if _, ok := find(weekly.Series, "2026-08-03"); !ok {
		t.Errorf("weekly buckets %v missing the Monday anchor 2026-08-03", weekly.Series)
	}
}

func TestRateChangeAppliesAcrossTheBoundary(t *testing.T) {
	table := tbl()
	table.Models["swings"] = &pricing.Model{ID: "swings", Rates: []pricing.Rate{
		{From: pricing.MustParseDate("2026-01-01"), Out: 100},
		{From: pricing.MustParseDate("2026-08-15"), Out: 20},
	}}

	turns := []*model.Turn{
		turn("a", "swings", "/p", local(2026, 8, 14, 12, 0), 1_000_000),
		turn("b", "swings", "/p", local(2026, 8, 15, 12, 0), 1_000_000),
		turn("c", "swings", "/p", local(2026, 8, 20, 12, 0), 1_000_000),
	}
	rep := Build(recordsOf(turns), table, Filter{}, Daily, 0, nil)

	want := map[string]float64{"2026-08-14": 100, "2026-08-15": 20, "2026-08-20": 20}
	for day, expect := range want {
		b, ok := find(rep.Series, day)
		if !ok {
			t.Fatalf("missing bucket %s", day)
		}
		if b.Cost != expect {
			t.Errorf("%s cost = %v, want %v (rate in force that day)", day, b.Cost, expect)
		}
	}
	if rep.Totals.Cost != 140 {
		t.Errorf("total = %v, want 140 (100 + 20 + 20, not 3x either rate)", rep.Totals.Cost)
	}
}

func TestGroupByNestsDimensions(t *testing.T) {
	a := turn("a", "cheap", "/p", local(2026, 8, 1, 10, 0), 1_000_000)
	a.Agent = model.AgentClaude
	b := turn("b", "dear", "/p", local(2026, 8, 1, 11, 0), 1_000_000)
	b.Agent = model.AgentCodex

	rep := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{}, Daily, 0,
		[]Dimension{DimAgent, DimModel})

	day, ok := find(rep.Series, "2026-08-01")
	if !ok || len(day.Breakdown) != 2 {
		t.Fatalf("day breakdown = %+v, want two agents", day.Breakdown)
	}
	for _, agentBucket := range day.Breakdown {
		if len(agentBucket.Breakdown) != 1 {
			t.Errorf("agent %s has %d model rows, want 1", agentBucket.Key, len(agentBucket.Breakdown))
		}
	}

	byModel := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{}, Daily, 0, []Dimension{DimModel, DimAgent})
	if len(byModel.Series) != 1 || len(byModel.Series[0].Breakdown) != 2 {
		t.Fatalf("want two models on one day, got %+v", byModel.Series)
	}
	for _, row := range byModel.Series[0].Breakdown {
		if len(row.Breakdown) != 1 {
			t.Fatalf("model %s has %d agent rows", row.Key, len(row.Breakdown))
		}
		agent := row.Breakdown[0]
		if len(agent.Models) != 1 || agent.Models[0] != row.Key || agent.CostByAgent[agent.Key] != row.Cost {
			t.Errorf("model %q and its cost missing from %+v", row.Key, agent)
		}
	}
}

func TestParseDimensionsRejectsTypos(t *testing.T) {
	if _, err := ParseDimensions("agent,modle"); err == nil {
		t.Error("a misspelt dimension was accepted")
	}
	dims, err := ParseDimensions(" agent , model ")
	if err != nil || len(dims) != 2 || dims[0] != DimAgent || dims[1] != DimModel {
		t.Errorf("ParseDimensions = %v, %v", dims, err)
	}
}

func TestParseDimensionsNoneMeansFlat(t *testing.T) {
	for _, spec := range []string{"none", "flat", "None"} {
		dims, err := ParseDimensions(spec)
		if err != nil || len(dims) != 0 {
			t.Errorf("ParseDimensions(%q) = %v, %v; want no dimensions", spec, dims, err)
		}
	}
}

func TestSessionIdentityIncludesAgent(t *testing.T) {
	a := turn("a", "cheap", "/p", local(2026, 8, 1, 12, 0), 1_000_000)
	b := turn("b", "cheap", "/p", local(2026, 8, 1, 13, 0), 2_000_000)
	b.Agent = model.AgentCodex
	rep := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{}, Daily, 0, nil)
	if rep.Totals.Sessions != 2 || rep.Series[0].Sessions != 2 || len(rep.Sessions) != 2 {
		t.Fatalf("different agents' sessions merged: totals=%d day=%d rows=%d", rep.Totals.Sessions, rep.Series[0].Sessions, len(rep.Sessions))
	}
	if rep.Totals.Cost != 3 || rep.Totals.Usage.Total() != 3_000_000 {
		t.Fatalf("want $3 and 3000000 tokens, got %+v", rep.Totals)
	}
}

func TestSessionsAcrossDaysAndModels(t *testing.T) {
	var turns []*model.Turn
	for i := range 4800 {
		reply := turn(strconv.Itoa(i), "cheap", "/p", local(2026, 8, 1+i/2400, 12, 0), 1)
		reply.SessionID = strconv.Itoa(i % 80)
		if (i%2400) >= 2160 && i%2 == 0 {
			reply.Model = "dear"
		}
		turns = append(turns, reply)
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Daily, 0, []Dimension{DimModel})
	if rep.Totals.Sessions != 80 || len(rep.Series) != 2 || len(rep.Sessions) != 80 {
		t.Fatalf("want 80 sessions across two days, got %d sessions in %d days", rep.Totals.Sessions, len(rep.Series))
	}
	for i, day := range rep.Series {
		if day.Sessions != 80 || len(day.Breakdown) != 2 {
			t.Fatalf("day %d: %+v", i, day)
		}
		first, next := day.Breakdown[0], day.Breakdown[1]
		if first.Key != "dear" || next.Key != "cheap" || first.Sessions != 40 || next.Sessions != 80 || first.Turns != 120 || next.Turns != 2280 {
			t.Fatalf("want 120 dear calls in 40 sessions, 2280 cheap in 80, got %+v", day)
		}
	}
}

func TestAccountingQualificationsFollowFiltersAndBuckets(t *testing.T) {
	a := turn("a", "cheap", "/p", local(2026, 9, 1, 12, 0), 1_000_000)
	a.Aggregate = true
	b := turn("b", "dear", "/p", local(2026, 9, 2, 12, 0), 2_000_000)
	b.ReplayHeuristic = true
	rep := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{}, Daily, 0, nil)
	if rep.Totals.AggregateRecords != 1 || rep.Totals.AggregateTokens != 1_000_000 || rep.Totals.HeuristicRecords != 1 || rep.Series[0].AggregateRecords != 1 || rep.Series[1].HeuristicRecords != 1 {
		t.Fatalf("missing qualifications: %+v", rep)
	}
	filtered := Build(recordsOf([]*model.Turn{a, b}), tbl(), Filter{From: "2026-09-02"}, Daily, 0, nil)
	if filtered.Totals.AggregateRecords != 0 || filtered.Totals.HeuristicRecords != 1 {
		t.Fatalf("qualifications ignored filters: %+v", filtered.Totals)
	}
}

func TestCostByAgentSplitsPricedCost(t *testing.T) {
	day := local(2026, 8, 10, 12, 0)
	claude := turn("a", "dear", "", day, 1_000_000)
	codex := turn("b", "cheap", "", day, 2_000_000)
	codex.Agent = model.AgentCodex
	unpriced := turn("c", "mystery", "", day, 500)
	unpriced.Agent = model.AgentCodex
	rep := Build(recordsOf([]*model.Turn{claude, codex, unpriced}), tbl(), Filter{}, Daily, 0, nil)
	if len(rep.Series) != 1 {
		t.Fatalf("series = %+v", rep.Series)
	}
	b := rep.Series[0]
	// dear costs 100x cheap per token and claude sent half the tokens, so claude
	// pays 50x codex; the unpriced turn adds nothing to either
	if len(b.CostByAgent) != 2 || b.CostByAgent["codex"] <= 0 || b.CostByAgent["claude"] != 50*b.CostByAgent["codex"] ||
		b.CostByAgent["claude"]+b.CostByAgent["codex"] != b.Cost {
		t.Fatalf("cost by agent = %v, total %v", b.CostByAgent, b.Cost)
	}
	m, ok := find(rep.ByModel, "dear")
	if !ok || m.CostByAgent["claude"] != m.Cost || len(m.CostByAgent) != 1 {
		t.Fatalf("model split = %v, cost %v", m.CostByAgent, m.Cost)
	}
	if u, ok := find(rep.ByModel, "mystery"); !ok || u.CostByAgent != nil {
		t.Fatalf("unpriced model should have no split: %+v", u)
	}
}

func TestPreviousWindowMatchesLength(t *testing.T) {
	for _, tc := range []struct{ from, to, wantFrom, wantTo string }{
		// 30 days back to back
		{"2026-12-01", "2026-12-30", "2026-11-01", "2026-11-30"},
		// 31 days of March reach back over a 28-day February
		{"2026-03-01", "2026-03-31", "2026-01-29", "2026-02-28"},
		{"2026-01-01", "2026-01-01", "2025-12-31", "2025-12-31"},
	} {
		from, to, ok := PreviousWindow(tc.from, tc.to)
		if !ok || from != tc.wantFrom || to != tc.wantTo {
			t.Errorf("%s..%s: got %s..%s %v, want %s..%s", tc.from, tc.to, from, to, ok, tc.wantFrom, tc.wantTo)
		}
	}
	if _, _, ok := PreviousWindow("2026-02-02", "2026-02-01"); ok {
		t.Error("a reversed window has no previous window")
	}
}

func TestHourBucketsAreLocal(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC+9", 9*3600)
	t.Cleanup(func() { time.Local = old })
	turns := []*model.Turn{
		{Key: "a", Agent: "claude", Model: "cheap", Timestamp: time.Date(2026, 9, 1, 14, 59, 0, 0, time.UTC), Usage: model.Usage{Output: 1}},
		{Key: "b", Agent: "claude", Model: "cheap", Timestamp: time.Date(2026, 9, 1, 15, 0, 0, 0, time.UTC), Usage: model.Usage{Output: 1}},
	}
	rep := Build(recordsOf(turns), tbl(), Filter{}, Hourly, 0, nil)
	// 14:59 UTC is 23:59 on the 1st in UTC+9, and 15:00 is midnight on the 2nd
	if len(rep.Series) != 2 || rep.Series[0].Key != "2026-09-01 23:00" || rep.Series[1].Key != "2026-09-02 00:00" {
		t.Fatalf("series = %+v", rep.Series)
	}
}

func recordOf(t *model.Turn) *model.Record {
	var record model.Record
	record.Set(t)
	return &record
}

func recordsOf(turns []*model.Turn) []*model.Record {
	records := make([]*model.Record, len(turns))
	for i, t := range turns {
		records[i] = recordOf(t)
	}
	return records
}
