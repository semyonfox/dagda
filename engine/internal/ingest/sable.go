package ingest

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Sable records each response in one file. Task summaries repeat those counts
type Sable struct{ path string }

func NewSable() *Sable {
	root := strings.TrimSpace(os.Getenv("SABLE_HOME"))
	if root == "" {
		root = "~/.sable"
	}
	if strings.IndexFunc(root, func(r rune) bool { return r < 33 || r == 127 }) >= 0 {
		return &Sable{}
	}
	root = expandHome(root, homeDir())
	if !filepath.IsAbs(root) {
		return &Sable{}
	}
	path := filepath.Join(root, "usage.jsonl")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return &Sable{path: path}
	}
	return &Sable{}
}

func (s *Sable) Agent() model.Agent                                    { return "sable" }
func (s *Sable) Roots() []string                                       { return oneRoot(s.path) }
func (s *Sable) Scan(ctx context.Context, emit func(model.Turn)) error { return emitLogs(ctx, s, emit) }
func (s *Sable) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	return readLogs(ctx, s.Roots(), time.Time{}, logParser{name: "sable-jsonl-v1", parse: parseSable})
}

type sableRecord struct {
	Schema          int `json:"schema_version"`
	Timestamp       time.Time
	Provider, Model string
	EventID         string `json:"event_id"`
	SessionID       string `json:"session_id"`
	Usage           struct {
		Input     *int64 `json:"input_tokens"`
		Output    *int64 `json:"output_tokens"`
		Read      int64  `json:"cache_read_tokens"`
		Write     int64  `json:"cache_write_tokens"`
		Reasoning int64  `json:"reasoning_tokens"`
		Total     int64  `json:"total_tokens"`
	}
}

func (r *sableRecord) split() (model.Usage, bool) {
	u := &r.Usage
	if u.Total <= 0 || u.Input == nil || u.Output == nil {
		return model.Usage{}, false
	}
	for _, n := range [...]int64{*u.Input, *u.Output, u.Read, u.Write, u.Reasoning} {
		if n < 0 || n > model.MaxPerCallTokens {
			return model.Usage{}, false
		}
	}
	prompt, output := *u.Input, *u.Output
	// Anthropic reports fresh input. OpenAI-compatible inputs include cache reads
	if r.Provider == "anthropic" {
		prompt += u.Read + u.Write
	}
	// Vertex may record thoughts outside the answer. Require the total to agree
	if r.Provider == "google-vertex" && u.Total == prompt+output+u.Reasoning {
		output += u.Reasoning
	}
	if u.Total != prompt+output || u.Read+u.Write > prompt || u.Reasoning > output {
		return model.Usage{}, false
	}
	usage, ok := grossInputUsage(prompt, output, u.Read, u.Write)
	usage.Reasoning = u.Reasoning
	return usage, ok
}

func parseSable(_ string, f io.Reader) ([]model.Record, string, error) {
	var turns []model.Record
	for line := range jsonLines(f) {
		var r sableRecord
		if json.Unmarshal(line, &r) != nil || r.Schema != 1 || r.SessionID == "" || r.EventID == "" {
			continue
		}
		usage, ok := r.split()
		if !ok {
			continue
		}
		if r.Timestamp.IsZero() {
			continue
		}
		turns = model.AppendRecord(turns, model.Turn{
			Agent: "sable", Key: identityKey("sable", r.EventID), SessionID: r.SessionID,
			Timestamp: r.Timestamp, Model: r.Model, Provider: r.Provider, Usage: usage,
		})
	}
	return turns, "", nil
}
