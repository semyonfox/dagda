package ingest

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// Qoder and Qoder CN can expose measurements or just credits in the same log.
type Qoder struct{ roots []string }

func NewQoder() *Qoder {
	q := new(Qoder)
	for _, cfg := range []struct{ env, dir string }{{"QODER_CONFIG_DIR", ".qoder"}, {"QODERCN_CONFIG_DIR", ".qoder-cn"}} {
		var root string
		if base := os.Getenv(cfg.env); base != "" {
			root = existingDir(filepath.Join(base, "projects"))
		} else {
			root = homeSubdir(cfg.dir, "projects")
		}
		if root != "" && !slices.Contains(q.roots, root) {
			q.roots = append(q.roots, root)
		}
	}
	return q
}

func (q *Qoder) Agent() model.Agent { return "qoder" }
func (q *Qoder) Roots() []string    { return slices.Clone(q.roots) }
func (q *Qoder) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, q, emit)
}
func (q *Qoder) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	var paths []string
	var failed error
	for _, root := range q.roots {
		err := fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				failed = errors.Join(failed, err)
				return nil
			}
			// project/session.jsonl and project/session/subagents/agent-*.jsonl
			depth := strings.Count(path, "/")
			if d.IsDir() {
				if depth >= 3 || depth == 2 && d.Name() != "subagents" {
					return fs.SkipDir
				}
			} else if d.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") && (depth == 1 || depth == 3 && strings.HasPrefix(d.Name(), "agent-")) {
				paths = append(paths, filepath.Join(root, path))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	logs, err := readLogs(ctx, paths, time.Time{}, logParser{name: "qoder-jsonl-v1", parse: q.parse})
	return logs, errors.Join(failed, err)
}

type qoderRecord struct {
	Type, SessionID, Timestamp, CWD string
	Directories                     []string
	IsSidechain                     bool
	Message                         struct {
		ID, Role, Model string
		Usage           struct {
			Input    *int64 `json:"input_tokens"`
			Output   *int64 `json:"output_tokens"`
			Read     int64  `json:"cache_read_input_tokens"`
			Write    int64  `json:"cache_creation_input_tokens"`
			Creation struct {
				Long int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
		}
	}
}

func (q *Qoder) parse(path string, f io.Reader) ([]model.Record, string, error) {
	child := filepath.Base(filepath.Dir(path)) == "subagents" && strings.HasPrefix(filepath.Base(path), "agent-")
	var project string
	space := newTurnSpace()
	turns := space.free
	var r qoderRecord
	for line := range jsonLines(f) {
		if !usageCandidate(line, workspaceHeader) {
			continue
		}
		r = qoderRecord{}
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.Type == "workspace-directories" {
			project = ""
			if len(r.Directories) == 1 {
				project = r.Directories[0]
			}
			continue
		}
		m := &r.Message
		if r.Type != "assistant" || m.Role != "assistant" || m.ID == "" || r.SessionID == "" {
			continue
		}
		u := &m.Usage
		if u.Input == nil || u.Output == nil || *u.Input < 0 || *u.Output < 0 || u.Read < 0 || u.Write < 0 || u.Creation.Long < 0 || u.Creation.Long > u.Write {
			continue
		}
		usage, ok := (model.Usage{Input: *u.Input, Output: *u.Output, CacheRead: u.Read, CacheWrite: u.Write, CacheWrite1h: u.Creation.Long}).Sanitize()
		stamp := parseTime(r.Timestamp)
		if !ok || usage.IsZero() || stamp.IsZero() {
			continue
		}
		usage.ContextTokens = usage.PromptTokens()
		unpriced := ""
		switch strings.ToLower(m.Model) {
		case "", "auto", "dfmodel", "gfmodel", "qmodel", "qfmodel":
			unpriced = "Qoder did not name the model that served this call"
		}
		// streaming fragments repeat the same message id with updated usage
		turns = model.AppendRecord(turns, model.Turn{
			Agent: q.Agent(), Key: identityKey("qoder", m.ID), SessionID: r.SessionID,
			Project: cmp.Or(r.CWD, project), Subagent: child || r.IsSidechain,
			Usage: usage, Timestamp: stamp, Model: cmp.Or(m.Model, "unknown"), UnpricedReason: unpriced,
		})
	}
	return space.keep(turns), "", nil
}
