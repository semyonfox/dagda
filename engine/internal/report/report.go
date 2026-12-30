package report

import (
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/plans"
	"github.com/semyonfox/dagda/engine/internal/pricing"
)

type Granularity string

const (
	Hourly  Granularity = "hour"
	Daily   Granularity = "day"
	Weekly  Granularity = "week"
	Monthly Granularity = "month"
)

// empty fields mean no filter
type Filter struct {
	From     string
	To       string
	Agents   []string
	Models   []string
	Projects []string
	// Sessions match a session id by prefix, so a copied short id is enough
	Sessions  []string
	Subagents string
}

func (f *Filter) match(t *model.Record) bool {
	if len(f.Agents) > 0 && !containsFold(f.Agents, string(t.Agent)) {
		return false
	}
	if len(f.Sessions) > 0 {
		id := strings.ToLower(t.SessionID)
		if id == "" || !slices.ContainsFunc(f.Sessions, func(s string) bool { return strings.HasPrefix(id, s) }) {
			return false
		}
	}
	switch f.Subagents {
	case "only":
		if !t.Subagent {
			return false
		}
	case "exclude":
		if t.Subagent {
			return false
		}
	}
	return true
}

func (f *Filter) inRange(day string) bool {
	if f.From == "" && f.To == "" {
		return true
	}
	return day != "" && day >= f.From && (f.To == "" || day <= f.To)
}

type Totals struct {
	RetainedRecords  int         `json:"retained_records,omitempty"`
	AggregateRecords int         `json:"aggregate_records,omitempty"`
	AggregateTokens  int64       `json:"aggregate_tokens,omitempty"`
	HeuristicRecords int         `json:"heuristic_records,omitempty"`
	Usage            model.Usage `json:"usage"`
	Cost             float64     `json:"cost"`
	Turns            int         `json:"turns"`
	Sessions         int         `json:"sessions"`

	// exclude usage without a verified rate and report how much was left out
	UnpricedTurns   int                `json:"unpriced_turns"`
	UnpricedModels  []string           `json:"unpriced_models,omitempty"`
	UnpricedReasons []string           `json:"unpriced_reasons,omitempty"`
	CreditsByAgent  map[string]float64 `json:"credits_by_agent,omitempty"`

	// StaleRatedTurns counts calls priced with a rate that took effect after
	// the call happened.
	StaleRatedTurns int     `json:"stale_rated_turns"`
	StaleRatedCost  float64 `json:"stale_rated_cost"`

	// the split shows billing routes while every figure remains in API list value
	CostByBilling map[string]float64 `json:"cost_by_billing,omitempty"`
}

type Bucket struct {
	AggregateRecords int    `json:"aggregate_records,omitempty"`
	HeuristicRecords int    `json:"heuristic_records,omitempty"`
	Key              string `json:"key"`
	// Label is the collision-safe terminal name for a project bucket. Key stays
	// the stable machine-facing group identity.
	Label string `json:"label,omitempty"`
	// Title is the session's name in the host that ran it, such as T3 Code
	Title        string      `json:"title,omitempty"`
	ProjectPaths []string    `json:"project_paths,omitempty"`
	Usage        model.Usage `json:"usage"`
	Cost         float64     `json:"cost"`
	Turns        int         `json:"turns"`
	Sessions     int         `json:"sessions"`
	Unpriced     int         `json:"unpriced,omitempty"`
	FirstUsed    string      `json:"first_used,omitempty"`
	LastUsed     string      `json:"last_used,omitempty"`
	Models       []string    `json:"models,omitempty"`
	// CostByAgent splits the priced cost by agent, so a day can be drawn as
	// one segment per agent without re-running the report grouped that way.
	CostByAgent map[string]float64 `json:"cost_by_agent,omitempty"`
	Breakdown   []Bucket           `json:"breakdown,omitempty"`
}

