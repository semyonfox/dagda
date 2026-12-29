package ingest

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Pi struct {
	root string
	fork model.Agent
}

func NewPi() *Pi     { return &Pi{root: homeSubdir(".pi", "agent", "sessions")} }
func NewFreePi() *Pi { return &Pi{root: homeSubdir(".free-pi", "agent", "sessions"), fork: "free-pi"} }
func NewKimchi() *Pi {
	return &Pi{root: homeSubdir(".config", "kimchi", "harness", "sessions"), fork: "kimchi"}
}

func (p *Pi) Agent() model.Agent { return cmp.Or(p.fork, model.AgentPi) }

func (p *Pi) Roots() []string {
	if p.root == "" {
		return nil
	}
	return []string{p.root}
}

type piUsage struct{ Input, Output, CacheRead, CacheWrite, CacheWrite1h, Reasoning int64 }

func (u *piUsage) measured() model.Usage {
	return model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		CacheWrite1h: u.CacheWrite1h, Reasoning: min(u.Reasoning, u.Output)}
}

type piEvent struct {
	Type, ID, ParentID, Timestamp, CWD, ParentSession, Provider, Model, ResponseID string
	Message                                                                        struct {
		Role, Provider, Model, ResponseID string
		Usage                             *piUsage `json:"usage"`
	} `json:"message"`
	Usage *piUsage `json:"usage"`
}

type piRecord struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	Message   struct {
		Role     string   `json:"role"`
		Provider string   `json:"provider"`
		Model    string   `json:"model"`
		Usage    *piUsage `json:"usage"`
	} `json:"message"`
}

func (p *Pi) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, p, emit)
}

func (p *Pi) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if p.root == "" {
		return nil, nil
	}
	projects, err := os.ReadDir(p.root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, project := range projects {
		if !project.IsDir() {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		dir := filepath.Join(p.root, project.Name())
		root := os.DirFS(dir)
		// a project name can itself contain glob characters
		sessions, _ := fs.Glob(root, "*.jsonl")
		if p.fork == "kimchi" {
			side, _ := fs.Glob(root, "side-chats/*/*.jsonl")
			sessions = append(sessions, side...)
		}
		for _, name := range sessions {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return readPiLogs(ctx, paths, p.Agent())
}

func readPiLogs(ctx context.Context, paths []string, agent model.Agent) ([][]model.Record, error) {
	// a fork in a different folder can copy entries from any older log
	return readLogs(ctx, paths, time.Time{}, logParser{
		name:  string(agent) + "-jsonl-v1",
		parse: func(path string, r io.Reader) ([]model.Record, string, error) { return readPi(path, r, agent), "", nil },
	})
}

func readPi(path string, f io.Reader, agent model.Agent) []model.Record {
	sessionID := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if i := strings.LastIndex(sessionID, "_"); i >= 0 {
		sessionID = sessionID[i+1:]
	}
	// the directory name turns both / and - into -, so it only stands in when
	// the session record has no cwd
	project := decodePiDir(filepath.Base(filepath.Dir(path)))

	space := newTurnSpace()
	turns := space.free
	for r := range piEvents(f, false) {
		if r.Type == "session" && r.CWD != "" {
			project = r.CWD
			continue
		}
		if r.Type != "message" || r.Message.Role != "assistant" || r.Message.Usage == nil {
			continue
		}
		usage, ok := r.Message.Usage.measured().Sanitize()
		if !ok || usage.IsZero() || r.Message.Model == "" {
			continue
		}
		key := ""
		// a fork copies its parent's entries with their id and time unchanged
		if r.ID != "" && r.Timestamp != "" {
			key = string(agent) + "|" + r.ID + "|" + r.Timestamp
		}
		turns = model.AppendRecord(turns, model.Turn{
			Key:       key,
			SessionID: sessionID,
			Agent:     agent,
			Timestamp: parseTime(r.Timestamp),
			Model:     r.Message.Model,
			Provider:  r.Message.Provider,
			Project:   project,
			Usage:     usage,
		})
	}
	return space.keep(turns)
}

func decodePiDir(name string) string {
	if name == "" {
		return ""
	}
	return "/" + strings.Trim(strings.ReplaceAll(name, "-", "/"), "/")
}

// yield borrows the record until the next iteration
func piEvents(f io.Reader, omp bool) iter.Seq[*piEvent] {
	return func(yield func(*piEvent) bool) {
		var row piEvent
		var p piRecord
		headers := sessionHeader
		if omp {
			headers = sessionHeader | modelHeader
		}
		for line := range jsonLines(f) {
			if !usageCandidate(line, headers) {
				continue
			}
			row = piEvent{}
			if omp {
				if json.Unmarshal(line, &row) != nil {
					continue
				}
			} else {
				// ignore fields specific to OMP even when they have another type
				p = piRecord{}
				if json.Unmarshal(line, &p) != nil {
					continue
				}
				row.Type, row.ID, row.Timestamp, row.CWD = p.Type, p.ID, p.Timestamp, p.CWD
				row.Message.Role, row.Message.Model = p.Message.Role, p.Message.Model
				row.Message.Provider, row.Message.Usage = p.Message.Provider, p.Message.Usage
			}
			if !yield(&row) {
				return
			}
		}
	}
}
