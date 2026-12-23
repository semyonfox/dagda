package ingest

import (
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func grokUsageIncomplete(row grokTurnUsage) bool {
	if row.UsageIsIncomplete {
		return true
	}
	for _, usage := range row.ModelUsage {
		if usage.UsageIsIncomplete {
			return true
		}
	}
	return false
}

func grokUsageAccountingEqual(a, b grokUsageSummary) bool {
	return a.InputTokens == b.InputTokens &&
		a.OutputTokens == b.OutputTokens &&
		a.CachedReadTokens == b.CachedReadTokens &&
		a.CacheCreationTokens == b.CacheCreationTokens &&
		a.ReasoningTokens == b.ReasoningTokens &&
		a.TotalTokens == b.TotalTokens &&
		a.ModelCalls == b.ModelCalls &&
		a.UsageIsIncomplete == b.UsageIsIncomplete
}

func grokTurns(ledger grokLedger, row grokTurnUsage, child bool, origin string) []model.Turn {
	ts := parseTime(row.EndedAt)
	if ts.IsZero() && row.EndedAt != "" {
		return nil
	}
	missingTimeReason := ""
	if ts.IsZero() {
		missingTimeReason = "Grok usage has no native turn timestamp; historical pricing is unavailable"
	}

	if len(row.ModelUsage) == 0 {
		if row.PrimaryModelID == "" {
			turn, ok := grokTurn(ledger, row, "unknown", row.grokUsageSummary, child, ts, origin)
			if !ok {
				return nil
			}
			turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, "Grok usage lacks per-model attribution")
			turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, missingTimeReason)
			return []model.Turn{turn}
		}
		turn, ok := grokTurn(ledger, row, row.PrimaryModelID, row.grokUsageSummary, child, ts, origin)
		if !ok {
			return nil
		}
		turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, missingTimeReason)
		return []model.Turn{turn}
	}
	if !grokModelUsageReconciles(row.grokUsageSummary) {
		turn, ok := grokTurn(ledger, row, "unknown", row.grokUsageSummary, child, ts, origin)
		if !ok {
			return nil
		}
		turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, "Grok modelUsage components do not reconcile to the turn total")
		turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, missingTimeReason)
		return []model.Turn{turn}
	}

	models := make([]string, 0, len(row.ModelUsage))
	for modelID := range row.ModelUsage {
		models = append(models, modelID)
	}
	sort.Strings(models)
	turns := make([]model.Turn, 0, len(models))
	for _, modelID := range models {
		usage := row.ModelUsage[modelID]
		turn, ok := grokTurn(ledger, row, modelID, usage, child, ts, origin)
		if ok {
			turn.UnpricedReason = appendGrokReason(turn.UnpricedReason, missingTimeReason)
			turns = append(turns, turn)
		}
	}
	return turns
}

func grokTurn(ledger grokLedger, row grokTurnUsage, modelID string, source grokUsageSummary, child bool, ts time.Time, origin string) (model.Turn, bool) {
	usage, ok := normalizeGrokUsage(source)
	if !ok || usage.IsZero() || modelID == "" {
		return model.Turn{}, false
	}
	reason := ""
	if source.UsageIsIncomplete || row.UsageIsIncomplete {
		reason = "Grok marks this usage incomplete; token totals may under-count subagents"
	}
	return model.Turn{
		Key:            identityKey("grok-usage-model", origin, strconv.FormatInt(row.TurnNumber, 10), modelID),
		SessionID:      ledger.sessionID,
		Agent:          model.AgentGrok,
		Timestamp:      ts,
		Model:          modelID,
		Provider:       "grok",
		Project:        ledger.project,
		Usage:          usage,
		Subagent:       child,
		Aggregate:      source.ModelCalls != 1,
		UnpricedReason: reason,
	}, true
}

func grokModelUsageReconciles(top grokUsageSummary) bool {
	var sum grokUsageSummary
	for modelID, row := range top.ModelUsage {
		if modelID == "" {
			return false
		}
		if _, ok := normalizeGrokUsage(row); !ok {
			return false
		}
		for _, count := range []struct {
			total *int64
			next  int64
		}{
			{&sum.InputTokens, row.InputTokens},
			{&sum.OutputTokens, row.OutputTokens},
			{&sum.CachedReadTokens, row.CachedReadTokens},
			{&sum.CacheCreationTokens, row.CacheCreationTokens},
			{&sum.ReasoningTokens, row.ReasoningTokens},
			{&sum.TotalTokens, row.TotalTokens},
			{&sum.ModelCalls, row.ModelCalls},
		} {
			var ok bool
			if *count.total, ok = addGrokInt(*count.total, count.next); !ok {
				return false
			}
		}
	}
	return grokUsageAccountingEqual(sum, top)
}

func addGrokInt(a, b int64) (int64, bool) {
	if b < 0 || a > math.MaxInt64-b {
		return 0, false
	}
	return a + b, true
}

func appendGrokReason(current, next string) string {
	if next == "" {
		return current
	}
	if current == "" {
		return next
	}
	return current + "; " + next
}

func normalizeGrokUsage(source grokUsageSummary) (model.Usage, bool) {
	if source.InputTokens < 0 || source.OutputTokens < 0 || source.CachedReadTokens < 0 ||
		source.CacheCreationTokens < 0 || source.ReasoningTokens < 0 || source.ModelCalls < 0 ||
		source.CachedReadTokens > source.InputTokens ||
		source.CacheCreationTokens > source.InputTokens-source.CachedReadTokens ||
		source.ReasoningTokens > source.OutputTokens {
		return model.Usage{}, false
	}
	if source.InputTokens > math.MaxInt64-source.OutputTokens {
		return model.Usage{}, false
	}
	if source.ModelCalls == 0 && (source.InputTokens != 0 || source.OutputTokens != 0 ||
		source.CachedReadTokens != 0 || source.CacheCreationTokens != 0 || source.ReasoningTokens != 0) {
		return model.Usage{}, false
	}
	if source.ModelCalls == 1 && (source.InputTokens > model.MaxPerCallTokens || source.OutputTokens > model.MaxPerCallTokens) {
		return model.Usage{}, false
	}
	if source.ModelCalls != 1 {
		limit := int64(model.MaxPerCallTokens) * int64(model.MaxPerCallTokens)
		if source.ModelCalls > model.MaxPerCallTokens {
			return model.Usage{}, false
		}
		if source.ModelCalls > 1 {
			limit = source.ModelCalls * model.MaxPerCallTokens
		}
		for _, value := range [...]int64{
			source.InputTokens,
			source.OutputTokens,
			source.CachedReadTokens,
			source.CacheCreationTokens,
			source.ReasoningTokens,
		} {
			if value > limit {
				return model.Usage{}, false
			}
		}
	}
	if source.TotalTokens != source.InputTokens+source.OutputTokens {
		return model.Usage{}, false
	}
	usage := model.Usage{
		Input:      source.InputTokens - source.CachedReadTokens - source.CacheCreationTokens,
		Output:     source.OutputTokens,
		CacheRead:  source.CachedReadTokens,
		CacheWrite: source.CacheCreationTokens,
		Reasoning:  source.ReasoningTokens,
	}
	if source.ModelCalls == 1 {
		usage.ContextTokens = source.InputTokens
		return usage.Sanitize()
	}
	return usage, true
}
