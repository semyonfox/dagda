package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// shutdown totals omit per-request prompt size, so use base pricing for them
func scanCopilotJournals(ctx context.Context, stateRoot string, ledger *copilotLedger) ([]model.Turn, error) {
	if existingDir(stateRoot) == "" {
		return nil, nil
	}
	paths, scanErr := logPaths(ctx, []string{stateRoot}, func(name string) bool { return name == "events.jsonl" })
	sort.Strings(paths)
	addRequest := ledger.journalReader()
	ledger.settled = map[string]bool{}
	var turns []model.Turn
	for _, eventPath := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fileTurns, err := scanCopilotJournal(ctx, eventPath, addRequest, ledger.settled)
		if err != nil {
			scanErr = errors.Join(scanErr, err)
		}
		turns = append(turns, fileTurns...)
	}
	return turns, scanErr
}

type copilotJournalEvent struct {
	Type      string             `json:"type"`
	ID        string             `json:"id"`
	AgentID   string             `json:"agentId"`
	Timestamp string             `json:"timestamp"`
	Data      copilotJournalData `json:"data"`
}

func (e *copilotJournalEvent) request(when time.Time) (model.Turn, bool) {
	if e.ID == "" || when.IsZero() || e.Data.Usage == nil {
		return model.Turn{}, false
	}
	u := e.Data.Usage
	name, source := strings.TrimSpace(u.Model), u.Accounting.Session
	usage, _, ok := normalizeCopilotUsage(u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheWriteTokens, u.ReasoningTokens)
	if name == "" || source == "" || !ok || usage.IsZero() {
		return model.Turn{}, false
	}
	return model.Turn{
		Key: identityKey("copilot-event", e.ID), Agent: model.AgentCopilot, SessionID: source,
		Model: name, Provider: "github-copilot", Timestamp: when, Subagent: e.AgentID != "", Usage: usage,
	}, true
}

type copilotJournalData struct {
	Success bool `json:"success"`
	Usage   *struct {
		copilotJournalTokenUsage
		Model      string `json:"model"`
		Accounting struct {
			Session string `json:"sourceSessionId"`
		} `json:"accounting"`
	} `json:"usage"`
	SessionID        string                        `json:"sessionId"`
	SessionStartTime json.RawMessage               `json:"sessionStartTime"`
	ModelMetrics     map[string]copilotModelMetric `json:"modelMetrics"`
}

type copilotModelMetric struct {
	Model string                   `json:"model"`
	Usage copilotJournalTokenUsage `json:"usage"`
}

