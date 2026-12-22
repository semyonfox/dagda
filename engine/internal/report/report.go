package report

import (
	"math"
	"slices"
	"sort"
	"strings"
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

	projectsResolved bool
	exactProjects    []string
	projectKeys      map[string]bool
	modelsResolved   bool
	modelNames       map[string]bool
}

func (f Filter) match(t model.Turn, resolvedModel string, project projectRef) bool {
	if len(f.Agents) > 0 && !containsFold(f.Agents, string(t.Agent)) {
		return false
	}
	if len(f.Models) > 0 && !f.matchesModel(t.Model, resolvedModel) {
		return false
	}
	if len(f.Sessions) > 0 && !slices.ContainsFunc(f.Sessions, func(id string) bool {
		return t.SessionID != "" && strings.HasPrefix(strings.ToLower(t.SessionID), strings.ToLower(id))
	}) {
		return false
	}
	if len(f.Projects) > 0 && !f.matchesProject(t.Project, project.key) {
		return false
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
	day := dayKey(t.Timestamp)
	if (f.From != "" || f.To != "") && day == "" {
		return false
	}
	if f.From != "" && day < f.From {
		return false
	}
	if f.To != "" && day > f.To {
		return false
	}
	return true
}

type Totals struct {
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

func Build(turns []model.Turn, tbl *pricing.Table, f Filter, g Granularity, duplicates int, groupBy []Dimension) *Report {
	return BuildWithProjectLineage(turns, tbl, f, g, duplicates, groupBy, model.ProjectLineage{})
}

// the default Build never inspects machine state. callers supply verified project history here
func BuildWithProjectLineage(turns []model.Turn, tbl *pricing.Table, f Filter, g Granularity, duplicates int, groupBy []Dimension, lineage model.ProjectLineage) *Report {
	if g == "" {
		g = Daily
	}
	rep := &Report{
		Granularity: g, PricingDate: tbl.Updated, Duplicates: duplicates,
		ScannedTurns: len(turns), GroupBy: groupBy,
	}

	series := map[string]*acc{}
	byAgent := map[string]*acc{}
	byModel := map[string]*acc{}
	byProject := map[string]*acc{}
	bySession := map[string]*acc{}
	unpricedModels := map[string]struct{}{}
	unpricedReasons := map[string]struct{}{}
	totals := newAcc(nil, false)
	billing := map[string]float64{}
	dayStrings := make(map[int]string, 32)
	sessionKeys := make(map[sessionRef]string, 32)
	sel := selectTurns(turns, tbl, f, lineage, func(t model.Turn, c cost.Cost, rawProject string) {
		rep.MatchedTurns++
		if t.Credits != nil && *t.Credits >= 0 && !math.IsInf(*t.Credits, 0) && !math.IsNaN(*t.Credits) {
			if rep.Totals.CreditsByAgent == nil {
				rep.Totals.CreditsByAgent = map[string]float64{}
			}
			rep.Totals.CreditsByAgent[string(t.Agent)] += *t.Credits
		}
		if t.Aggregate {
			rep.Totals.AggregateTokens += t.Usage.Total()
		}
		var day string
		if !t.Timestamp.IsZero() {
			y, m, d := t.Timestamp.Local().Date()
			ord := y*10000 + int(m)*100 + d
			var ok bool
			if day, ok = dayStrings[ord]; !ok {
				day = formatYMD(y, int(m), d)
				dayStrings[ord] = day
			}
			if rep.WindowFrom == "" || day < rep.WindowFrom {
				rep.WindowFrom = day
			}
			if day > rep.WindowTo {
				rep.WindowTo = day
			}
		}

		totals.add(t, c, day, rawProject)
		if !c.Priced() {
			name := t.Model
			if name == "" {
				name = "(unknown)"
			}
			unpricedModels[name] = struct{}{}
			if t.UnpricedReason != "" {
				unpricedReasons[t.UnpricedReason] = struct{}{}
			}
		} else {
			billing[c.Billing.String()] += c.USD
			if c.RateNewerThanCall {
				rep.Totals.StaleRatedTurns++
				rep.Totals.StaleRatedCost += c.USD
			}
		}

		var sKey string
		switch {
		case day == "":
			sKey = "(undated)"
		case g == Daily:
			sKey = day
		case g == Monthly:
			sKey = day[:7]
		default:
			sKey = bucketKey(t.Timestamp, g)
		}
		addTo(series, sKey, t, c, day, groupBy, rawProject, false)
		addTo(byAgent, string(t.Agent), t, c, day, groupBy, rawProject, false)
		addTo(byModel, displayModel(t, c), t, c, day, groupBy, rawProject, false)
		addTo(byProject, t.Project, t, c, day, groupBy, rawProject, true)
		if t.SessionID != "" {
			ref := sessionRef{agent: t.Agent, id: t.SessionID}
			sk, ok := sessionKeys[ref]
			if !ok {
				sk = string(t.Agent) + ":" + t.SessionID
				sessionKeys[ref] = sk
			}
			addTo(bySession, sk, t, c, day, groupBy, rawProject, false)
		}
	})
	rep.FilterMatches, rep.ExcludedOverlaps = sel.matches, sel.excluded
	projects := sel.projects

	rep.Totals.Usage = totals.usage
	rep.Totals.Cost = totals.cost
	rep.Totals.Turns = totals.turns
	rep.Totals.Sessions = len(totals.sessions)
	rep.Totals.UnpricedTurns = totals.unpriced
	rep.Totals.AggregateRecords = totals.aggregates
	rep.Totals.HeuristicRecords = totals.heuristic
	rep.Totals.CostByBilling = billing
	for m := range unpricedModels {
		rep.Totals.UnpricedModels = append(rep.Totals.UnpricedModels, m)
	}
	sort.Strings(rep.Totals.UnpricedModels)
	for reason := range unpricedReasons {
		rep.Totals.UnpricedReasons = append(rep.Totals.UnpricedReasons, reason)
	}
	sort.Strings(rep.Totals.UnpricedReasons)

	rep.Series = sortedByKey(series)
	rep.ByAgent = sortedByCost(byAgent)
	rep.ByModel = sortedByCost(byModel)
	rep.ByProject = sortedByCost(byProject)
	rep.Sessions = sortedByCost(bySession)
	projects.decorate(rep.Series, false, groupBy)
	projects.decorate(rep.ByAgent, false, groupBy)
	projects.decorate(rep.ByModel, false, groupBy)
	projects.decorate(rep.ByProject, true, groupBy)
	projects.decorate(rep.Sessions, false, groupBy)
	for i, b := range rep.Sessions {
		agent, id, _ := strings.Cut(b.Key, ":")
		rep.Sessions[i].Title = lineage.SessionTitles[model.ProjectSession{Agent: model.Agent(agent), SessionID: id}]
	}
	// Re-sort now that labels exist, so equal-cost projects order by what the
	// reader actually sees rather than by their full path.
	slices.SortFunc(rep.ByProject, compareBuckets)
	return rep
}

type selection struct {
	projects *projectCatalog
	matches  []FilterMatch
	excluded []ExcludedOverlap
}

// selectTurns calls visit for every turn the filters keep, priced, with its
// project resolved to the canonical family key. Overlapping runtime records
// are left out and returned for audit
func selectTurns(turns []model.Turn, tbl *pricing.Table, f Filter, lineage model.ProjectLineage, visit func(t model.Turn, c cost.Cost, rawProject string)) selection {
	var sel selection
	sel.projects = newProjectCatalog(turns, lineage)
	var projectMatches, modelMatches []FilterMatch
	f, projectMatches = sel.projects.resolveProjects(f)
	f, modelMatches = resolveModels(f, turns, tbl)
	sel.matches = append(projectMatches, modelMatches...)
	type runtimeSource struct {
		agent   model.Agent
		session string
	}
	var linkedAgents map[model.Agent]bool
	for i := range turns {
		if turns[i].RuntimeAgent != "" && turns[i].RuntimeSessionID != "" {
			if linkedAgents == nil {
				linkedAgents = make(map[model.Agent]bool)
			}
			linkedAgents[turns[i].RuntimeAgent] = true
		}
	}
	var matchedNative map[runtimeSource]bool
	if len(linkedAgents) > 0 {
		matchedNative = make(map[runtimeSource]bool)
		for i := range turns {
			t := turns[i]
			if !linkedAgents[t.Agent] || t.SessionID == "" || t.RuntimeSessionID != "" || t.Usage.IsZero() || t.ExcludedReason != "" {
				continue
			}
			c := cost.Of(t, tbl)
			if !f.match(t, c.Model, sel.projects.ref(t)) {
				continue
			}
			matchedNative[runtimeSource{t.Agent, t.SessionID}] = true
		}
	}

	for i := range turns {
		t := turns[i]
		c := cost.Of(t, tbl)
		project := sel.projects.ref(t)
		if !f.match(t, c.Model, project) {
			continue
		}
		if t.RuntimeAgent != "" && t.RuntimeSessionID != "" {
			reason := runtimeOverlapReason(t)
			if t.ExcludedReason == "" || t.ExcludedReason == reason {
				if matchedNative[runtimeSource{t.RuntimeAgent, t.RuntimeSessionID}] {
					t.ExcludedReason = reason
				} else {
					t.ExcludedReason = ""
				}
			}
		}
		if t.ExcludedReason != "" {
			sel.excluded = append(sel.excluded, ExcludedOverlap{
				Agent: t.Agent, SessionID: t.SessionID, Model: t.Model, Timestamp: t.Timestamp,
				Usage: t.Usage, RuntimeAgent: t.RuntimeAgent, RuntimeSessionID: t.RuntimeSessionID, ExcludedReason: t.ExcludedReason,
			})
			continue
		}
		rawProject := project.raw
		// Keep the recorded path for JSON audit trails while every aggregation
		// path uses the same canonical project-family key.
		t.Project = project.key
		visit(t, c, rawProject)
	}
	return sel
}

func runtimeOverlapReason(t model.Turn) string {
	return string(t.Agent) + " record overlaps its explicitly linked " + string(t.RuntimeAgent) + " session; native history counted, mirrored or mixed usage excluded without guessing a residual"
}

func displayModel(t model.Turn, c cost.Cost) string {
	if c.Model != "" {
		return c.Model
	}
	if t.Model != "" {
		return t.Model
	}
	return string(t.Agent) + " (unknown model)"
}

func bucketKey(ts time.Time, g Granularity) string {
	if ts.IsZero() {
		return "(undated)"
	}
	local := ts.Local()
	switch g {
	case Hourly:
		key := local.Format("2006-01-02 15:00")
		if laterRepeatedHour(local) {
			key += local.Format(" -07:00")
		}
		return key
	case Monthly:
		return local.Format("2006-01")
	case Weekly:
		// ISO week, anchored to the Monday, so a week key is also a real date.
		wd := (int(local.Weekday()) + 6) % 7
		return CalendarDay(local).AddDate(0, 0, -wd).Format("2006-01-02")
	default:
		return local.Format("2006-01-02")
	}
}

// CalendarDay is midnight UTC on t's own date. Step days from it, because local
// midnight doesn't exist where DST starts at midnight.
func CalendarDay(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func laterRepeatedHour(t time.Time) bool {
	return t.Add(-time.Hour).Format("2006-01-02 15") == t.Format("2006-01-02 15")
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
