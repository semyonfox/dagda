package ingest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func grokLegacyFallbacks(ctx context.Context, root string, usagePaths []string) ([]grokLedger, error) {
	var ledgers []grokLedger
	authoritativeDirs := make(map[string]bool, len(usagePaths))
	for _, path := range usagePaths {
		authoritativeDirs[filepath.Dir(path)] = true
	}
	paths, scanErr := logPaths(ctx, []string{root}, func(name string) bool { return name == "updates.jsonl" })
	sort.Strings(paths)
	root = realDir(root)
	for _, path := range paths {
		if authoritativeDirs[filepath.Dir(path)] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ledgers, errors.Join(scanErr, err)
		}
		summary, _ := decodeGrokJSON[grokSessionSummary](filepath.Join(filepath.Dir(path), "summary.json"))
		ledger, err := readGrokLegacy(path, summary)
		if err != nil {
			scanErr = errors.Join(scanErr, err)
			continue
		}
		if len(ledger.usage.Turns) == 0 {
			continue
		}
		if ledger.sessionID == "" {
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				rel = filepath.Dir(path)
			}
			ledger.sessionID = "directory:" + filepath.ToSlash(rel)
		}
		ledgers = append(ledgers, ledger)
	}
	return ledgers, scanErr
}

func readGrokLegacy(path string, summary grokSessionSummary) (grokLedger, error) {
	f, err := os.Open(path)
	if err != nil {
		return grokLedger{}, err
	}
	defer f.Close()
	ledger := grokLedger{sessionID: summary.Info.ID, project: summary.Info.CWD, kind: summary.SessionKind, parentID: summary.ParentSessionID, path: path, summary: summary}
	type completion struct {
		prompt string
		ms     int64
	}
	seen := map[completion]int{}
	var models map[string]grokUsageSummary
	for line := range jsonLines(f) {
		if !bytes.Contains(line, []byte("turn_completed")) && !bytes.Contains(line, []byte(`\u`)) {
			continue
		}
		var record struct {
			Timestamp json.RawMessage `json:"timestamp"`
			Params    struct {
				ID   string `json:"sessionId"`
				Meta struct {
					Timestamp int64 `json:"agentTimestampMs"`
				} `json:"_meta"`
				Update struct {
					Kind   string            `json:"sessionUpdate"`
					Prompt string            `json:"prompt_id"`
					Usage  *grokUsageSummary `json:"usage"`
				} `json:"update"`
			} `json:"params"`
		}
		clear(models)
		record.Params.Update.Usage = &grokUsageSummary{ModelUsage: models}
		if json.Unmarshal(line, &record) != nil || record.Params.Update.Kind != "turn_completed" || record.Params.Update.Usage == nil {
			continue
		}
		if ledger.sessionID == "" {
			ledger.sessionID = record.Params.ID
		}
		update := record.Params.Update
		ms := record.Params.Meta.Timestamp
		if ms == 0 {
			stamp, _ := strconv.ParseFloat(string(record.Timestamp), 64)
			if stamp <= 1e12 {
				stamp *= 1000
			}
			if stamp > 0 && stamp < 253402300800000 {
				ms = int64(stamp)
			}
		}
		if ms < 0 || ms >= 253402300800000 {
			ms = 0
		}
		if u, _, ok := normalizeGrokLegacyUsage(*update.Usage); !ok || u.IsZero() && len(update.Usage.ModelUsage) == 0 {
			continue
		}
		// a resumed process starts assigning prompt ids again
		key := completion{update.Prompt, ms}
		idx, exists := seen[key]
		if !exists || update.Prompt == "" {
			idx = len(ledger.usage.Turns)
			if update.Prompt == "" {
				update.Prompt = "ordinal:" + strconv.Itoa(idx)
			} else {
				seen[key] = idx
			}
			ledger.usage.Turns = append(ledger.usage.Turns, grokTurnUsage{})
		}
		// reuse the common single-model map once its label is on the row
		models = update.Usage.ModelUsage
		update.Usage.legacyModel()
		if len(update.Usage.ModelUsage) > 0 {
			models = nil
		}
		row := grokTurnUsage{promptID: update.Prompt, TurnNumber: int64(idx + 1), grokUsageSummary: *update.Usage}
		if ms > 0 {
			row.EndedAt = time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
		}
		ledger.usage.Turns[idx] = row
	}
	return ledger, nil
}

// a single non-empty model identifies the turn even when its own
// counters are partial. Keep the more complete top-level counts
func (u *grokUsageSummary) legacyModel() {
	if len(u.ModelUsage) != 1 || u.InputTokens == 0 && u.OutputTokens == 0 {
		return
	}
	for modelID, part := range u.ModelUsage {
		if part.InputTokens > 0 || part.OutputTokens > 0 {
			u.PrimaryModelID = modelID
			u.UsageIsIncomplete = u.UsageIsIncomplete || part.UsageIsIncomplete
		}
	}
	u.ModelUsage = nil
}

func normalizeGrokLegacyUsage(source grokUsageSummary) (model.Usage, string, bool) {
	if source.InputTokens < 0 || source.OutputTokens < 0 || source.CachedReadTokens < 0 ||
		source.CacheCreationTokens < 0 || source.ReasoningTokens < 0 {
		return model.Usage{}, "", false
	}
	usage, ok := (model.Usage{
		Input: source.InputTokens, Output: source.OutputTokens,
		CacheRead: source.CachedReadTokens, CacheWrite: source.CacheCreationTokens,
		Reasoning: source.ReasoningTokens,
	}).SanitizeAggregate()
	if !ok {
		return model.Usage{}, "", false
	}
	if source.CachedReadTokens > source.InputTokens ||
		source.CacheCreationTokens > source.InputTokens-source.CachedReadTokens {
		fallback, ok := (model.Usage{
			Unclassified: source.InputTokens,
			Output:       source.OutputTokens,
			Reasoning:    min(source.ReasoningTokens, source.OutputTokens),
		}).SanitizeAggregate()
		return fallback, "Grok cache subsets exceed reported gross input", ok
	}
	usage.Input = source.InputTokens - source.CachedReadTokens - source.CacheCreationTokens
	if usage.Reasoning > usage.Output {
		usage.Reasoning = usage.Output
	}
	return usage, "", true
}
