package ingest

import (
	"cmp"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Raven struct{ dir string }

func NewRaven() *Raven {
	root := expandHome(cmp.Or(os.Getenv("RAVEN_HOME"), "~/.raven"), homeDir())
	if !filepath.IsAbs(root) {
		return &Raven{}
	}
	return &Raven{dir: existingDir(filepath.Join(root, "telemetry"))}
}

func (r *Raven) Agent() model.Agent                                    { return "raven" }
func (r *Raven) Roots() []string                                       { return oneRoot(r.dir) }
func (r *Raven) Scan(ctx context.Context, emit func(model.Turn)) error { return emitLogs(ctx, r, emit) }
func (r *Raven) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if r.dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		if _, err := time.Parse("usage-2006-01-02.jsonl", entry.Name()); err == nil {
			paths = append(paths, filepath.Join(r.dir, entry.Name()))
		}
	}
	return readLogs(ctx, paths, time.Time{}, logParser{name: "raven-usage-v2", parse: parseRaven})
}

type ravenCall struct {
	Schema    int    `json:"schema_version"`
	Kind      string `json:"_type"`
	Stamp     string `json:"ts"`
	Session   string `json:"session_key"`
	Root      string `json:"root_session_key"`
	Finish    string `json:"finish_reason"`
	Model     string
	Input     *int64 `json:"input_tokens"`
	Output    *int64 `json:"output_tokens"`
	Read      int64  `json:"cache_read_tokens"`
	Write     int64  `json:"cache_write_tokens"`
	Reasoning int64  `json:"reasoning_tokens"`
}

func parseRaven(path string, f io.Reader) ([]model.Record, string, error) {
	space := newTurnSpace()
	turns := space.free
	day := filepath.Base(path)
	lineNo := 0
	for line := range jsonLines(f) {
		lineNo++
		var c ravenCall
		if json.Unmarshal(line, &c) != nil || c.Schema != 2 || c.Kind != "" || c.Input == nil || c.Output == nil {
			continue
		}
		// the ACP bridge writes a whole delegated turn without a finish reason.
		// its provider can also have a native log. Raven's own child calls carry the reason
		if c.Root != "" && c.Finish == "" && strings.HasPrefix(c.Session, c.Root+":subagent:") {
			continue
		}
		at, err := time.Parse(time.RFC3339, c.Stamp)
		if err != nil || at.IsZero() {
			continue
		}
		// input is already fresh and reasoning is part of output
		u := model.Usage{Input: *c.Input, Output: *c.Output, CacheRead: c.Read, CacheWrite: c.Write, Reasoning: c.Reasoning}
		if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.Reasoning < 0 || u.Reasoning > u.Output {
			continue
		}
		u, ok := u.Sanitize()
		if !ok || u.IsZero() {
			continue
		}
		u.ContextTokens = u.PromptTokens()
		if len(turns) == cap(turns) {
			turns = growLog(turns)
		}
		// the writer has no response ID. Calls sharing a timestamp stay distinct
		turns = model.AppendRecord(turns, model.Turn{
			Agent: "raven", Timestamp: at, Model: c.Model, Usage: u, SessionID: cmp.Or(c.Root, c.Session),
			Key:      identityKey("raven", day, c.Session, c.Stamp, strconv.Itoa(lineNo)),
			Subagent: c.Root != "" && c.Session != "" && c.Session != c.Root,
		})
	}
	return space.keep(turns), "", nil
}
