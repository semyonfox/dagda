package report

import (
	"cmp"
	"maps"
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

type acc struct {
	usage        model.Usage
	cost         float64
	turns        int
	unpriced     int
	aggregates   int
	heuristic    int
	sessions     map[sessionRef]struct{}
	models       map[string]int64
	agentCost    map[string]float64
	sub          map[string]*acc
	dims         []Dimension
	projectPaths map[string]struct{}
	firstDay     string
	lastDay      string
}

func newAcc(dims []Dimension, projectBucket bool) *acc {
	a := &acc{sessions: map[sessionRef]struct{}{}, models: map[string]int64{}, agentCost: map[string]float64{}, dims: dims}
	if projectBucket {
		a.projectPaths = map[string]struct{}{}
	}
	if len(dims) > 0 {
		a.sub = map[string]*acc{}
	}
	return a
}

func (a *acc) add(t model.Turn, c cost.Cost, day, rawProject string) {
	a.usage.Add(t.Usage)
	a.turns++
	if day != "" {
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
		a.agentCost[cmp.Or(string(t.Agent), "(unknown)")] += c.USD
	} else {
		a.unpriced++
	}
	if t.SessionID != "" {
		a.sessions[sessionRef{agent: t.Agent, id: t.SessionID}] = struct{}{}
	}
	name := c.Model
	if name == "" {
		name = t.Model
	}
	if name != "" {
		a.models[name] += t.Usage.Total()
	}
	if a.projectPaths != nil && rawProject != "" {
		a.projectPaths[rawProject] = struct{}{}
	}
	if len(a.dims) > 0 {
		key := a.dims[0].keyOf(t, c)
		if key == "" {
			key = "(unknown)"
		}
		s, ok := a.sub[key]
		if !ok {
			s = newAcc(a.dims[1:], a.dims[0] == DimProject)
			a.sub[key] = s
		}
		s.add(t, c, day, rawProject)
	}
}

func (a *acc) bucket(key string) Bucket {
	models := make([]string, 0, len(a.models))
	for m := range a.models {
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool {
		if a.models[models[i]] != a.models[models[j]] {
			return a.models[models[i]] > a.models[models[j]]
		}
		return models[i] < models[j]
	})
	b := Bucket{
		Key: key, Usage: a.usage, Cost: a.cost, Turns: a.turns,
		AggregateRecords: a.aggregates, HeuristicRecords: a.heuristic,
		Sessions: len(a.sessions), Unpriced: a.unpriced, Models: models,
		FirstUsed: a.firstDay, LastUsed: a.lastDay,
	}
	for p := range a.projectPaths {
		b.ProjectPaths = append(b.ProjectPaths, p)
	}
	sort.Strings(b.ProjectPaths)
	if len(a.agentCost) > 0 {
		b.CostByAgent = maps.Clone(a.agentCost)
	}
	for k, s := range a.sub {
		b.Breakdown = append(b.Breakdown, s.bucket(k))
	}
	slices.SortFunc(b.Breakdown, compareBuckets)
	return b
}

func addTo(m map[string]*acc, key string, t model.Turn, c cost.Cost, day string, dims []Dimension, rawProject string, projectBucket bool) {
	if key == "" {
		return
	}
	a, ok := m[key]
	if !ok {
		a = newAcc(dims, projectBucket)
		m[key] = a
	}
	a.add(t, c, day, rawProject)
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
