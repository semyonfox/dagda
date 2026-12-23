package ingest

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func scanCopilotVSCode(ctx context.Context, roots []string, emit func(model.Turn)) (found bool, err error) {
	paths, err := copilotVSCodeSessionPaths(ctx, roots)
	if err != nil {
		return false, err
	}
	if len(paths) == 0 {
		return false, nil
	}

	var candidates []model.Turn
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		state, ok, err := copilotVSCodeSessionState(ctx, path)
		if err != nil {
			return true, err
		}
		if !ok {
			continue
		}
		candidates = append(candidates, copilotVSCodeTurns(state)...)
	}
	for _, turn := range copilotVSCodeMostCompleteTurns(candidates) {
		emit(turn)
	}
	return true, nil
}

// session migration can duplicate files. keep the first attribution and the most complete usage
func copilotVSCodeMostCompleteTurns(candidates []model.Turn) []model.Turn {
	seen := make(map[string]int, len(candidates))
	var turns []model.Turn
	for _, turn := range candidates {
		if turn.Key == "" {
			turns = append(turns, turn)
			continue
		}
		if index, duplicate := seen[turn.Key]; duplicate {
			if moreCompleteUsage(turn.Usage, turns[index].Usage) {
				turns[index].Usage = turn.Usage
			}
			continue
		}
		seen[turn.Key] = len(turns)
		turns = append(turns, turn)
	}
	return turns
}

func copilotVSCodeTurns(state map[string]any) []model.Turn {
	sessionID, _ := state["sessionId"].(string)
	if sessionID == "" {
		return nil
	}
	requests, ok := state["requests"].([]any)
	if !ok {
		return nil
	}

	var turns []model.Turn
	for _, rawRequest := range requests {
		request, ok := rawRequest.(map[string]any)
		if !ok || !copilotVSCodeIsCopilotRequest(request) || !copilotVSCodeTerminal(request) {
			continue
		}
		requestID, _ := request["requestId"].(string)
		responseID, _ := request["responseId"].(string)
		if requestID == "" || responseID == "" {
			continue
		}
		timestamp := copilotVSCodeTimestamp(request)
		if timestamp.IsZero() {
			continue
		}
		totals, ok := copilotVSCodeModelTotals(request["modelTotals"])
		if !ok {
			continue
		}
		for _, total := range totals {
			if total.input < total.cached {
				continue
			}
			usage := model.Usage{
				Input:     total.input - total.cached,
				CacheRead: total.cached,
				Output:    total.output,
			}
			if usage.IsZero() {
				continue
			}
			turns = append(turns, model.Turn{
				Key:       identityKey("copilot-vscode-response", requestID, responseID, total.model),
				SessionID: sessionID,
				Agent:     model.AgentCopilot,
				Timestamp: timestamp,
				Model:     total.model,
				Provider:  "github-copilot",
				Usage:     usage,
				// modelTotals combines every call in the logical request, including
				// subagents. It cannot safely select a single-call context tier.
				Aggregate: true,
			})
		}
	}
	return turns
}

const (
	copilotVSCodeAgentPrefix      = "github.copilot."
	copilotVSCodeAgentHostCopilot = "agent-host-copilot"
)

func copilotVSCodeIsCopilotRequest(request map[string]any) bool {
	agent, ok := request["agent"].(map[string]any)
	if !ok {
		return false
	}
	id, _ := agent["id"].(string)
	return strings.HasPrefix(id, copilotVSCodeAgentPrefix) ||
		id == copilotVSCodeAgentHostCopilot
}

func copilotVSCodeTerminal(request map[string]any) bool {
	if rawState, exists := request["modelState"]; exists {
		state, ok := rawState.(map[string]any)
		if !ok {
			return false
		}
		value, ok := copilotVSCodeInteger(state["value"])
		return ok && (value == 1 || value == 2 || value == 3)
	}
	if canceled, _ := request["isCanceled"].(bool); canceled {
		return false
	}
	response, hasResponse := request["response"]
	return hasResponse && response != nil
}

