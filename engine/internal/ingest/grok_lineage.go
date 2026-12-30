package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"time"
)

func isGrokChildKind(kind string) bool {
	switch kind {
	case "subagent", "subagent_fork", "subagent_resume":
		return true
	default:
		return false
	}
}

func grokSessionIndexes(ledgers []grokLedger) map[string]int {
	indexes := make(map[string]int, len(ledgers))
	for i, ledger := range ledgers {
		previous, exists := indexes[ledger.sessionID]
		if !exists || ledger.modified.After(ledgers[previous].modified) ||
			(ledger.modified.Equal(ledgers[previous].modified) && ledger.path < ledgers[previous].path) {
			indexes[ledger.sessionID] = i
		}
	}
	return indexes
}

func grokSuppressedChildren(ledgers []grokLedger, indexes map[string]int) map[string]bool {
	suppressed := make(map[string]bool)
	for _, childIndex := range indexes {
		child := ledgers[childIndex]
		if !isGrokChildKind(child.kind) || child.parentID == "" || child.parentID == child.sessionID {
			continue
		}
		parentIndex, ok := indexes[child.parentID]
		if !ok {
			continue
		}
		if parent := grokParentFoldedChild(ledgers[parentIndex], child.sessionID); parent != nil {
			for _, row := range child.usage.Turns {
				for _, turn := range grokTurns(nil, child, row, true, child.sessionID) {
					parent.included = append(parent.included, turn.Key)
				}
			}
			suppressed[child.sessionID] = true
		}
	}
	return suppressed
}

func grokParentFoldedChild(parent grokLedger, childID string) *grokTurnUsage {
	path := filepath.Join(filepath.Dir(parent.path), "updates.jsonl")
	if !fileExists(path) {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	finished := false
	for line := range jsonLines(f) {
		var record struct {
			Params struct {
				Update struct {
					Kind    string            `json:"sessionUpdate"`
					ChildID string            `json:"child_session_id"`
					Usage   *grokUsageSummary `json:"usage"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		update := record.Params.Update
		if update.Kind == "subagent_finished" && update.ChildID == childID {
			finished = true
			continue
		}
		if !finished || update.Kind != "turn_completed" || update.Usage == nil || update.Usage.UsageIsIncomplete {
			continue
		}
		if parent.usage.SessionID == "" {
			update.Usage.legacyModel()
		}
		for i := range parent.usage.Turns {
			turn := &parent.usage.Turns[i]
			if grokUsageAccountingEqual(turn.grokUsageSummary, *update.Usage) &&
				reflect.DeepEqual(turn.ModelUsage, update.Usage.ModelUsage) {
				return turn
			}
		}
	}
	return nil
}

func grokTurnOrigin(ledger grokLedger, row grokTurnUsage, ledgers []grokLedger, indexes map[string]int, visited map[string]bool) string {
	if visited[ledger.sessionID] || ledger.parentID == "" || !grokHasForkProvenance(ledger.summary) {
		return ledger.sessionID
	}
	visited[ledger.sessionID] = true
	parentIndex, ok := indexes[ledger.parentID]
	if !ok {
		// a turn completed before the fork cannot have originated in the child
		at := parseTime(row.EndedAt)
		if !at.IsZero() && at.Before(parseTime(ledger.summary.ForkedAt)) {
			return ledger.parentID
		}
		return ledger.sessionID
	}
	parent := ledgers[parentIndex]
	for _, candidate := range parent.usage.Turns {
		if grokTurnUsageEqual(candidate, row) {
			return grokTurnOrigin(parent, candidate, ledgers, indexes, visited)
		}
	}
	return ledger.sessionID
}

func grokHasForkProvenance(summary grokSessionSummary) bool {
	if summary.ParentSessionID == "" {
		return false
	}
	return summary.ForkedAt != "" || summary.InheritedPrefixLen != nil ||
		summary.SessionKind == "fork" || summary.SessionKind == "worktree" ||
		summary.SessionKind == "subagent_fork"
}

func grokTurnUsageEqual(a, b grokTurnUsage) bool {
	if a.promptID != "" && b.promptID != "" {
		if a.promptID != b.promptID || a.PrimaryModelID != b.PrimaryModelID {
			return false
		}
	} else if a.TurnNumber != b.TurnNumber {
		return false
	}
	if !grokUsageAccountingEqual(a.grokUsageSummary, b.grokUsageSummary) ||
		!reflect.DeepEqual(a.ModelUsage, b.ModelUsage) {
		return false
	}
	aTime, bTime := parseTime(a.EndedAt), parseTime(b.EndedAt)
	if !aTime.IsZero() && !bTime.IsZero() {
		return aTime.Equal(bTime)
	}
	return a.EndedAt == b.EndedAt
}

// a turn that ended before a child reported any usage can't include it. The
// result gives the first call of an unfolded child for each of its parents
func grokOmittedParentSessions(ledgers []grokLedger, indexes map[string]int, suppressedChildren map[string]bool) map[string]time.Time {
	parentByChild := make(map[string]string, len(indexes))
	queue := make([]string, 0, len(indexes))
	first := make(map[string]time.Time)
	for _, childIndex := range indexes {
		child := ledgers[childIndex]
		if suppressedChildren[child.sessionID] {
			continue
		}
		if !isGrokChildKind(child.kind) || child.parentID == "" || child.parentID == child.sessionID {
			continue
		}
		parentIndex, exists := indexes[child.parentID]
		if !exists {
			continue
		}
		parentByChild[child.sessionID] = ledgers[parentIndex].sessionID
		if grokLedgerHasUsableTurns(child) {
			queue = append(queue, child.sessionID)
			first[child.sessionID] = grokFirstTurn(child)
		}
	}

	omitted := make(map[string]time.Time)
	for len(queue) > 0 {
		childID := queue[0]
		queue = queue[1:]
		at := first[childID]
		parentID, exists := parentByChild[childID]
		if !exists {
			continue
		}
		// A nested parent can itself be folded into another parent, so walk
		// the relation upward until an earlier call has already been there.
		if known, seen := omitted[parentID]; seen && !at.Before(known) {
			continue
		}
		omitted[parentID] = at
		if own, seen := first[parentID]; !seen || at.Before(own) {
			first[parentID] = at
		}
		queue = append(queue, parentID)
	}
	return omitted
}

// zero if any of the turns has no date
func grokFirstTurn(ledger grokLedger) (first time.Time) {
	for i, row := range ledger.usage.Turns {
		at := parseTime(row.EndedAt)
		if at.IsZero() {
			return at
		}
		if i == 0 || at.Before(first) {
			first = at
		}
	}
	return first
}
