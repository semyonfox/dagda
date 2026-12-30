package report

import (
	"cmp"
	"math"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// tallies are the tables of a report while they're being added up. Each chunk of
// calls fills its own, and they're then merged in order.
type tallies struct {
	want Tables
	by   Granularity
	dims []Dimension

	totals                              counts
	series, byAgent, byModel, byProject *grouping
	sessions                            []*acc // by session number

	// sessions are numbered as they turn up
	sessionRefs   []sessionRef
	sessionIDs    map[sessionRef]int
	last, older   int
	checkOverflow bool

	excluded                        []ExcludedOverlap
	billing                         tally[float64]
	credits                         map[string]float64
	aggregateTokens                 int64
	unpricedModels, unpricedReasons map[string]struct{}
	retained                        int
	staleTurns                      int
	staleCost                       float64
}

func newTallies(want Tables, by Granularity, dims []Dimension) *tallies {
	return &tallies{
		want: want, by: by, dims: dims, last: -1, older: -1,
		series:  newGrouping(dims, ""),
		byAgent: newGrouping(dims, DimAgent),
		// the model table also labels calls with no model by agent
		byModel:         newGrouping(dims, ""),
		byProject:       newGrouping(dims, DimProject),
		sessionIDs:      map[sessionRef]int{},
		unpricedModels:  map[string]struct{}{},
		unpricedReasons: map[string]struct{}{},
	}
}

func (s *tallies) session(ref sessionRef) int {
	if s.last >= 0 && s.sessionRefs[s.last] == ref {
		return s.last
	}
	if s.older >= 0 && s.sessionRefs[s.older] == ref {
		s.last, s.older = s.older, s.last
		return s.last
	}
	id, ok := s.sessionIDs[ref]
	if !ok {
		id = len(s.sessionRefs)
		s.sessionIDs[ref] = id
		s.sessionRefs = append(s.sessionRefs, ref)
		if s.want.Sessions {
			s.sessions = append(s.sessions, newAcc(s.dims, false))
		}
	}
	s.older, s.last = s.last, id
	return id
}

func (s *tallies) addCredits(agent string, n float64) {
	if s.credits == nil {
		s.credits = map[string]float64{}
	}
	s.credits[agent] += n
}

func (s *tallies) add(in *call) {
	t, c := in.turn, &in.cost
	// at most chunkSize calls and five additive token counts per call. Check
	// once for all buckets until a negative or unusually large count appears.
	u := &t.Usage
	large := uint64(u.Input|u.Output|u.CacheRead|u.CacheWrite|u.CacheWrite1h|u.Reasoning|u.Unclassified) > math.MaxInt64/(chunkSize*5)
	s.checkOverflow = s.checkOverflow || large
	in.checkOverflow = s.checkOverflow
	if in.checkOverflow {
		in.tokens = u.Total()
	} else {
		in.tokens = u.Input + u.Output + u.CacheRead + u.CacheWrite + u.Unclassified
	}
	if t.SessionID != "" {
		in.session = s.session(sessionRef{agent: t.Agent, id: t.SessionID})
	}
	priced := s.totals.add(in)
	if t.Retained {
		s.retained++
	}
	if t.Credits != nil && *t.Credits >= 0 && !math.IsInf(*t.Credits, 0) && !math.IsNaN(*t.Credits) {
		s.addCredits(string(t.Agent), *t.Credits)
	}
	if t.Aggregate {
		s.aggregateTokens = model.AddTokens(s.aggregateTokens, in.tokens)
	}
	if priced {
		*s.billing.sumFor(c.Billing.String()) += c.USD
		if c.RateNewerThanCall {
			s.staleTurns++
			s.staleCost += c.USD
		}
	} else {
		s.unpricedModels[cmp.Or(t.Model, "(unknown)")] = struct{}{}
		if t.UnpricedReason != "" {
			s.unpricedReasons[t.UnpricedReason] = struct{}{}
		}
	}

	if s.want.Series {
		s.series.add(in.period(s.by), in)
	}
	if s.want.Agents {
		s.byAgent.add(string(t.Agent), in)
	}
	if s.want.Models {
		s.byModel.add(displayModel(t, c.Model), in)
	}
	if s.want.Projects {
		s.byProject.add(in.project, in)
	}
	if s.want.Sessions && in.session >= 0 {
		s.sessions[in.session].add(in)
	}
}

func (s *tallies) merge(next *tallies) {
	ids := make([]int, len(next.sessionRefs))
	for i, ref := range next.sessionRefs {
		ids[i] = s.session(ref)
	}
	s.totals.merge(&next.totals)
	s.retained += next.retained
	s.series.merge(next.series, ids)
	s.byAgent.merge(next.byAgent, ids)
	s.byModel.merge(next.byModel, ids)
	s.byProject.merge(next.byProject, ids)
	for i, a := range next.sessions {
		s.sessions[ids[i]].merge(a, ids)
	}
	s.excluded = append(s.excluded, next.excluded...)
	for _, b := range next.billing {
		*s.billing.sumFor(b.name) += b.sum
	}
	for agent, n := range next.credits {
		s.addCredits(agent, n)
	}
	s.aggregateTokens = model.AddTokens(s.aggregateTokens, next.aggregateTokens)
	s.staleTurns += next.staleTurns
	s.staleCost += next.staleCost
	for m := range next.unpricedModels {
		s.unpricedModels[m] = struct{}{}
	}
	for r := range next.unpricedReasons {
		s.unpricedReasons[r] = struct{}{}
	}
}
