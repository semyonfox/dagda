package report

import (
	"cmp"
	"maps"
	"math/bits"
	"slices"
	"sort"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
)

type sessionRef struct {
	agent model.Agent
	id    string
}

// call is one matched turn with the keys every bucket it lands in needs.
type call struct {
	turn          *model.Record
	cost          cost.Cost
	day           string
	periods       dayNames
	project       string
	rawProject    string
	tokens        int64
	checkOverflow bool
	session       int // position in first-seen order, or -1 without a session id
}

// tally sums by name. A bucket rarely sees more than a few models or agents,
// so scanning a slice beats hashing for every call.
type tally[N int64 | float64] []struct {
	name string
	sum  N
}

func (t *tally[N]) sumFor(name string) *N {
	for i := range *t {
		if (*t)[i].name == name {
			return &(*t)[i].sum
		}
	}
	*t = append(*t, struct {
		name string
		sum  N
	}{name: name})
	return &(*t)[len(*t)-1].sum
}

func (t tally[N]) byName() map[string]N {
	sums := make(map[string]N, len(t))
	for _, x := range t {
		sums[x.name] = x.sum
	}
	return sums
}

// all calls contribute to the totals. Only displayed buckets need
// the lists of models, agents and sessions behind them
type counts struct {
	usage             model.Usage
	cost              float64
	turns             int
	unpriced          int
	aggregates        int
	heuristic         int
	firstDay, lastDay string
}

// a bucket usually holds just a few nearby session numbers. Keep those
// in a bit set and allocate a map only when they are further apart
type sessionSet struct {
	first uint64
	base  int
	more  map[int]struct{}
}

func (s *sessionSet) add(id int) {
	if s.first == 0 {
		s.base = id
	}
	if n := uint(id - s.base); n < 64 {
		s.first |= 1 << n
		return
	}
	s.extra(id)
}

func (s *sessionSet) extra(id int) {
	if s.more == nil {
		s.more = map[int]struct{}{}
	}
	if _, ok := s.more[id]; !ok {
		s.more[id] = struct{}{}
	}
}

// all descendants of an agent or model row share that key. The row
// cost is already the cost for that agent, and a single model needs
// no token tally to decide its position.
type fixedKeys struct{ agent, model string }

type acc struct {
	counts
	sessions     sessionSet
	models       tally[int64]
	agentCost    tally[float64]
	fixed        fixedKeys
	single       string
	sub          *grouping
	dims         []Dimension
	projectPaths map[string]struct{}
	lastPath     string
}

func newAcc(dims []Dimension, projectBucket bool) *acc {
	a := &acc{dims: dims}
	if projectBucket {
		a.projectPaths = map[string]struct{}{}
	}
	if len(dims) > 0 && (len(dims) > 1 || projectBucket || dims[0] == DimProject) {
		a.sub = newGrouping(dims[1:], dims[0])
	}
	return a
}

// add returns whether this call contributed to the list cost
func (a *counts) add(in *call) bool {
	t, c, day := in.turn, &in.cost, in.day
	if in.checkOverflow {
		a.usage.Add(t.Usage)
	} else {
		u, v := &a.usage, &t.Usage
		u.Input += v.Input
		u.Output += v.Output
		u.CacheRead += v.CacheRead
		u.CacheWrite += v.CacheWrite
		u.CacheWrite1h += v.CacheWrite1h
		u.Reasoning += v.Reasoning
		u.Unclassified += v.Unclassified
		u.ContextTokens = max(u.ContextTokens, v.ContextTokens)
	}
	a.turns++
	if day != a.lastDay && day != "" {
		if a.firstDay == "" || day < a.firstDay {
			a.firstDay = day
		}
		a.lastDay = max(a.lastDay, day)
	}
	if t.Aggregate {
		a.aggregates++
	}
	if t.ReplayHeuristic {
		a.heuristic++
	}
	if c.Priced() {
		a.cost += c.USD
		return true
	}
	a.unpriced++
	return false
}

// a one-row breakdown is identical to its parent. Only start
// counting it separately when there is a second row to add.
func (a *acc) split() {
	if a.sub != nil {
		return
	}
	a.sub = newGrouping(nil, a.dims[0])
	a.sub.fixed = a.fixed
	if a.single != "" {
		child := a.sub.row(a.single)
		child.counts, child.sessions = a.counts, a.sessions
		child.sessions.more = maps.Clone(a.sessions.more)
		if child.fixed.model == "" {
			child.models = slices.Clone(a.models)
		}
		if child.fixed.agent == "" {
			child.agentCost = slices.Clone(a.agentCost)
		}
		a.single = ""
	}
}

func (a *acc) add(in *call) {
	t, c := in.turn, &in.cost
	name := c.Model
	if name == "" {
		name = t.Model
	}
	if len(a.dims) > 0 {
		key := a.dims[0].keyOf(in, name)
		if key == "" {
			key = "(unknown)"
		}
		if a.sub == nil {
			if a.single == "" {
				a.single = key
			} else if a.single != key {
				a.split()
			}
		}
		if a.sub != nil {
			a.sub.add(key, in)
		}
	}
	if a.counts.add(in) && a.fixed.agent == "" {
		agent := string(t.Agent)
		if agent == "" {
			agent = "(unknown)"
		}
		*a.agentCost.sumFor(agent) += c.USD
	}
	if in.session >= 0 {
		a.sessions.add(in.session)
	}
	if name != "" && a.fixed.model == "" {
		sum := a.models.sumFor(name)
		if in.checkOverflow {
			*sum = model.AddTokens(*sum, in.tokens)
		} else {
			*sum += in.tokens
		}
	}
	if a.projectPaths != nil && in.rawProject != "" && in.rawProject != a.lastPath {
		a.lastPath = in.rawProject
		a.projectPaths[in.rawProject] = struct{}{}
	}
}

