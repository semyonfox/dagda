package ingest

import (
	"cmp"
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type callEvidence struct {
	agent          model.Agent
	session, model string
	at             time.Time
	usage          model.Usage
}

func evidence(t *model.Record) callEvidence {
	at := t.Timestamp.UTC()
	if t.Agent == model.AgentCodex && t.Coverage != nil {
		at = at.Add(t.Coverage.CounterDelay)
	}
	session := t.SessionID
	switch t.Agent {
	case model.AgentOpenCode, "kilo-code", "mimo-code":
		session = ""
	}
	usage := t.Usage
	if t.Agent == model.AgentClaude {
		if positionalKey(t.Key) {
			return sameCounts(t)
		}
		// a copy can record a different output count, a new date or another fork
		usage.Output, usage.Reasoning, at = 0, 0, time.Time{}
		session, _, _ = strings.Cut(strings.TrimPrefix(t.Key, claudePrefix), "|")
	}
	if t.Agent == model.AgentCopilot && !t.Aggregate {
		// the database and the journal date a request separately
		return callEvidence{agent: t.Agent, session: session, model: strings.ToLower(t.Model), usage: model.Usage{Input: usage.PromptTokens(), Output: usage.Output}}
	}
	return callEvidence{t.Agent, session, t.Model, at, usage}
}

// sameCounts finds a Claude call whose name can't be compared
func sameCounts(t *model.Record) callEvidence {
	return callEvidence{agent: t.Agent, model: t.Model, at: t.Timestamp.UTC(), usage: t.Usage}
}

func positionalKey(key string) bool {
	return key == "" || strings.HasPrefix(key, localKeyPrefix) || strings.HasPrefix(key, "codex|") || strings.HasPrefix(key, "antigravity-row|") || strings.HasPrefix(key, "copilot-store|")
}

// a rewrite can shift legacy positions or replace them with native IDs.
// Keep distinct identified responses even when their counters are identical
func sameEvidence(a, b *model.Record) bool {
	if a.Agent == model.AgentCopilot && !a.Aggregate {
		inStore := strings.HasPrefix(a.Key, "copilot-store|")
		if inStore != strings.HasPrefix(b.Key, "copilot-store|") {
			return copilotDrift(a.Timestamp, b.Timestamp) <= maxCopilotDrift
		}
		return inStore && a.Usage == b.Usage && a.Timestamp.Equal(b.Timestamp)
	}
	if positionalKey(a.Key) || positionalKey(b.Key) {
		return a.Usage == b.Usage && (a.Agent != model.AgentClaude || a.Timestamp.Equal(b.Timestamp))
	}
	switch a.Agent {
	case model.AgentCopilot:
		// 0.8.0 named a shutdown after its session instead of its event
		return strings.HasPrefix(a.Key, "copilot-shutdown") && strings.HasPrefix(b.Key, "copilot-shutdown") && a.Usage == b.Usage
	case model.AgentOpenCode, "mimo-code", "kilo-code":
		return a.Provider == b.Provider && (a.Coverage != nil && a.Coverage.Copy || b.Coverage != nil && b.Coverage.Copy)
	}
	if a.Agent != model.AgentClaude {
		return false
	}
	msgA, restA, _ := strings.Cut(strings.TrimPrefix(a.Key, claudePrefix), "|")
	msgB, restB, _ := strings.Cut(strings.TrimPrefix(b.Key, claudePrefix), "|")
	reqA, stepA, _ := strings.Cut(restA, "|")
	reqB, stepB, _ := strings.Cut(restB, "|")
	if msgA == "" || msgA != msgB || stepA != stepB {
		return false
	}
	// a gateway can reuse a message id in another session
	return a.Coverage != nil && a.Coverage.Copy || b.Coverage != nil && b.Coverage.Copy ||
		(reqA == "" || reqB == "") && a.SessionID == b.SessionID
}

// savedBlock holds calls to check against the live ones
type savedBlock struct {
	block    *historyBlock
	turns    []model.Record
	upgraded bool // another build read them
	revised  bool // a call was given a new identity
	skipped  bool // its log still exists, outside the window
	repeated bool // the live snapshot starts with the same calls
	err      error
}

func eachRecord(logs [][]model.Record) iter.Seq[*model.Record] {
	return func(yield func(*model.Record) bool) {
		for _, log := range logs {
			for i := range log {
				if log[i].Attributes != nil && !yield(&log[i]) {
					return
				}
			}
		}
	}
}

func covered(t model.Record) bool { return t.Attributes == nil }

// distinctCalls clears the incoming calls that live ones already cover, for
// the caller to remove. One source can contain two identical calls, so each
// match without a stable ID covers only one occurrence in the other source
func distinctCalls(live iter.Seq[*model.Record], n int, incoming []savedBlock, history bool) {
	if n == 0 {
		return
	}
	type hit struct {
		record  *model.Record
		matched bool
	}
	m := 0
	for i := range incoming {
		m += len(incoming[i].turns)
	}
	// with few saved calls, only index the live ones they could match
	few := m < n/4
	var wanted map[string]bool
	if few {
		wanted = make(map[string]bool, m)
		for i := range incoming {
			for j := range incoming[i].turns {
				wanted[incoming[i].turns[j].Key] = true
			}
		}
	}
	keys := make(map[string]hit, min(n, 4*m))
	for t := range live {
		if t.Key != "" && (!few || wanted[t.Key]) {
			keys[t.Key] = hit{record: t}
		}
	}
	for i := range incoming {
		s := &incoming[i]
		for j := range s.turns {
			t := &s.turns[j]
			pair, exists := keys[t.Key]
			if t.Attributes == nil || !exists {
				continue
			}
			current := pair.record
			// a row can gain or lose its date with the step that supplied it
			undated := t.Agent == model.AgentAntigravity && (t.Timestamp.IsZero() || current.Timestamp.IsZero()) && t.Usage == current.Usage
			if positionalKey(t.Key) && !t.Timestamp.Equal(current.Timestamp) && !undated {
				// sequence one can be a new request after truncation
				t.Key += "|" + strconv.FormatInt(t.Timestamp.UnixNano(), 10)
				s.revised = true
				continue
			}
			keys[t.Key] = hit{current, true}
			if history {
				// the live one can be a fork's copy with a later date
				earlier := t.Agent == model.AgentClaude && !t.Timestamp.IsZero() && t.Timestamp.Before(current.Timestamp)
				if earlier || moreCompleteUsage(t.Usage, current.Usage) || t.Coverage != nil && current.Coverage == nil {
					continue
				}
			} else {
				mergeRecord(current, t.Turn())
				current.Copies = 0
			}
			t.Attributes = nil
		}
	}

	// a log without message ids, or another build, can name a call differently.
	// Only then look for it by its counts as well
	unnamed := func(t *model.Record) bool { return t.Agent == model.AgentClaude && positionalKey(t.Key) }
	byCounts := false
	for i := range incoming {
		byCounts = byCounts || incoming[i].upgraded
		for j := range incoming[i].turns {
			t := &incoming[i].turns[j]
			byCounts = byCounts || t.Attributes != nil && unnamed(t)
		}
	}
	for t := range live {
		if byCounts = byCounts || unnamed(t); byCounts {
			break
		}
	}
	looks := func(t *model.Record) (found [2]callEvidence, n int) {
		found[0] = evidence(t)
		if !byCounts || t.Agent != model.AgentClaude || positionalKey(t.Key) {
			return found, 1
		}
		found[1] = sameCounts(t)
		return found, 2
	}

	// only calls that look like an unmatched live one need a closer look
	type place struct{ block, call int }
	candidates := make(map[callEvidence][]place)
	var open map[callEvidence]bool
	if few {
		open = make(map[callEvidence]bool, m)
		for i := range incoming {
			for j := range incoming[i].turns {
				if t := &incoming[i].turns[j]; t.Attributes != nil && (t.Key == "" || !keys[t.Key].matched) {
					found, n := looks(t)
					for _, k := range found[:n] {
						open[k] = true
					}
				}
			}
		}
		if len(open) == 0 {
			return
		}
	}
	var unmatched []*model.Record
	for t := range live {
		if t.Key == "" || !keys[t.Key].matched {
			found, n := looks(t)
			wanted := false
			for _, k := range found[:n] {
				if !few || open[k] {
					candidates[k] = nil
					wanted = true
				}
			}
			if wanted {
				unmatched = append(unmatched, t)
			}
		}
	}
	if len(candidates) == 0 {
		return
	}
	for i := range incoming {
		for j := range incoming[i].turns {
			t := &incoming[i].turns[j]
			if t.Attributes == nil || t.Key != "" && keys[t.Key].matched {
				continue
			}
			found, n := looks(t)
			for _, k := range found[:n] {
				if at, wanted := candidates[k]; wanted {
					candidates[k] = append(at, place{i, j})
				}
			}
		}
	}
	var taken map[place]bool // a call listed twice still counts once
	if byCounts {
		taken = map[place]bool{}
	}
	match := func(t *model.Record, key callEvidence) {
		choices := candidates[key]
		if t.Agent == model.AgentCopilot && !t.Aggregate {
			nearest := func(p place) time.Duration {
				return copilotDrift(incoming[p.block].turns[p.call].Timestamp, t.Timestamp)
			}
			slices.SortStableFunc(choices, func(a, b place) int { return cmp.Compare(nearest(a), nearest(b)) })
		}
		for j := 0; j < len(choices); {
			if taken[choices[j]] {
				choices[j] = choices[len(choices)-1]
				choices = choices[:len(choices)-1]
				candidates[key] = choices
				continue
			}
			s := &incoming[choices[j].block]
			other := &s.turns[choices[j].call]
			// another build can have named the same call differently
			renamed := s.upgraded && other.Usage == t.Usage && (t.Timestamp.Equal(other.Timestamp) || t.Agent != model.AgentCopilot && t.Agent != model.AgentClaude)
			if !renamed && !sameEvidence(t, other) {
				j++
				continue
			}
			earlier := t.Agent == model.AgentClaude && !other.Timestamp.IsZero() && other.Timestamp.Before(t.Timestamp)
			if earlier || other.Usage != t.Usage && moreCompleteUsage(other.Usage, t.Usage) {
				// merging by key keeps the fuller count and the real date
				other.Key, other.Coverage = t.Key, t.Coverage
				s.revised = true
			} else {
				other.Attributes = nil
			}
			if taken != nil {
				taken[choices[j]] = true
			}
			choices[j] = choices[len(choices)-1]
			choices = choices[:len(choices)-1]
			candidates[key] = choices
			// an identified reply can have several copies
			if t.Agent != model.AgentClaude || positionalKey(t.Key) {
				return
			}
		}
	}
	for _, t := range unmatched {
		found, n := looks(t)
		for _, k := range found[:n] {
			match(t, k)
		}
	}
}