type Report struct {
	Totals           Totals            `json:"totals"`
	Series           []Bucket          `json:"series,omitempty"`
	ByAgent          []Bucket          `json:"by_agent,omitempty"`
	ByModel          []Bucket          `json:"by_model,omitempty"`
	ByProject        []Bucket          `json:"by_project,omitempty"`
	Sessions         []Bucket          `json:"sessions,omitempty"`
	ExcludedOverlaps []ExcludedOverlap `json:"excluded_overlaps,omitempty"`
	// PlanWindows are the agents' own subscription windows, attached by the CLI
	// for the summary. They come from the agents, not from the turns.
	PlanWindows []model.PlanWindow `json:"plan_windows,omitempty"`
	// Previous is the equal-length window just before this one, summary only
	Previous *Period `json:"previous_period,omitempty"`
	// RecordedPayments uses the requested window, including days without usage.
	RecordedPayments *plans.PaymentSummary `json:"recorded_payments,omitempty"`

	// WindowFrom/WindowTo bound the matched turns as local day keys, used to
	// prorate flat-rate subscriptions over exactly the period on screen.
	WindowFrom string `json:"window_from,omitempty"`
	WindowTo   string `json:"window_to,omitempty"`

	GroupBy []Dimension `json:"group_by,omitempty"`

	FilterMatches []FilterMatch `json:"filter_matches,omitempty"`

	Granularity Granularity  `json:"granularity"`
	PricingDate pricing.Date `json:"pricing_updated"`
	Duplicates  int          `json:"duplicates_dropped"`
	// Imports are set by the caller when records from other machines were
	// merged in. They are counted apart from replays within one machine.
	ImportedDuplicates int `json:"imported_duplicates_dropped,omitempty"`
	ImportedUnkeyed    int `json:"imported_unkeyed,omitempty"`
	MatchedTurns       int `json:"matched_turns"`
	ScannedTurns       int `json:"scanned_turns"`
}

type Period struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Cost   float64 `json:"cost"`
	Tokens int64   `json:"tokens"`
	Turns  int     `json:"turns"`
}

// PeriodTotals applies the same filters and summation order as BuildTables
// without constructing a second set of session and billing tables.
func PeriodTotals(turns []*model.Record, tbl *pricing.Table, f Filter, lineage model.ProjectLineage) *Period {
	var projects *projectCatalog
	if len(f.Projects) > 0 {
		projects = newProjectCatalog(turns, lineage)
	}
	sel := newSelection(turns, tbl, f, projects)
	parts := make([]counts, chunksOf(len(turns)))
	eachChunk(len(turns), func(chunk, from, to int) {
		var part counts
		sel.visit(from, to, func(in *call) {
			in.checkOverflow = true
			part.add(in)
		})
		parts[chunk] = part
	})
	var total counts
	for i := range parts {
		total.merge(&parts[i])
	}
	return &Period{From: f.From, To: f.To, Cost: total.cost, Tokens: total.usage.Total(), Turns: total.turns}
}

// PreviousWindow is the equal-length run of days ending the day before from
func PreviousWindow(from, to string) (string, string, bool) {
	a, err1 := time.Parse("2006-01-02", from)
	b, err2 := time.Parse("2006-01-02", to)
	if err1 != nil || err2 != nil || b.Before(a) {
		return "", "", false
	}
	// count calendar days, not hours, so a DST change can't shorten the window
	days := 0
	for d := a; !d.After(b); d = d.AddDate(0, 0, 1) {
		days++
	}
	end := a.AddDate(0, 0, -1)
	return end.AddDate(0, 0, -(days - 1)).Format("2006-01-02"), end.Format("2006-01-02"), true
}

// ExcludedOverlap exposes accounting evidence only, without transport endpoints
// or configuration that might contain credentials.
type ExcludedOverlap struct {
	Agent            model.Agent `json:"agent"`
	SessionID        string      `json:"session_id"`
	Model            string      `json:"model"`
	Timestamp        time.Time   `json:"timestamp"`
	Usage            model.Usage `json:"usage"`
	RuntimeAgent     model.Agent `json:"runtime_agent"`
	RuntimeSessionID string      `json:"runtime_session_id"`
	ExcludedReason   string      `json:"excluded_reason"`
}

func Build(turns []*model.Record, tbl *pricing.Table, f Filter, g Granularity, duplicates int, groupBy []Dimension) *Report {
	return BuildWithProjectLineage(turns, tbl, f, g, duplicates, groupBy, model.ProjectLineage{})
}

// Tables says which groupings a report needs, since each one costs a pass over
// every call.
type Tables struct {
	Series, Agents, Models, Projects, Sessions bool
}

var AllTables = Tables{Series: true, Agents: true, Models: true, Projects: true, Sessions: true}

