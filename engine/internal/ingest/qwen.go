package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	json "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Qwen struct{ root string }

func NewQwen() *Qwen {
	if root := os.Getenv("QWEN_DATA_DIR"); root != "" {
		return &Qwen{root: existingDir(root)}
	}
	if home := os.Getenv("QWEN_HOME"); home != "" {
		return &Qwen{root: existingDir(filepath.Join(home, "projects"))}
	}
	home := homeDir()
	if home == "" {
		return &Qwen{}
	}
	return &Qwen{root: existingDir(filepath.Join(home, ".qwen", "projects"))}
}

func newQwenAt(root string) *Qwen  { return &Qwen{root: root} }
func (q *Qwen) Agent() model.Agent { return model.Agent("qwen") }
func (q *Qwen) Roots() []string {
	if q.root == "" {
		return nil
	}
	return []string{q.root}
}

type qwenRecord struct {
	UUID        string `json:"uuid"`
	SessionID   string `json:"sessionId"`
	Timestamp   string `json:"timestamp"`
	Type        string `json:"type"`
	CWD         string `json:"cwd"`
	Model       string `json:"model"`
	IsSidechain bool   `json:"isSidechain"`
	ForkedFrom  *struct {
		SessionID   string `json:"sessionId"`
		MessageUUID string `json:"messageUuid"`
	} `json:"forkedFrom"`
	Execution struct {
		Model string `json:"modelId"`
		Auth  string `json:"authType"`
	} `json:"executionContext"`
	Usage *struct {
		Prompt     *int64 `json:"promptTokenCount"`
		Total      int64  `json:"totalTokenCount"`
		Candidates *int64 `json:"candidatesTokenCount"`
		Thoughts   int64  `json:"thoughtsTokenCount"`
		Cached     int64  `json:"cachedContentTokenCount"`
	} `json:"usageMetadata"`
}

func (q *Qwen) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, q, emit)
}

func (q *Qwen) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	if q.root == "" {
		return nil, nil
	}
	var paths []string
	var scanErr error
	err := filepath.WalkDir(q.root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			scanErr = errors.Join(scanErr, walkErr)
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") || !qwenChatPath(path) {
			return nil
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	logs, err := readLogs(ctx, paths, time.Time{}, logParser{name: "qwen-v1", parse: parseQwen})
	return logs, errors.Join(scanErr, err)
}

func qwenChatPath(path string) bool {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "chats" {
			return true
		}
	}
	return false
}

func parseQwen(path string, f io.Reader) ([]model.Record, string, error) {
	space := newTurnSpace()
	turns := space.free
	project := qwenProject(path)
	var inclusiveSession, inclusiveModel string
	var scanErr error
	var record qwenRecord
	for line := range jsonLines(f) {
		if !usageCandidate(line, userHeader) {
			continue
		}
		record = qwenRecord{}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		if record.Type == "user" {
			inclusiveSession, inclusiveModel = "", ""
			switch record.Execution.Auth {
			case "openai", "openai-responses", "qwen-oauth", "qwen-subscription":
				inclusiveSession, inclusiveModel = record.SessionID, record.Execution.Model
			}
			continue
		}
		if record.Type != "assistant" || record.Usage == nil {
			continue
		}
		if record.SessionID == "" || record.UUID == "" {
			continue
		}
		includesThoughts := record.SessionID == inclusiveSession && record.Model != "" && record.Model == inclusiveModel
		usage, ok := record.usage(includesThoughts)
		if !ok || usage.IsZero() {
			continue
		}
		timestamp := parseTime(record.Timestamp)
		if timestamp.IsZero() {
			scanErr = errors.Join(scanErr, fmt.Errorf("qwen: %s has measured usage without a timestamp", path))
			continue
		}
		if record.CWD != "" {
			project = record.CWD
		}
		modelID := record.Model
		unpriced := ""
		if modelID == "" {
			modelID = "unknown"
			unpriced = "Qwen chat record does not identify the request model"
		}
		ownerSession, ownerMessage := record.SessionID, record.UUID
		if record.ForkedFrom != nil && record.ForkedFrom.SessionID != "" && record.ForkedFrom.MessageUUID != "" {
			ownerSession, ownerMessage = record.ForkedFrom.SessionID, record.ForkedFrom.MessageUUID
		}
		turns = model.AppendRecord(turns, model.Turn{
			Key: identityKey("qwen", ownerSession, ownerMessage), SessionID: record.SessionID,
			Agent: model.Agent("qwen"), Timestamp: timestamp, Model: modelID,
			Provider: "qwen", Project: project, Usage: usage, Subagent: record.IsSidechain, UnpricedReason: unpriced,
		})
	}
	return space.keep(turns), "", scanErr
}

func (record *qwenRecord) usage(includesThoughts bool) (model.Usage, bool) {
	raw := record.Usage
	prompt, candidates := int64(0), int64(0)
	if raw.Prompt != nil {
		prompt = *raw.Prompt
	}
	if raw.Candidates != nil {
		candidates = *raw.Candidates
	}
	if prompt < 0 || candidates < 0 || raw.Total < 0 || raw.Thoughts < 0 || raw.Cached < 0 || raw.Cached > prompt ||
		prompt > model.MaxPerCallTokens || candidates > model.MaxPerCallTokens || raw.Thoughts > model.MaxPerCallTokens {
		return model.Usage{}, false
	}
	if raw.Prompt == nil && raw.Candidates == nil && raw.Total > 0 {
		return (model.Usage{Unclassified: raw.Total}).Sanitize()
	}
	// OpenAI-style counts already include thinking. The request total
	// disambiguates both conventions, even when some thinking overlaps
	output := candidates
	if !includesThoughts {
		output += raw.Thoughts
	}
	if raw.Prompt != nil && raw.Total > 0 {
		rest := raw.Total - prompt
		if rest >= candidates && (raw.Candidates == nil || rest <= candidates+raw.Thoughts) {
			output = rest
		}
	}
	return (model.Usage{Input: prompt - raw.Cached, Output: output, CacheRead: raw.Cached,
		Reasoning: min(raw.Thoughts, output), ContextTokens: prompt}).Sanitize()
}

func qwenProject(path string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "chats" {
			return filepath.Base(filepath.Dir(dir))
		}
	}
	return ""
}