type copilotJournalTokenUsage struct {
	InputTokens         int64 `json:"inputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	CacheReadTokens     int64 `json:"cacheReadTokens"`
	CacheWriteTokens    int64 `json:"cacheWriteTokens"`
	CacheCreationTokens int64 `json:"cacheCreationTokens"`
	ReasoningTokens     int64 `json:"reasoningTokens"`
}

type copilotCumulativeUsage struct {
	input, output, cacheRead, cacheWrite, reasoning int64
}

func scanCopilotJournal(ctx context.Context, eventPath string, addRequest func(model.Turn), settled map[string]bool) ([]model.Turn, error) {
	f, err := os.Open(eventPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	pathSessionID := filepath.Base(filepath.Dir(eventPath))
	previous := make(map[string]copilotCumulativeUsage)
	sequence := make(map[string]int)
	// a shutdown covers every request written before it in the same file,
	// including those of a subagent or the session this one was copied from
	requests := make(map[string][]model.Turn)
	recorded := make(map[string]bool)
	lastTimestamp := time.Time{}
	resetPending := false
	var turns []model.Turn
	var scanErr error
	for line := range jsonLines(f) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var event copilotJournalEvent
		if json.Unmarshal(line, &event) != nil {
			if event.Type == "session.shutdown" || event.Type == "session.usage_record" {
				scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q has an unreadable %s", pathSessionID, event.Type))
			}
			continue
		}
		timestamp := parseCopilotStoreTime(event.Timestamp)
		if !timestamp.IsZero() {
			lastTimestamp = timestamp
		}
		if event.Type == "session.usage_record" {
			if request, ok := event.request(timestamp); ok {
				addRequest(request)
				if !recorded[request.Key] {
					recorded[request.Key] = true
					name := strings.ToLower(request.Model)
					requests[name] = append(requests[name], request)
				}
			}
			continue
		}
		if event.Type == "session.compaction_complete" {
			if event.Data.Success {
				previous = make(map[string]copilotCumulativeUsage)
				resetPending = true
			}
			continue
		}
		if event.Type != "session.shutdown" {
			continue
		}
		data := event.Data
		if len(data.ModelMetrics) == 0 {
			continue
		}
		sessionID := cmp.Or(data.SessionID, pathSessionID)
		if timestamp.IsZero() {
			timestamp = lastTimestamp
		}
		if timestamp.IsZero() {
			timestamp = copilotJSONEpoch(data.SessionStartTime)
		}
		if sessionID == "" {
			continue
		}
		models := make([]string, 0, len(data.ModelMetrics))
		for modelID := range data.ModelMetrics {
			models = append(models, modelID)
		}
		sort.Strings(models)
		for _, mapModel := range models {
			metric := data.ModelMetrics[mapModel]
			modelID := cmp.Or(strings.TrimSpace(metric.Model), strings.TrimSpace(mapModel))
			if modelID == "" {
				modelID = "unknown"
			}
			cacheWrite := metric.Usage.CacheWriteTokens
			if cacheWrite == 0 {
				cacheWrite = metric.Usage.CacheCreationTokens
			}
			current := copilotCumulativeUsage{
				input: metric.Usage.InputTokens, output: metric.Usage.OutputTokens,
				cacheRead: metric.Usage.CacheReadTokens, cacheWrite: cacheWrite,
				reasoning: metric.Usage.ReasoningTokens,
			}
			modelKey := strings.ToLower(modelID)
			prior, hasPrior := previous[modelKey]
			delta := current
			if hasPrior {
				decreased, increased := copilotCounterDirections(current, prior)
				switch {
				case decreased && increased:
					scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q model %q has mixed-direction cumulative shutdown counters; ambiguous snapshot excluded", sessionID, modelID))
					continue
				case decreased:
					scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q model %q reset cumulative shutdown counters; aggregate history may be incomplete", sessionID, modelID))
				default:
					delta = copilotCumulativeDelta(current, prior)
				}
			}
			if resetPending {
				scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q compacted before a shutdown aggregate; pre-compaction usage may be missing", sessionID))
			}
			if timestamp.IsZero() {
				scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q model %q has no usable shutdown timestamp", sessionID, modelID))
				continue
			}
			usage, reason := copilotAggregateUsage(delta)
			if reason != "" {
				scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q model %q has invalid shutdown usage (%s)", sessionID, modelID, reason))
				continue
			}
			// a rejected cumulative snapshot cannot become a baseline or later deltas can overlap counted usage
			previous[modelKey] = current
			if usage.IsZero() {
				continue
			}
			sequence[modelKey]++
			var coverage *model.Coverage
			if covered := requests[modelKey]; len(covered) != 0 {
				coverage = new(model.Coverage)
				delete(requests, modelKey)
				var sum model.Usage
				for i := range covered {
					settled[covered[i].Key] = true
					coverage.Included = append(coverage.Included, covered[i].Key)
					sum.Add(covered[i].Usage)
				}
				if sum.Reasoning > usage.Reasoning || !coversUsage(usage, sum) || usage.Reasoning-sum.Reasoning > usage.Output-sum.Output {
					scanErr = errors.Join(scanErr, fmt.Errorf("Copilot session %q model %q request records do not reconcile componentwise with a shutdown total, exact records kept", sessionID, modelID))
					sum = usage
				}
				usage.Input -= sum.Input
				usage.Output -= sum.Output
				usage.CacheRead -= sum.CacheRead
				usage.CacheWrite -= sum.CacheWrite
				usage.Reasoning -= sum.Reasoning
			}
			var key string
			switch {
			case event.ID != "":
				key = identityKey("copilot-shutdown-event", event.ID, modelKey)
			case sequence[modelKey] > 1:
				key = identityKey("copilot-shutdown", sessionID, modelID, strconv.Itoa(sequence[modelKey]))
			default:
				key = identityKey("copilot-shutdown", sessionID, modelID)
			}
			turns = append(turns, model.Turn{
				Key:       key,
				SessionID: sessionID,
				Agent:     model.AgentCopilot,
				Timestamp: timestamp,
				Model:     modelID,
				Provider:  "github-copilot",
				Usage:     usage,
				Subagent:  event.AgentID != "",
				Aggregate: true,
				Coverage:  coverage,
			})
		}
		resetPending = false
	}
	return turns, scanErr
}

func copilotCounterDirections(current, previous copilotCumulativeUsage) (decreased, increased bool) {
	currentBuckets := [...]int64{current.input, current.output, current.cacheRead, current.cacheWrite, current.reasoning}
	previousBuckets := [...]int64{previous.input, previous.output, previous.cacheRead, previous.cacheWrite, previous.reasoning}
	for i := range currentBuckets {
		decreased = decreased || currentBuckets[i] < previousBuckets[i]
		increased = increased || currentBuckets[i] > previousBuckets[i]
	}
	return decreased, increased
}

func copilotCumulativeDelta(current, previous copilotCumulativeUsage) copilotCumulativeUsage {
	return copilotCumulativeUsage{
		input: current.input - previous.input, output: current.output - previous.output,
		cacheRead:  current.cacheRead - previous.cacheRead,
		cacheWrite: current.cacheWrite - previous.cacheWrite,
		reasoning:  current.reasoning - previous.reasoning,
	}
}

func copilotAggregateUsage(raw copilotCumulativeUsage) (model.Usage, string) {
	for _, count := range []int64{raw.input, raw.output, raw.cacheRead, raw.cacheWrite, raw.reasoning} {
		if count < 0 {
			return model.Usage{}, "negative cumulative delta"
		}
	}
	if raw.cacheRead > raw.input || raw.cacheWrite > raw.input-raw.cacheRead {
		return model.Usage{}, "cache tokens exceed cache-inclusive input"
	}
	if raw.reasoning > raw.output {
		return model.Usage{}, "reasoning tokens exceed output tokens"
	}
	usage, ok := (model.Usage{
		Input: raw.input - raw.cacheRead - raw.cacheWrite, Output: raw.output,
		CacheRead: raw.cacheRead, CacheWrite: raw.cacheWrite, Reasoning: raw.reasoning,
	}).SanitizeAggregate()
	if !ok {
		return model.Usage{}, "usage overflows aggregate accounting"
	}
	return usage, ""
}

func copilotJSONEpoch(raw json.RawMessage) time.Time {
	if len(raw) == 0 {
		return time.Time{}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return parseCopilotStoreTime(text)
	}
	var value int64
	if json.Unmarshal(raw, &value) == nil {
		return copilotEpoch(value)
	}
	return time.Time{}
}