func (want Tables) NeedsProjects(f Filter, groupBy []Dimension) bool {
	return want.Projects || len(f.Projects) > 0 || slices.Contains(groupBy, DimProject)
}

// the default Build never inspects machine state. callers supply verified project history here
func BuildWithProjectLineage(turns []*model.Record, tbl *pricing.Table, f Filter, g Granularity, duplicates int, groupBy []Dimension, lineage model.ProjectLineage) *Report {
	return BuildTables(AllTables, turns, tbl, f, g, duplicates, groupBy, lineage)
}

func BuildTables(want Tables, turns []*model.Record, tbl *pricing.Table, f Filter, g Granularity, duplicates int, groupBy []Dimension, lineage model.ProjectLineage) *Report {
	if g == "" {
		g = Daily
	}
	rep := &Report{
		Granularity: g, PricingDate: tbl.Updated, Duplicates: duplicates,
		ScannedTurns: len(turns), GroupBy: groupBy,
	}

	var projects *projectCatalog
	if want.NeedsProjects(f, groupBy) {
		projects = newProjectCatalog(turns, lineage)
	}
	sel := newSelection(turns, tbl, f, projects)
	parts := make([]*tallies, chunksOf(len(turns)))
	eachChunk(len(turns), func(chunk, from, to int) {
		part := newTallies(want, g, groupBy)
		part.excluded = sel.visit(from, to, part.add)
		parts[chunk] = part
	})
	var all *tallies
	if len(parts) == 0 {
		all = newTallies(want, g, groupBy)
	} else {
		all = parts[0]
		for _, part := range parts[1:] {
			all.merge(part)
		}
	}
	rep.FilterMatches, rep.ExcludedOverlaps = sel.matches, all.excluded

	totals := &all.totals
	rep.MatchedTurns = totals.turns
	rep.WindowFrom, rep.WindowTo = totals.firstDay, totals.lastDay
	rep.Totals = Totals{
		RetainedRecords: all.retained,
		Usage:           totals.usage, Cost: totals.cost, Turns: totals.turns, Sessions: len(all.sessionRefs),
		UnpricedTurns: totals.unpriced, AggregateRecords: totals.aggregates, HeuristicRecords: totals.heuristic,
		AggregateTokens: all.aggregateTokens, StaleRatedTurns: all.staleTurns, StaleRatedCost: all.staleCost,
		CostByBilling: all.billing.byName(), CreditsByAgent: all.credits,
		UnpricedModels: slices.Sorted(maps.Keys(all.unpricedModels)), UnpricedReasons: slices.Sorted(maps.Keys(all.unpricedReasons)),
	}

	bySession := make(map[string]*acc, len(all.sessions))
	for id, a := range all.sessions {
		if a != nil {
			ref := all.sessionRefs[id]
			bySession[string(ref.agent)+":"+ref.id] = a
		}
	}
	rep.Series = sortedByKey(all.series.rows)
	rep.ByAgent = sortedByCost(all.byAgent.rows)
	rep.ByModel = sortedByCost(all.byModel.rows)
	rep.ByProject = sortedByCost(all.byProject.rows)
	rep.Sessions = sortedByCost(bySession)
	if projects != nil {
		projects.decorate(rep.Series, false, groupBy)
		projects.decorate(rep.ByAgent, false, groupBy)
		projects.decorate(rep.ByModel, false, groupBy)
		projects.decorate(rep.ByProject, true, groupBy)
		projects.decorate(rep.Sessions, false, groupBy)
	}
	for i, b := range rep.Sessions {
		agent, id, _ := strings.Cut(b.Key, ":")
		rep.Sessions[i].Title = lineage.SessionTitles[model.ProjectSession{Agent: model.Agent(agent), SessionID: id}]
	}
	// Re-sort now that labels exist, so equal-cost projects order by what the
	// reader actually sees rather than by their full path.
	slices.SortFunc(rep.ByProject, compareBuckets)
	return rep
}

type runtimeSource struct {
	agent   model.Agent
	session string
}

type selection struct {
	turns    []*model.Record
	tbl      *pricing.Table
	filter   Filter
	models   map[string]bool
	projects *projectCatalog
	matches  []FilterMatch
	// native lists sessions kept by the filters that a wrapper could repeat
	native func() map[runtimeSource]bool
}

