package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Muse struct{ root string }

func NewMuse() *Muse {
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		return &Muse{root: existingDir(filepath.Join(data, "muse", "sessions"))}
	}
	return &Muse{root: homeSubdir(".local", "share", "muse", "sessions")}
}

func (m *Muse) Agent() model.Agent { return "muse" }
func (m *Muse) Roots() []string    { return oneRoot(m.root) }

func (m *Muse) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, m, emit)
}

func (m *Muse) scanLogs(ctx context.Context, since time.Time) ([][]model.Record, error) {
	if m.root == "" {
		return nil, nil
	}
	var paths []string
	var failed error
	err := fs.WalkDir(os.DirFS(m.root), ".", func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			failed = errors.Join(failed, err)
			return nil
		}
		// YYYY/MM/DD/session, optionally followed by subagent/child
		depth := strings.Count(path, "/")
		if entry.IsDir() {
			if depth >= 6 || (depth == 4 && entry.Name() != "subagent") {
				return fs.SkipDir
			}
		} else if entry.Type().IsRegular() && entry.Name() == "session.jsonl" && (depth == 4 || depth == 6) {
			paths = append(paths, filepath.Join(m.root, path))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	logs, err := readLogs(ctx, paths, since, logParser{group: filepath.Dir, name: "muse-jsonl-v1", parse: m.parse})
	return logs, errors.Join(failed, err)
}

type museUsage struct {
	Input       *int64 `json:"input_tokens"`
	Output      *int64 `json:"output_tokens"`
	Total       *int64 `json:"total_tokens"`
	Read        *int64 `json:"cache_read_tokens"`
	Cached      *int64 `json:"cached_tokens"`
	CachedInput *int64 `json:"cached_input_tokens"`
	Write       int64  `json:"cache_write_tokens"`
	Reasoning   int64  `json:"reasoning_tokens"`
}

func (u museUsage) split() (model.Usage, bool) {
	if u.Input == nil || u.Output == nil {
		return model.Usage{}, false
	}
	read := u.Read
	for _, alias := range []*int64{u.Cached, u.CachedInput} {
		if alias != nil {
			if read != nil && *read != *alias {
				return model.Usage{}, false
			}
			read = alias
		}
	}
	prompt, output, cached := *u.Input, *u.Output, int64(0)
	if read != nil {
		cached = *read
	}
	if prompt < 0 || prompt > model.MaxPerCallTokens || output < 0 || output > model.MaxPerCallTokens ||
		cached < 0 || cached > prompt || u.Write < 0 || u.Write > model.MaxPerCallTokens || u.Reasoning < 0 || u.Reasoning > output {
		return model.Usage{}, false
	}
	// require a recorded total to tell whether cache writes are inside the input
	if u.Total == nil && u.Write != 0 {
		return model.Usage{}, false
	}
	if u.Total != nil && *u.Total != prompt+output {
		if *u.Total != prompt+output+u.Write {
			return model.Usage{}, false
		}
		prompt += u.Write
	}
	if cached+u.Write > prompt {
		return model.Usage{}, false
	}
	usage, ok := grossInputUsage(prompt, output, cached, u.Write)
	usage.Reasoning = u.Reasoning
	return usage, ok
}

type museModel string

func (m *museModel) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '{' {
		var desc struct {
			ID string `json:"model_id"`
		}
		if err := json.Unmarshal(raw, &desc); err != nil {
			return err
		}
		*m = museModel(desc.ID)
		return nil
	}
	return json.Unmarshal(raw, (*string)(m))
}

type museRecord struct {
	Schema        int    `json:"schema_version"`
	PayloadSchema int    `json:"payload_schema_version"`
	Type          string `json:"record_type"`
	PayloadType   string `json:"payload_type"`
	ID            string `json:"id"`
	Sequence      *int64 `json:"sequence"`
	RecordedAt    int64  `json:"recorded_at"`
	Stream        struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"stream"`
	Payload struct {
		Kind   string `json:"kind"`
		Record struct {
			Project  string `json:"workspace_root"`
			Provider string `json:"provider_id"`
			Model    string `json:"model_id"`
		} `json:"record"`
		Event struct {
			Kind  string    `json:"kind"`
			Model museModel `json:"model"`
			Usage museUsage `json:"usage"`
		} `json:"event"`
	} `json:"payload"`
}

func (m *Muse) parse(path string, r io.Reader) ([]model.Record, string, error) {
	dir := filepath.Dir(path)
	subagent := filepath.Base(filepath.Dir(dir)) == "subagent"
	var metadata museRecord
	var turns []model.Record
	for line := range jsonLines(r) {
		if !bytes.Contains(line, []byte("_completed")) && !bytes.Contains(line, []byte("runtime.session.metadata")) && !bytes.Contains(line, []byte(`\u`)) {
			continue
		}
		var row museRecord
		if json.Unmarshal(line, &row) != nil || row.Schema != 1 || row.PayloadSchema != 1 || row.Type != "event" || row.Stream.Kind != "session" {
			continue
		}
		if row.PayloadType == "runtime.session.metadata" && row.Payload.Kind == "metadata" {
			metadata = row
			continue
		}
		// workflow_child_lifecycle summarises calls already in the child's own log
		event := row.Payload.Event
		if row.PayloadType != "runtime.session" || row.Payload.Kind != "run" || (event.Kind != "model_completed" && event.Kind != "automated_review_completed") {
			continue
		}
		usage, ok := event.Usage.split()
		if !ok || row.RecordedAt <= 0 || row.RecordedAt > 253402300799999999 {
			continue
		}
		session := cmp.Or(row.Stream.ID, filepath.Base(dir))
		var key string
		switch {
		case row.ID != "":
			key = identityKey("muse", session, row.ID)
		case row.Sequence != nil && *row.Sequence >= 0:
			key = identityKey("muse-sequence", session, strconv.FormatInt(*row.Sequence, 10))
		default:
			continue
		}
		name := strings.TrimSpace(string(event.Model))
		t := model.Turn{
			Key: key, SessionID: session, Agent: m.Agent(), Timestamp: time.UnixMicro(row.RecordedAt).UTC(),
			Subagent: subagent, Model: cmp.Or(name, "unknown"), Usage: usage,
		}
		if metadata.Stream.ID == row.Stream.ID {
			info := metadata.Payload.Record
			t.Project = info.Project
			if name != "" && name == info.Model && info.Provider != "muse" && info.Provider != "unknown" {
				t.Provider = info.Provider
			}
		}
		turns = model.AppendRecord(turns, t)
	}
	return turns, "", nil
}
