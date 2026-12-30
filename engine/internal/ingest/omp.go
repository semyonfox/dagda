package ingest

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// OMP reads Oh My Pi, and forks of it that kept its session format.
type OMP struct {
	root string
	fork model.Agent
}

func NewOMP() *OMP {
	agentDir := os.Getenv("PI_CODING_AGENT_DIR")
	if agentDir == "" {
		if h := homeDir(); h != "" {
			agentDir = filepath.Join(h, ".omp", "agent")
		}
	}
	return &OMP{root: existingDir(filepath.Join(agentDir, "sessions"))}
}

// NewGajaeCode reads gjc, an Oh My Pi fork.
func NewGajaeCode() *OMP {
	agentDir := os.Getenv("GJC_CODING_AGENT_DIR")
	if agentDir != "" {
		return &OMP{root: existingDir(filepath.Join(agentDir, "sessions")), fork: "gajae-code"}
	}
	if data := os.Getenv("XDG_DATA_HOME"); data != "" {
		if root := existingDir(filepath.Join(data, "gjc", "sessions")); root != "" {
			return &OMP{root: root, fork: "gajae-code"}
		}
	}
	return &OMP{root: homeSubdir(".gjc", "agent", "sessions"), fork: "gajae-code"}
}

func newOMPAt(root string) *OMP   { return &OMP{root: root} }
func (o *OMP) Agent() model.Agent { return cmp.Or(o.fork, model.Agent("omp")) }
func (o *OMP) Roots() []string {
	if o.root == "" {
		return nil
	}
	return []string{o.root}
}

func (o *OMP) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, o, emit)
}

func (o *OMP) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if o.root == "" {
		return nil, nil
	}
	paths, err := jsonlPaths(ctx, o.root)
	root := realDir(o.root)
	logs, scanErr := readLogs(ctx, paths, time.Time{}, logParser{name: string(o.Agent()) + "-v1", parse: func(path string, f io.Reader) ([]model.Record, string, error) { return o.readFile(root, path, f) }})
	return logs, errors.Join(err, scanErr)
}

func (o *OMP) readFile(root, path string, f io.Reader) ([]model.Record, string, error) {
	session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	project, parentSession, currentModel, currentProvider := "", "", "", ""
	space := newTurnSpace()
	turns := space.free
	index := 0
	nested := ompNestedSession(root, path)
	for r := range piEvents(f, true) {
		switch r.Type {
		case "session":
			session = cmp.Or(r.ID, session)
			project = r.CWD
			parentSession = r.ParentSession
			continue
		case "model_change":
			parts := strings.SplitN(r.Model, "/", 2)
			if len(parts) == 2 {
				currentProvider, currentModel = parts[0], parts[1]
			} else {
				currentModel = r.Model
			}
			continue
		}
		usage, provider, modelID := r.accounting()
		responseID := r.Message.ResponseID
		if r.Type == "model_usage" {
			usage, provider, modelID = r.Usage, r.Provider, r.Model
			responseID = r.ResponseID
		}
		if usage == nil || provider == "faux" {
			continue
		}
		u, ok := usage.measured().Sanitize()
		if !ok || u.IsZero() {
			continue
		}
		u.ContextTokens = u.PromptTokens()
		index++
		if r.Type == "model_usage" || r.Message.Role == "assistant" {
			modelID = cmp.Or(modelID, currentModel)
			provider = cmp.Or(provider, currentProvider)
		}
		unpriced := ""
		if modelID == "" {
			modelID = "unknown"
			unpriced = "session entry does not record the request model"
		}
		key := identityKey(string(o.Agent())+"-session", session, strconv.Itoa(index))
		if responseID != "" {
			key = identityKey(string(o.Agent())+"-response", responseID)
		} else if r.ID != "" {
			key = identityKey(string(o.Agent())+"-entry", r.ID)
		}
		turns = model.AppendRecord(turns, model.Turn{Key: key, SessionID: session, Agent: o.Agent(), Timestamp: parseTime(r.Timestamp), Model: modelID, Provider: provider,
			Project: project, Usage: u, Subagent: parentSession != "" || nested, UnpricedReason: unpriced})
	}
	return space.keep(turns), "", nil
}

func ompNestedSession(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return strings.Count(rel, string(filepath.Separator)) >= 2
}
