package ingest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// a fork retains event ids. The SQLite rows have local numeric ids and
// sometimes only second precision, and are stamped separately, so match
// those calls one for one with the nearest
func (l *copilotLedger) journalReader() func(model.Turn) {
	type request struct {
		model, session string
		input, output  int64
	}
	match := func(t model.Turn) request {
		return request{strings.ToLower(t.Model), t.SessionID, t.Usage.PromptTokens(), t.Usage.Output}
	}
	var stored map[request][]int
	var seen map[string]bool
	return func(t model.Turn) {
		if seen == nil {
			seen = make(map[string]bool)
			stored = make(map[request][]int, len(l.turns))
			for i, call := range l.turns {
				k := match(call)
				stored[k] = append(stored[k], i)
			}
		}
		if seen[t.Key] {
			return
		}
		seen[t.Key] = true
		key, best := match(t), -1
		var gap time.Duration
		for n, i := range stored[key] {
			d := copilotDrift(l.turns[i].Timestamp, t.Timestamp)
			if d <= maxCopilotDrift && (best < 0 || d < gap) {
				best, gap = n, d
			}
		}
		if best >= 0 {
			i := stored[key][best]
			stored[key] = slices.Delete(stored[key], best, best+1)
			l.turns[i].Key = t.Key
			l.turns[i].Subagent = t.Subagent
			return
		}
		l.exact[copilotSessionModelKey(t.SessionID, t.Model)] = true
		if cap(l.turns) == len(l.turns) && len(l.turns) >= minTurnSpace {
			l.turns = growLog(l.turns)
		}
		l.turns = append(l.turns, t)
	}
}

const maxCopilotDrift = 2 * time.Second

func copilotDrift(a, b time.Time) time.Duration {
	if a.Unix() == b.Unix() {
		return 0
	}
	return a.Sub(b).Abs()
}

// ADR-0002
func reconcileCopilotUsage(ledger copilotLedger, shutdown []model.Turn) ([]model.Turn, error) {
	if len(shutdown) == 0 && len(ledger.invalid) == 0 {
		return ledger.turns, nil
	}
	ledgerByPair := make(map[string][]model.Turn)
	ledgerBySession := make(map[string][]model.Turn)
	for _, turn := range ledger.turns {
		if ledger.settled[turn.Key] {
			continue
		}
		pair := copilotSessionModelKey(turn.SessionID, turn.Model)
		ledgerByPair[pair] = append(ledgerByPair[pair], turn)
		ledgerBySession[turn.SessionID] = append(ledgerBySession[turn.SessionID], turn)
	}

	// forks copy earlier snapshots with their original event ids. Each
	// file needs them to compute its next delta, but only one may be
	// reconciled with requests. Prefer the file holding most of them, then
	// the session holding those rows
	if len(shutdown) > 1 {
		seen := make(map[string]int, len(shutdown))
		unique := shutdown[:0]
		for _, t := range shutdown {
			if i, ok := seen[t.Key]; ok {
				more := len(included(&t)) - len(included(&unique[i]))
				if more > 0 || more == 0 && len(ledgerBySession[t.SessionID]) != 0 && len(ledgerBySession[unique[i].SessionID]) == 0 {
					unique[i] = t
				}
				continue
			}
			seen[t.Key] = len(unique)
			unique = append(unique, t)
		}
		shutdown = unique
	}
	// a total with nothing left over was only here to replace its copies
	shutdown = slices.DeleteFunc(shutdown, func(t model.Turn) bool { return t.Usage.IsZero() })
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

		if invalid, bad := ledger.invalid[pair]; bad && !ledger.exact[pair] {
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
		if ledger.exact[pair] {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q model %q has an invalid request row (%s), using its journal", invalid.session, invalid.model, invalid.reason))
			continue
		}
		reconcileErr = errors.Join(reconcileErr, fmt.Errorf("Copilot session %q model %q has an invalid request row (%s) and no shutdown aggregate; request group excluded", invalid.session, invalid.model, invalid.reason))
	}
	return kept, reconcileErr
}

func included(t *model.Turn) []string {
	if t.Coverage == nil {
		return nil
	}
	return t.Coverage.Included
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
	var included []string
	for _, turn := range shutdown {
		if turn.Coverage != nil {
			included = append(included, turn.Coverage.Included...)
		}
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
	latest.Coverage = &model.Coverage{Shutdown: &cumulative, Included: included}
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