func newSelection(turns []*model.Record, tbl *pricing.Table, f Filter, projects *projectCatalog) *selection {
	sel := &selection{turns: turns, tbl: tbl, projects: projects}
	var projectMatches, modelMatches []FilterMatch
	if projects != nil {
		projectMatches = projects.resolveProjects(f.Projects)
	}
	if len(f.Sessions) > 0 {
		f.Sessions = slices.Clone(f.Sessions)
		for i, id := range f.Sessions {
			f.Sessions[i] = strings.ToLower(id)
		}
	}
	sel.models, modelMatches = resolveModels(f.Models, turns, tbl)
	sel.filter = f
	sel.matches = append(projectMatches, modelMatches...)
	sel.native = sync.OnceValue(sel.nativeSessions)
	return sel
}

// only a wrapper that made it through the filters needs this second
// pass. The native session can be anywhere, including in a later chunk
func (s *selection) nativeSessions() map[runtimeSource]bool {
	linked := map[model.Agent]bool{}
	for _, t := range s.turns {
		if t.RuntimeAgent != "" && t.RuntimeSessionID != "" {
			linked[t.RuntimeAgent] = true
		}
	}
	native := map[runtimeSource]bool{}
	pricer := cost.NewPricer(s.tbl)
	var days dayNames
	for i, t := range s.turns {
		if !linked[t.Agent] || t.SessionID == "" || t.RuntimeSessionID != "" || t.Usage.IsZero() || t.ExcludedReason != "" {
			continue
		}
		if !s.filter.inRange(days.of(t.Timestamp)) {
			continue
		}
		if s.projects.at(i).excluded || !s.filter.match(t) {
			continue
		}
		if s.models == nil || s.models[t.Model] || s.models[pricer.Of(t).Model] {
			native[runtimeSource{t.Agent, t.SessionID}] = true
		}
	}
	return native
}

// chunkSize is how many calls are worked on together. It doesn't depend on the
// machine, so sums come out the same however many cores there are.
const chunkSize = 4096

func chunksOf(n int) int { return (n + chunkSize - 1) / chunkSize }

