package ingest

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ADR-0002
func reconcileCopilotUsage(ledger copilotLedger, shutdown []model.Turn) ([]model.Turn, error) {
	ledgerByPair := make(map[string][]model.Turn)
	ledgerBySession := make(map[string][]model.Turn)
	for _, turn := range ledger.turns {
		pair := copilotSessionModelKey(turn.SessionID, turn.Model)
		ledgerByPair[pair] = append(ledgerByPair[pair], turn)
		ledgerBySession[turn.SessionID] = append(ledgerBySession[turn.SessionID], turn)
	}

	shutdownByPair := make(map[string][]model.Turn)
	shutdownBySession := make(map[string][]model.Turn)
	shutdownOrder := make([]string, 0, len(shutdown))
	for _, turn := range shutdown {
		pair := copilotSessionModelKey(turn.SessionID, turn.Model)
		if _, exists := shutdownByPair[pair]; !exists {
			shutdownOrder = append(shutdownOrder, pair)
		}
		shutdownByPair[pair] = append(shutdownByPair[pair], turn)
		shutdownBySession[turn.SessionID] = append(shutdownBySession[turn.SessionID], turn)
	}

	invalidSessions := make(map[string]bool)
	for _, invalid := range ledger.invalid {
		invalidSessions[invalid.session] = true
	}
	ambiguousSessions := make(map[string]bool)
	for pair, rows := range ledgerByPair {
		if len(shutdownByPair[pair]) > 0 || invalidSessions[rows[0].SessionID] {
			continue
		}
		shutdownRows := shutdownBySession[rows[0].SessionID]
		if len(shutdownRows) == 0 {
			continue
		}
		exact, ok := copilotUsageThrough(rows, latestCopilotTurnTime(shutdownRows))
		if !ok {
			ambiguousSessions[rows[0].SessionID] = true
			continue
		}
		if !exact.IsZero() {
			ambiguousSessions[rows[0].SessionID] = true
		}
	}

	kept := append([]model.Turn(nil), ledger.turns...)
	var reconcileErr error
	handledAmbiguous := make(map[string]bool)
	usedInvalidFallback := make(map[string]bool)
	for _, pair := range shutdownOrder {
		rows := shutdownByPair[pair]
		session := rows[0].SessionID
		if ambiguousSessions[session] {
			if handledAmbiguous[session] {
				continue
			}
			handledAmbiguous[session] = true
			exact, ok := copilotUsageThrough(ledgerBySession[session], latestCopilotTurnTime(shutdownBySession[session]))
			if !ok {
				reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q exact rows overflow aggregate accounting; exact rows kept", session))
				continue
			}
			residual, err := copilotShutdownResidual(session, "unknown", exact, shutdownBySession[session])
			if err != nil {
				reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q store and shutdown model identifiers differ: %w", session, err))
				continue
			}
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q store and shutdown model identifiers differ; reconciled the uncovered total without model attribution", session))
			if residual != nil {
				residual.Key = identityKey("copilot-shutdown-residual", session, "model-mismatch")
				residual.Model = "unknown"
				residual.UnpricedReason = "Copilot store and shutdown model identifiers differ; residual model attribution is unavailable"
				kept = append(kept, *residual)
			}
			continue
		}

		if invalid, bad := ledger.invalid[pair]; bad {
			kept = append(kept, rows...)
			usedInvalidFallback[pair] = true
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q model %q has an invalid request row (%s); used its shutdown aggregate", invalid.session, invalid.model, invalid.reason))
			continue
		}
		if !ledger.exact[pair] {
			kept = append(kept, rows...)
			continue
		}

		exact, ok := copilotUsageThrough(ledgerByPair[pair], latestCopilotTurnTime(rows))
		if !ok {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q model %q exact rows overflow aggregate accounting; exact rows kept", session, rows[0].Model))
			continue
		}
		residual, err := copilotShutdownResidual(session, rows[0].Model, exact, rows)
		if err != nil {
			reconcileErr = errors.Join(reconcileErr, err)
			continue
		}
		if residual != nil {
			kept = append(kept, *residual)
		}
	}
	for _, pair := range ledger.invalidOrder {
		if usedInvalidFallback[pair] {
			continue
		}
		invalid := ledger.invalid[pair]
		reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q model %q has an invalid request row (%s) and no shutdown aggregate; request group excluded", invalid.session, invalid.model, invalid.reason))
	}
	return kept, reconcileErr
}

func copilotSessionModelKey(sessionID, modelID string) string {
	return identityKey("copilot-session-model", sessionID, strings.ToLower(strings.TrimSpace(modelID)))
}

func latestCopilotTurnTime(turns []model.Turn) time.Time {
	var latest time.Time
	for _, turn := range turns {
		if turn.Timestamp.After(latest) {
			latest = turn.Timestamp
		}
	}
	return latest
}

func copilotUsageThrough(rows []model.Turn, cutoff time.Time) (model.Usage, bool) {
	var total model.Usage
	for _, row := range rows {
		if row.Timestamp.After(cutoff) {
			continue
		}
		if !copilotAddUsage(&total, row.Usage) {
			return model.Usage{}, false
		}
	}
	return total, true
}

func copilotShutdownResidual(sessionID, modelID string, exact model.Usage, shutdown []model.Turn) (*model.Turn, error) {
	var cumulative model.Usage
	latest := shutdown[0]
	for _, turn := range shutdown {
		if !copilotAddUsage(&cumulative, turn.Usage) {
			return nil, fmt.Errorf("Copilot session %q model %q shutdown totals overflow aggregate accounting; exact rows kept", sessionID, modelID)
		}
		if turn.Timestamp.After(latest.Timestamp) {
			latest = turn
		}
	}
	if exact.Input > cumulative.Input || exact.Output > cumulative.Output ||
		exact.CacheRead > cumulative.CacheRead || exact.CacheWrite > cumulative.CacheWrite ||
		exact.Reasoning > cumulative.Reasoning {
		return nil, fmt.Errorf("Copilot session %q model %q request rows do not reconcile componentwise with shutdown totals; exact rows kept", sessionID, modelID)
	}
	usage := model.Usage{
		Input:      cumulative.Input - exact.Input,
		Output:     cumulative.Output - exact.Output,
		CacheRead:  cumulative.CacheRead - exact.CacheRead,
		CacheWrite: cumulative.CacheWrite - exact.CacheWrite,
		Reasoning:  cumulative.Reasoning - exact.Reasoning,
	}
	if usage.Reasoning > usage.Output {
		return nil, fmt.Errorf("Copilot session %q model %q residual reasoning exceeds residual output; exact rows kept", sessionID, modelID)
	}
	if usage.IsZero() {
		return nil, nil
	}
	latest.Key = identityKey("copilot-shutdown-residual", sessionID, strings.ToLower(strings.TrimSpace(modelID)))
	latest.Usage = usage
	latest.Aggregate = true
	return &latest, nil
}

func copilotAddUsage(total *model.Usage, next model.Usage) bool {
	next, ok := next.SanitizeAggregate()
	if !ok {
		return false
	}
	candidate := *total
	candidate.Add(next)
	candidate, ok = candidate.SanitizeAggregate()
	if !ok {
		return false
	}
	*total = candidate
	return true
}
