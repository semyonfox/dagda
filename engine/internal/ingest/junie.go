package ingest

import (
	"context"
	"io"
	"path/filepath"
	"strconv"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Junie struct{ root string }

func NewJunie() *Junie { return &Junie{root: homeSubdir(".junie", "sessions")} }

func (j *Junie) Agent() model.Agent { return model.Agent("junie") }
func (j *Junie) Roots() []string    { return oneRoot(j.root) }

type junieRecord struct {
	Timestamp int64 `json:"timestampMs"`
	Event     struct {
		AgentEvent struct {
			Kind       string `json:"kind"`
			ModelUsage []struct {
				Model      string `json:"model"`
				Provider   string `json:"provider"`
				Input      int64  `json:"inputTokens"`
				Output     int64  `json:"outputTokens"`
				CacheRead  int64  `json:"cacheInputTokens"`
				CacheWrite int64  `json:"cacheCreateTokens"`
			} `json:"modelUsage"`
		} `json:"agentEvent"`
	} `json:"event"`
}

func (j *Junie) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, j, emit)
}

func (j *Junie) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if j.root == "" {
		return nil, nil
	}
	paths := globJSONL(filepath.Join(j.root, "*", "events.jsonl"))
	return readLogs(ctx, paths, time.Time{}, logParser{name: "junie-v1", parse: j.parse})
}

func (j *Junie) parse(path string, f io.Reader) ([]model.Record, string, error) {
	session := filepath.Base(filepath.Dir(path))
	space := newTurnSpace()
	turns := space.free
	var r junieRecord
	for line := range jsonLines(f) {
		// state snapshots are large and carry no usage
		if !usageCandidate(line, junieHeader) {
			continue
		}
		r = junieRecord{}
		if json.Unmarshal(line, &r) != nil || r.Event.AgentEvent.Kind != "LlmResponseMetadataEvent" {
			continue
		}
		for i, u := range r.Event.AgentEvent.ModelUsage {
			usage, ok := (model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}).Sanitize()
			if !ok || usage.IsZero() || u.Model == "" {
				continue
			}
			usage.ContextTokens = usage.PromptTokens()
			key := ""
			if r.Timestamp > 0 {
				key = identityKey("junie", session, strconv.FormatInt(r.Timestamp, 10), strconv.Itoa(i))
			}
			turns = model.AppendRecord(turns, model.Turn{
				Key: key, SessionID: session, Agent: j.Agent(), Timestamp: unixMillis(r.Timestamp),
				Model: u.Model, Provider: u.Provider, Usage: usage,
			})
		}
	}
	return space.keep(turns), "", nil
}
