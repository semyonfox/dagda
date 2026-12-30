package ingest

import (
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Pi struct {
	root  string
	extra []string
	fork  model.Agent
}

func NewPi() *Pi { return new(discovery).pi() }

func (d *discovery) pi() *Pi {
	home := homeDir()
	sessions, agent := os.Getenv("PI_CODING_AGENT_SESSION_DIR"), os.Getenv("PI_CODING_AGENT_DIR")
	p := &Pi{root: piSessions(home, agent, sessions)}
	if sessions == "" && agent == "" && home != "" {
		for _, dir := range d.t3Homes(home, "pi") {
			if dir != "" && dir != p.root && !slices.Contains(p.extra, dir) {
				p.extra = append(p.extra, dir)
			}
		}
	}
	return p
}

func piSessions(home, agent, sessions string) string {
	if sessions != "" {
		return existingDir(expandHome(sessions, home))
	}
	if agent != "" {
		agent = expandHome(agent, home)
	} else if home != "" {
		agent = filepath.Join(home, ".pi", "agent")
	} else {
		return ""
	}
	settings := filepath.Join(agent, "settings.json")
	if info, err := os.Stat(settings); err == nil && info.Mode().IsRegular() && info.Size() <= 1<<20 {
		var config struct {
			SessionDir string `json:"sessionDir"`
		}
		if data, err := os.ReadFile(settings); err == nil && json.Unmarshal(data, &config) == nil {
			if dir := expandHome(config.SessionDir, home); filepath.IsAbs(dir) {
				return existingDir(dir)
			}
		}
	}
	return existingDir(filepath.Join(agent, "sessions"))
}

func NewFreePi() *Pi { return &Pi{root: homeSubdir(".free-pi", "agent", "sessions"), fork: "free-pi"} }
func NewKimchi() *Pi {
	return &Pi{root: homeSubdir(".config", "kimchi", "harness", "sessions"), fork: "kimchi"}
}

func (p *Pi) Agent() model.Agent { return cmp.Or(p.fork, model.AgentPi) }

func (p *Pi) Roots() []string {
	return append(oneRoot(p.root), p.extra...)
}

type piUsage struct{ Input, Output, CacheRead, CacheWrite, CacheWrite1h, Reasoning int64 }

func (u *piUsage) measured() model.Usage {
	return model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
		CacheWrite1h: u.CacheWrite1h, Reasoning: min(u.Reasoning, u.Output)}
}

type piEvent struct {
	Type, ID, ParentID, Timestamp, CWD, ParentSession, Provider, Model, ResponseID string
	Message                                                                        struct {
		Role, Provider, Model, ResponseModel, ResponseID string
		Usage                                            *piUsage `json:"usage"`
	} `json:"message"`
	Usage *piUsage `json:"usage"`
}

type piRecord struct {
	Provider  string   `json:"provider"`
	Model     string   `json:"model"`
	Usage     *piUsage `json:"usage"`
	Type      string   `json:"type"`
	ID        string   `json:"id"`
	Timestamp string   `json:"timestamp"`
	CWD       string   `json:"cwd"`
	Message   struct {
		Role          string   `json:"role"`
		ResponseModel string   `json:"responseModel"`
		Provider      string   `json:"provider"`
		Model         string   `json:"model"`
		Usage         *piUsage `json:"usage"`
	} `json:"message"`
}

func (p *Pi) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, p, emit)
}

func (p *Pi) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if p.fork == "" {
		paths, walkErr := logPaths(ctx, p.Roots(), isJSONL)
		logs, err := readPiLogs(ctx, paths, p.Agent())
		return logs, errors.Join(walkErr, err)
	}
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
		if r.Type == "session" {
			project = cmp.Or(r.CWD, project)
			sessionID = cmp.Or(r.ID, sessionID)
			continue
		}
		source, provider, name := r.accounting()
		if source == nil || provider == "faux" {
			continue
		}
		usage, ok := source.measured().Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		usage.ContextTokens = usage.PromptTokens()
		unpriced := ""
		if name == "" {
			name = "unknown"
			unpriced = "Pi did not record a model for this " + r.Type
		}
		key := ""
		// a fork copies its parent's entries with their id and time unchanged
		if r.ID != "" && r.Timestamp != "" {
			key = string(agent) + "|" + r.ID + "|" + r.Timestamp + "|" + provider + "|" + name
		}
		turns = model.AppendRecord(turns, model.Turn{
			Key:            key,
			SessionID:      sessionID,
			Agent:          agent,
			Timestamp:      parseTime(r.Timestamp),
			Model:          name,
			Provider:       provider,
			UnpricedReason: unpriced,
			Project:        project,
			Usage:          usage,
		})
	}
	return space.keep(turns)
}

// summaries and tools can run after a resume on a different model
func (r *piEvent) accounting() (*piUsage, string, string) {
	switch r.Type {
	case "message":
		if r.Message.Role == "assistant" || r.Message.Role == "toolResult" {
			return r.Message.Usage, r.Message.Provider, cmp.Or(r.Message.ResponseModel, r.Message.Model)
		}
	case "usage", "compaction", "branch_summary":
		return r.Usage, r.Provider, r.Model
	}
	return nil, "", ""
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
		headers := sessionHeader | piHeader
		if omp {
			headers |= modelHeader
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
				row.Provider, row.Model, row.Usage = p.Provider, p.Model, p.Usage
				row.Message.ResponseModel = p.Message.ResponseModel
				row.Message.Role, row.Message.Model = p.Message.Role, p.Message.Model
				row.Message.Provider, row.Message.Usage = p.Message.Provider, p.Message.Usage
			}
			if !yield(&row) {
				return
			}
		}
	}
}
