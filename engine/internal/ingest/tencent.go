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

// Tencent reads the transcripts CodeBuddy and WorkBuddy share a format for.
type Tencent struct {
	agent model.Agent
	root  string
}

func NewCodeBuddy() *Tencent {
	return &Tencent{agent: "codebuddy", root: homeSubdir(".codebuddy", "projects")}
}

func NewWorkBuddy() *Tencent {
	return &Tencent{agent: "workbuddy", root: homeSubdir(".workbuddy", "projects")}
}

func (t *Tencent) Agent() model.Agent { return t.agent }
func (t *Tencent) Roots() []string    { return oneRoot(t.root) }

// the usage block is either the Anthropic shape or the raw OpenAI one
type tencentUsage struct {
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	Total      int64 `json:"total_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`

	Prompt      int64 `json:"prompt_tokens"`
	Completion  int64 `json:"completion_tokens"`
	PromptHit   int64 `json:"prompt_cache_hit_tokens"`
	PromptWrite int64 `json:"prompt_cache_write_tokens"`
	Thinking    int64 `json:"completion_thinking_tokens"`
}

func (u tencentUsage) usage() (model.Usage, bool) {
	if u.Prompt > 0 {
		v, ok := grossInputUsage(u.Prompt, u.Completion, u.PromptHit, u.PromptWrite)
		v.Reasoning = min(max(u.Thinking, 0), v.Output)
		return v, ok
	}
	// input covers the cache when the recorded total has no room for it
	if u.Total > 0 && u.Total == u.Input+u.Output {
		return grossInputUsage(u.Input, u.Output, u.CacheRead, u.CacheWrite)
	}
	v, ok := (model.Usage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}).Sanitize()
	v.ContextTokens = v.PromptTokens()
	return v, ok && !v.IsZero()
}

type tencentRecord struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	Timestamp int64  `json:"timestamp"`
	SessionID string `json:"sessionId"`
	CWD       string `json:"cwd"`
	Message   struct {
		Model string        `json:"model"`
		Usage *tencentUsage `json:"usage"`
	} `json:"message"`
	ProviderData struct {
		Model          string        `json:"model"`
		RequestModelID string        `json:"requestModelId"`
		MessageID      string        `json:"messageId"`
		Usage          *tencentUsage `json:"usage"`
		RawUsage       *tencentUsage `json:"rawUsage"`
	} `json:"providerData"`
}

func (t *Tencent) Scan(ctx context.Context, emit func(model.Turn)) error {
	if t.root == "" {
		return nil
	}
	return scanJSONL(ctx, t.root, t.scanFile, emit)
}

func (t *Tencent) scanFile(path string) []model.Turn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fallback := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	var turns []model.Turn
	for line := range jsonLines(f) {
		var r tencentRecord
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if r.Type != "function_call" && (r.Type != "message" || r.Role != "assistant") || r.Status != "" && r.Status != "completed" {
			continue
		}
		p := r.ProviderData
		recorded := cmp.Or(r.Message.Usage, p.Usage, p.RawUsage)
		if recorded == nil {
			continue
		}
		usage, ok := recorded.usage()
		if !ok {
			continue
		}
		key := ""
		// one reply is logged per part, and each part repeats the usage
		if id := cmp.Or(p.MessageID, r.ID); id != "" {
			key = identityKey(string(t.agent), id)
		}
		turns = append(turns, model.Turn{
			Key: key, SessionID: cmp.Or(r.SessionID, fallback), Agent: t.agent, Timestamp: unixMillis(r.Timestamp),
			Model: cmp.Or(p.Model, p.RequestModelID, r.Message.Model, "unknown"), Provider: "tencent",
			Project: r.CWD, Usage: usage, Subagent: strings.Contains(filepath.ToSlash(path), "/subagents/"),
		})
	}
	return turns
}
