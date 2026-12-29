package ingest

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// CommandCode reads version 3 transcripts. Older ones carry no usage.
type CommandCode struct{ root string }

func NewCommandCode() *CommandCode {
	return &CommandCode{root: homeSubdir(".commandcode", "projects")}
}

func (c *CommandCode) Agent() model.Agent { return model.Agent("command-code") }
func (c *CommandCode) Roots() []string    { return oneRoot(c.root) }

type commandCodeRecord struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	Model     string `json:"model"`
	Message   struct {
		Role string `json:"role"`
	} `json:"message"`
	Usage *struct {
		Input      int64 `json:"inputTokens"`
		Output     int64 `json:"outputTokens"`
		CacheRead  int64 `json:"cacheReadTokens"`
		CacheWrite int64 `json:"cacheWriteTokens"`
	} `json:"usage"`
}

func (c *CommandCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	if c.root == "" {
		return nil
	}
	return scanJSONL(ctx, c.root, c.scanFile, emit)
}

func (c *CommandCode) scanFile(path string) []model.Turn {
	if strings.HasSuffix(path, ".checkpoints.jsonl") {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	session := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	project := decodePiDir(filepath.Base(filepath.Dir(path)))
	current := ""
	var turns []model.Turn
	for line := range jsonLines(f) {
		var r commandCodeRecord
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		current = cmp.Or(r.Model, current)
		if r.Type == "session" {
			session, project = cmp.Or(r.ID, session), cmp.Or(r.CWD, project)
		}
		// a reply /rewind left off the active branch was still billed
		if r.Type != "message" || r.Message.Role != "assistant" || r.Usage == nil {
			continue
		}
		usage, ok := grossInputUsage(r.Usage.Input, r.Usage.Output, r.Usage.CacheRead, r.Usage.CacheWrite)
		if !ok {
			continue
		}
		key := ""
		if r.ID != "" {
			// /fork copies entries with both of these unchanged
			key = identityKey("command-code", r.ID, r.Timestamp)
		}
		turns = append(turns, model.Turn{
			Key: key, SessionID: session, Agent: c.Agent(), Timestamp: parseTime(r.Timestamp),
			Model: cmp.Or(current, "unknown"), Provider: "command-code", Project: project, Usage: usage,
		})
	}
	return turns
}

// grossInputUsage splits a prompt total that already includes its cache
// activity.
func grossInputUsage(prompt, output, cacheRead, cacheWrite int64) (model.Usage, bool) {
	usage, ok := (model.Usage{
		Input: max(prompt-max(cacheRead, 0)-max(cacheWrite, 0), 0), Output: output,
		CacheRead: cacheRead, CacheWrite: cacheWrite, ContextTokens: prompt,
	}).Sanitize()
	return usage, ok && !usage.IsZero()
}

func homeSubdir(parts ...string) string {
	home := homeDir()
	if home == "" {
		return ""
	}
	return existingDir(filepath.Join(append([]string{home}, parts...)...))
}

func oneRoot(root string) []string {
	if root == "" {
		return nil
	}
	return []string{root}
}
