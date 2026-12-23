package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func scanGrokLegacyFallbacks(ctx context.Context, root string, usagePaths []string, emit func(model.Turn)) error {
	authoritativeDirs := make(map[string]bool, len(usagePaths))
	for _, path := range usagePaths {
		authoritativeDirs[filepath.Dir(path)] = true
	}
	var paths []string
	var scanErr error
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			scanErr = errors.Join(scanErr, walkErr)
			return nil
		}
		if entry.IsDir() || entry.Name() != "updates.jsonl" || entry.Type()&fs.ModeSymlink != 0 || authoritativeDirs[filepath.Dir(path)] {
			return nil
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return errors.Join(scanErr, err)
	}
	sort.Strings(paths)
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return errors.Join(scanErr, err)
		}
		summary, _ := decodeGrokJSON[grokSessionSummary](filepath.Join(filepath.Dir(path), "summary.json"))
		sessionID := summary.Info.ID
		if sessionID == "" {
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				rel = filepath.Dir(path)
			}
			sessionID = "directory:" + filepath.ToSlash(rel)
		}
		if err := scanGrokLegacy(path, sessionID, summary, emit); err != nil {
			scanErr = errors.Join(scanErr, err)
		}
	}
	return scanErr
}

func scanGrokLegacy(path, sessionID string, summary grokSessionSummary, emit func(model.Turn)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	seen := make(map[string]model.Turn)
	ordinal := 0
	for line := range jsonLines(f) {
		var record struct {
			Params struct {
				Update struct {
					Kind   string            `json:"sessionUpdate"`
					Prompt string            `json:"prompt_id"`
					Usage  *grokUsageSummary `json:"usage"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &record) != nil || record.Params.Update.Kind != "turn_completed" || record.Params.Update.Usage == nil {
			continue
		}
		source := *record.Params.Update.Usage
		usage, reason, ok := normalizeGrokLegacyUsage(source)
		if !ok || usage.IsZero() {
			continue
		}
		promptID := record.Params.Update.Prompt
		if promptID == "" {
			ordinal++
			promptID = strconv.Itoa(ordinal)
		}
		modelID := "unknown"
		if len(source.ModelUsage) == 1 {
			for candidate := range source.ModelUsage {
				if candidate != "" {
					modelID = candidate
				}
			}
		}
		if modelID == "unknown" {
			reason = appendGrokReason(reason, "Legacy Grok usage does not identify exactly one model")
		}
		if source.UsageIsIncomplete {
			reason = appendGrokReason(reason, "Grok marks this usage incomplete; token totals may under-count subagents")
		}
		// Legacy completion notifications carry no per-turn timestamp. Session
		// metadata describes the whole session and cannot safely date this call.
		stamp := time.Time{}
		reason = appendGrokReason(reason, "Legacy Grok usage has no native completion timestamp; historical pricing is unavailable")
		seen[promptID] = model.Turn{
			Key: identityKey("grok-legacy", sessionID, promptID), SessionID: sessionID,
			Agent: model.AgentGrok, Timestamp: stamp, Model: modelID, Provider: "grok",
			Project: summary.Info.CWD, Usage: usage, Aggregate: true, UnpricedReason: reason,
		}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		emit(seen[key])
	}
	return nil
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