func (a *counts) merge(next *counts) {
	a.usage.Add(next.usage)
	a.cost += next.cost
	a.turns += next.turns
	a.unpriced += next.unpriced
	a.aggregates += next.aggregates
	a.heuristic += next.heuristic
	if a.firstDay == "" || next.firstDay != "" && next.firstDay < a.firstDay {
		a.firstDay = next.firstDay
	}
	a.lastDay = max(a.lastDay, next.lastDay)
}

// merge adds the calls of the chunk after this one. sessions maps its session
// numbers to ours.
func (a *acc) merge(next *acc, sessions []int) {
	if len(a.dims) > 0 {
		a.split()
		next.split()
		a.sub.merge(next.sub, sessions)
	}
	a.counts.merge(&next.counts)
	for ids := next.sessions.first; ids != 0; ids &= ids - 1 {
		a.sessions.add(sessions[next.sessions.base+bits.TrailingZeros64(ids)])
	}
	for id := range next.sessions.more {
		a.sessions.add(sessions[id])
	}
	for _, m := range next.models {
		sum := a.models.sumFor(m.name)
		*sum = model.AddTokens(*sum, m.sum)
	}
	for _, c := range next.agentCost {
		*a.agentCost.sumFor(c.name) += c.sum
	}
	for path := range next.projectPaths {
		a.projectPaths[path] = struct{}{}
	}
}

func (a *acc) modelNames() []string {
	if a.fixed.model != "" {
		return []string{a.fixed.model}
	}
	sort.Slice(a.models, func(i, j int) bool {
		x, y := a.models[i], a.models[j]
		if x.sum != y.sum {
			return x.sum > y.sum
		}
		return x.name < y.name
	})
	models := make([]string, len(a.models))
	for i, m := range a.models {
		models[i] = m.name
	}
	return models
}

func (a *acc) bucket(key string) Bucket {
	b := Bucket{
		Key: key, Usage: a.usage, Cost: a.cost, Turns: a.turns,
		AggregateRecords: a.aggregates, HeuristicRecords: a.heuristic,
		Sessions: bits.OnesCount64(a.sessions.first) + len(a.sessions.more), Unpriced: a.unpriced, Models: a.modelNames(),
		FirstUsed: a.firstDay, LastUsed: a.lastDay,
	}
	for p := range a.projectPaths {
		b.ProjectPaths = append(b.ProjectPaths, p)
	}
	sort.Strings(b.ProjectPaths)
	if a.fixed.agent != "" && a.turns > a.unpriced {
		b.CostByAgent = map[string]float64{a.fixed.agent: a.cost}
	} else if len(a.agentCost) > 0 {
		b.CostByAgent = a.agentCost.byName()
	}
	if a.single != "" {
		a.split()
	}
	if a.sub != nil {
		for k, s := range a.sub.rows {
			b.Breakdown = append(b.Breakdown, s.bucket(k))
		}
	}
	slices.SortFunc(b.Breakdown, compareBuckets)
	return b
}

// keep the last two rows handy for calls that alternate agents or models
type grouping struct {
	rows    map[string]*acc
	oldKey  string
	old     *acc
	lastKey string
	last    *acc
	dims    []Dimension
	dim     Dimension
	fixed   fixedKeys
}

func newGrouping(dims []Dimension, dim Dimension) *grouping {
	return &grouping{rows: map[string]*acc{}, dims: dims, dim: dim}
}

func (g *grouping) add(key string, in *call) {
	if key == "" {
		return
	}
	if g.lastKey != key {
		row := g.old
		if key != g.oldKey {
			row = g.row(key)
		}
		g.old, g.oldKey = g.last, g.lastKey
		g.last, g.lastKey = row, key
	}
	g.last.add(in)
}

func (g *grouping) row(key string) *acc {
	a, ok := g.rows[key]
	if !ok {
		a = newAcc(g.dims, g.dim == DimProject)
		a.fixed = g.fixed
		if g.dim == DimAgent {
			a.fixed.agent = key
		}
		// missing names and the literal "(unknown)" share a row
		if g.dim == DimModel && key != "(unknown)" {
			a.fixed.model = key
		}
		if a.sub != nil {
			a.sub.fixed = a.fixed
		}
		g.rows[key] = a
	}
	return a
}

func (g *grouping) merge(next *grouping, sessions []int) {
	for key, a := range next.rows {
		g.row(key).merge(a, sessions)
	}
}

func sortedByKey(m map[string]*acc) []Bucket {
	out := make([]Bucket, 0, len(m))
	for k, a := range m {
		out = append(out, a.bucket(k))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func sortedByCost(m map[string]*acc) []Bucket {
	out := make([]Bucket, 0, len(m))
	for k, a := range m {
		out = append(out, a.bucket(k))
	}
	slices.SortFunc(out, compareBuckets)
	return out
}

func compareBuckets(a, b Bucket) int {
	if c := cmp.Compare(b.Cost, a.Cost); c != 0 {
		return c
	}
	if c := cmp.Compare(b.Usage.Total(), a.Usage.Total()); c != 0 {
		return c
	}
	if c := strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)); c != 0 {
		return c
	}
	return strings.Compare(a.Key, b.Key)
}
