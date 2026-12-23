package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
		if grokParentFoldedChild(ledgers[parentIndex], child.sessionID) {
			suppressed[child.sessionID] = true
		}
	}
	return suppressed
}

func grokParentFoldedChild(parent grokLedger, childID string) bool {
	f, err := os.Open(filepath.Join(filepath.Dir(parent.path), "updates.jsonl"))
	if err != nil {
		return false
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
		for _, turn := range parent.usage.Turns {
			if grokUsageAccountingEqual(turn.grokUsageSummary, *update.Usage) &&
				reflect.DeepEqual(turn.ModelUsage, update.Usage.ModelUsage) {
				return true
			}
		}
	}
	return false
}

func grokTurnOrigin(ledger grokLedger, row grokTurnUsage, ledgers []grokLedger, indexes map[string]int, visited map[string]bool) string {
	if visited[ledger.sessionID] || ledger.parentID == "" || !grokHasForkProvenance(ledger.summary) {
		return ledger.sessionID
	}
	visited[ledger.sessionID] = true
	parentIndex, ok := indexes[ledger.parentID]
	if !ok {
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
	if a.TurnNumber != b.TurnNumber || !grokUsageAccountingEqual(a.grokUsageSummary, b.grokUsageSummary) ||
		!reflect.DeepEqual(a.ModelUsage, b.ModelUsage) {
		return false
	}
	aTime, bTime := parseTime(a.EndedAt), parseTime(b.EndedAt)
	if !aTime.IsZero() && !bTime.IsZero() {
		return aTime.Equal(bTime)
	}
	return a.EndedAt == b.EndedAt
}

func grokOmittedParentSessions(ledgers []grokLedger, indexes map[string]int, suppressedChildren map[string]bool) map[string]bool {
	parentByChild := make(map[string]string, len(indexes))
	queue := make([]string, 0, len(indexes))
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
		}
	}

	omitted := make(map[string]bool)
	visited := make(map[string]bool, len(indexes))
	for len(queue) > 0 {
		childID := queue[0]
		queue = queue[1:]
		if visited[childID] {
			continue
		}
		visited[childID] = true

		parentID, exists := parentByChild[childID]
		if !exists {
			continue
		}
		if !omitted[parentID] {
			omitted[parentID] = true
		}
		// A nested parent can itself be folded into another parent, so walk
		// the relation upward even when it was already omitted on another path.
		queue = append(queue, parentID)
	}
	return omitted
}
