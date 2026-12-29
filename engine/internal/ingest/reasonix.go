package ingest

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Reasonix reads the daily statistics files, which its own usage page treats
// as authoritative. They name no session or project.
type Reasonix struct{ root string }

func NewReasonix() *Reasonix {
	for _, name := range []string{"REASONIX_STATE_HOME", "REASONIX_HOME"} {
		if dir := os.Getenv(name); filepath.IsAbs(dir) {
			return &Reasonix{root: existingDir(filepath.Join(dir, "stats"))}
		}
	}
	if runtime.GOOS == "windows" {
		return &Reasonix{root: existingDir(filepath.Join(os.Getenv("APPDATA"), "reasonix", "stats"))}
	}
	return &Reasonix{root: homeSubdir(".reasonix", "stats")}
}

func (r *Reasonix) Agent() model.Agent { return model.Agent("reasonix") }
func (r *Reasonix) Roots() []string    { return oneRoot(r.root) }

type reasonixRecord struct {
	Timestamp  string `json:"ts"`
	Model      string `json:"model"`
	Prompt     int64  `json:"prompt"`
	Completion int64  `json:"completion"`
	Reasoning  int64  `json:"reasoning"`
	CacheHit   int64  `json:"cache_hit"`
	CacheWrite int64  `json:"cache_write"`
	Requests   int64  `json:"requests"`
	Estimated  bool   `json:"estimated"`
	Turn       bool   `json:"turn"`
}

func (r *Reasonix) Scan(ctx context.Context, emit func(model.Turn)) error {
	if r.root == "" {
		return nil
	}
	return mapFiles(ctx, globJSONL(filepath.Join(r.root, "*.jsonl")), r.scanFile, emit)
}

func (r *Reasonix) scanFile(path string) []model.Turn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	day := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	var turns []model.Turn
	for line := range jsonLines(f) {
		var rec reasonixRecord
		// estimated counts were reconstructed, not reported by the provider
		if json.Unmarshal(line, &rec) != nil || rec.Turn || rec.Estimated {
			continue
		}
		usage, ok := grossInputUsage(rec.Prompt, rec.Completion, rec.CacheHit, rec.CacheWrite)
		if !ok {
			continue
		}
		usage.Reasoning = min(max(rec.Reasoning, 0), usage.Output)
		provider, modelID, routed := strings.Cut(rec.Model, "/")
		if !routed {
			provider, modelID = "", rec.Model
		}
		turns = append(turns, model.Turn{
			Key:       identityKey("reasonix", rec.Timestamp, rec.Model, strconv.FormatInt(rec.Prompt, 10), strconv.FormatInt(rec.Completion, 10)),
			SessionID: day, Agent: r.Agent(), Timestamp: parseTime(rec.Timestamp),
			Model: cmp.Or(modelID, "unknown"), Provider: provider, Usage: usage, Aggregate: rec.Requests > 1,
		})
	}
	return turns
}