type copilotVSCodeModelTotal struct {
	model  string
	input  int64
	cached int64
	output int64
}

func copilotVSCodeModelTotals(value any) ([]copilotVSCodeModelTotal, bool) {
	rows, ok := value.([]any)
	if !ok {
		return nil, false
	}
	totals := make([]copilotVSCodeModelTotal, 0, len(rows))
	byModel := make(map[string]int, len(rows))
	for _, rawRow := range rows {
		row, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		modelID, _ := row["model"].(string)
		input, inputOK := copilotVSCodeTokenCount(row["inputTokens"])
		cached, cachedOK := copilotVSCodeTokenCount(row["cachedTokens"])
		output, outputOK := copilotVSCodeTokenCount(row["outputTokens"])
		if strings.TrimSpace(modelID) == "" || !inputOK || !cachedOK || !outputOK || cached > input {
			continue
		}
		if index, exists := byModel[modelID]; exists {
			merged, ok := copilotVSCodeMergeModelTotal(totals[index], input, cached, output)
			if !ok {
				continue
			}
			totals[index] = merged
			continue
		}
		byModel[modelID] = len(totals)
		totals = append(totals, copilotVSCodeModelTotal{model: modelID, input: input, cached: cached, output: output})
	}
	return totals, len(totals) > 0
}

func copilotVSCodeMergeModelTotal(previous copilotVSCodeModelTotal, input, cached, output int64) (copilotVSCodeModelTotal, bool) {
	var ok bool
	if previous.input, ok = copilotVSCodeAddTokens(previous.input, input); !ok {
		return copilotVSCodeModelTotal{}, false
	}
	if previous.cached, ok = copilotVSCodeAddTokens(previous.cached, cached); !ok {
		return copilotVSCodeModelTotal{}, false
	}
	if previous.output, ok = copilotVSCodeAddTokens(previous.output, output); !ok {
		return copilotVSCodeModelTotal{}, false
	}
	return previous, true
}

const copilotVSCodeMaxSafeInteger int64 = 9_007_199_254_740_991

func copilotVSCodeTokenCount(value any) (int64, bool) {
	count, ok := copilotVSCodeInteger(value)
	return count, ok && count >= 0
}

func copilotVSCodeAddTokens(left, right int64) (int64, bool) {
	if left > copilotVSCodeMaxSafeInteger-right {
		return 0, false
	}
	return left + right, true
}

func copilotVSCodeInteger(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	if integer, err := number.Int64(); err == nil {
		return integer, integer >= -copilotVSCodeMaxSafeInteger && integer <= copilotVSCodeMaxSafeInteger
	}
	decimal, err := number.Float64()
	if err != nil || math.IsNaN(decimal) || math.IsInf(decimal, 0) || math.Trunc(decimal) != decimal || decimal < -float64(copilotVSCodeMaxSafeInteger) || decimal > float64(copilotVSCodeMaxSafeInteger) {
		return 0, false
	}
	return int64(decimal), true
}

func copilotVSCodeTimestamp(request map[string]any) time.Time {
	if timestamp := copilotVSCodeTime(request["responseTimestamp"]); !timestamp.IsZero() {
		return timestamp
	}
	if state, ok := request["modelState"].(map[string]any); ok {
		if timestamp := copilotVSCodeTime(state["completedAt"]); !timestamp.IsZero() {
			return timestamp
		}
	}
	return copilotVSCodeTime(request["timestamp"])
}

func copilotVSCodeTime(value any) time.Time {
	if text, ok := value.(string); ok {
		if timestamp := parseTime(text); !timestamp.IsZero() {
			return timestamp
		}
	}
	milliseconds, ok := copilotVSCodeInteger(value)
	if !ok || milliseconds < 946_684_800_000 || milliseconds > 7_258_118_400_000 {
		// ChatSessionStore serializes Date.now() values in milliseconds. Do not
		// guess seconds or nanoseconds from an unknown schema.
		return time.Time{}
	}
	return time.UnixMilli(milliseconds).UTC()
}