func eachChunk(n int, do func(chunk, from, to int)) {
	if n > 0 && n <= chunkSize {
		do(0, 0, n)
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	limit := chunksOf(n)
	work := func() {
		for {
			chunk := int(next.Add(1)) - 1
			if chunk >= limit {
				return
			}
			do(chunk, chunk*chunkSize, min((chunk+1)*chunkSize, n))
		}
	}
	for range min(runtime.GOMAXPROCS(0), limit) - 1 {
		wg.Go(work)
	}
	work()
	wg.Wait()
}

// visit passes on every call in a range that the filters keep. Each is priced
// and has its project resolved to the canonical family key. Overlapping runtime
// records are left out and returned for audit. A call is reused once add
// returns.
func (s *selection) visit(from, to int, add func(*call)) (excluded []ExcludedOverlap) {
	pricer := cost.NewPricer(s.tbl)
	var in call
	f := &s.filter
	filterTurns := len(f.Agents) > 0 || len(f.Sessions) > 0 || f.Subagents != ""
	for n := from; n < to; n++ {
		t := s.turns[n]
		day := in.periods.of(t.Timestamp)
		if !f.inRange(day) {
			continue
		}
		if filterTurns && !f.match(t) {
			continue
		}
		if s.projects != nil {
			project := s.projects.at(n)
			if project.excluded {
				continue
			}
			in.project, in.rawProject = project.key, project.raw
		}
		in.turn, in.cost, in.day = t, pricer.Of(t), day
		in.tokens, in.session = 0, -1
		if s.models != nil && !s.models[t.Model] && !s.models[in.cost.Model] {
			continue
		}
		reason := t.ExcludedReason
		if t.RuntimeAgent != "" && t.RuntimeSessionID != "" {
			overlapReason := runtimeOverlapReason(t)
			if reason == "" || reason == overlapReason {
				reason = ""
				if s.native()[runtimeSource{t.RuntimeAgent, t.RuntimeSessionID}] {
					reason = overlapReason
				}
			}
		}
		if reason != "" {
			excluded = append(excluded, overlap(in.turn, reason))
			continue
		}
		add(&in)
	}
	return excluded
}

func (s *selection) each(visit func(*call)) { s.visit(0, len(s.turns), visit) }

func overlap(t *model.Record, reason string) ExcludedOverlap {
	return ExcludedOverlap{
		Agent: t.Agent, SessionID: t.SessionID, Model: t.Model, Timestamp: t.Timestamp,
		Usage: t.Usage, RuntimeAgent: t.RuntimeAgent, RuntimeSessionID: t.RuntimeSessionID, ExcludedReason: reason,
	}
}

// dayNames remembers the last day asked for, since calls come in time order.
type dayNames struct {
	name           string
	from, until    int64
	week, hourName string
	hour           int
}

func (d *dayNames) of(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	if at := t.Unix(); d.name == "" || at < d.from || at >= d.until {
		var day pricing.Date
		day, d.from, d.until = pricing.LocalDay(t)
		d.name = formatYMD(day.Y, day.M, day.D)
		d.week, d.hourName = "", ""
	}
	return d.name
}

func runtimeOverlapReason(t *model.Record) string {
	return string(t.Agent) + " record overlaps its explicitly linked " + string(t.RuntimeAgent) + " session; native history counted, mirrored or mixed usage excluded without guessing a residual"
}

func displayModel(t *model.Record, resolved string) string {
	if resolved != "" {
		return resolved
	}
	if t.Model != "" {
		return t.Model
	}
	return string(t.Agent) + " (unknown model)"
}

// one call is reused throughout a chunk. Its calendar keys can serve both
// the main series and every nested breakdown.
func (in *call) period(g Granularity) string {
	if in.day == "" {
		return "(undated)"
	}
	d := &in.periods
	switch g {
	case Hourly:
		local := in.turn.Timestamp.Local()
		h := local.Hour()
		// on the second occurrence of a local hour, retain the UTC offset
		if prev := local.Add(-time.Hour); prev.Hour() == h && CalendarDay(prev) == CalendarDay(local) {
			return local.Format("2006-01-02 15:00 -07:00")
		}
		if d.hourName == "" || d.hour != h {
			d.hour = h
			d.hourName = local.Format("2006-01-02 15:00")
		}
		return d.hourName
	case Monthly:
		return in.day[:len(in.day)-3]
	case Weekly:
		if d.week == "" {
			local := in.turn.Timestamp.Local()
			wd := (int(local.Weekday()) + 6) % 7
			d.week = CalendarDay(local).AddDate(0, 0, -wd).Format("2006-01-02")
		}
		return d.week
	}
	return in.day
}

// CalendarDay is midnight UTC on t's own date. Step days from it, because local
// midnight doesn't exist where DST starts at midnight.
func CalendarDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func formatYMD(y, m, d int) string {
	if y >= 0 && y <= 9999 {
		buf := [10]byte{
			byte('0' + y/1000), byte('0' + (y/100)%10), byte('0' + (y/10)%10), byte('0' + y%10), '-',
			byte('0' + m/10), byte('0' + m%10), '-', byte('0' + d/10), byte('0' + d%10),
		}
		return string(buf[:])
	}
	return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

func dayKey(ts time.Time) string {
	if ts.IsZero() {
		return ""
	}
	y, m, d := ts.Local().Date()
	return formatYMD(y, int(m), d)
}

func containsFold(list []string, v string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, v) })
}

func matchProject(list []string, raw, key string) bool {
	if raw == "" && (key == "" || key == "(unknown)") {
		return false
	}
	normalized := normalizeProjectPath(raw)
	base := projectBaseLabel(normalized, "")
	familyBase := projectBaseLabel(key, "")
	for _, x := range list {
		query := normalizeProjectPath(x)
		if strings.EqualFold(x, raw) ||
			strings.EqualFold(query, normalized) ||
			strings.EqualFold(query, key) ||
			strings.EqualFold(x, base) ||
			strings.EqualFold(x, familyBase) {
			return true
		}
	}
	return false
}

func (c *projectCatalog) decorate(rows []Bucket, topLevelProject bool, dims []Dimension) {
	for i := range rows {
		c.decorateBucket(&rows[i], topLevelProject, dims, 0)
	}
}

func (c *projectCatalog) decorateBucket(b *Bucket, topLevelProject bool, dims []Dimension, depth int) {
	if topLevelProject || (depth > 0 && depth <= len(dims) && dims[depth-1] == DimProject) {
		b.Label = c.label(b.Key)
	}
	for i := range b.Breakdown {
		c.decorateBucket(&b.Breakdown[i], false, dims, depth+1)
	}
}
