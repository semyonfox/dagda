package ingest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/semyonfox/dagda/engine/internal/planstore"
)

// ADR-0002
type Claude struct {
	roots   []string
	planDir string
}

func NewClaude() *Claude {
	var candidates []string
	explicit := false
	for _, name := range []string{"CLAUDE_CONFIG_DIRS", "CLAUDE_CONFIG_DIR"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			explicit = true
			for _, part := range strings.Split(value, ",") {
				candidates = append(candidates, filepath.SplitList(strings.TrimSpace(part))...)
			}
			break
		}
	}
	if !explicit {
		if home := homeDir(); home != "" {
			xdg := os.Getenv("XDG_CONFIG_HOME")
			if !filepath.IsAbs(xdg) {
				xdg = filepath.Join(home, ".config")
			}
			candidates = []string{filepath.Join(xdg, "claude"), filepath.Join(home, ".claude")}
			candidates = append(candidates, t3ClaudeHomes(home)...)
			candidates = append(candidates, hostClaudeHomes(home)...)
		}
	}
	c := &Claude{}
	if dir, err := planstore.DefaultDir(); err == nil {
		c.planDir = dir
	}
	seen := make(map[string]bool)
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if dir == "~" || strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
			dir = filepath.Join(homeDir(), strings.TrimLeft(strings.TrimPrefix(dir, "~"), `/\`))
		}
		if projects := existingDir(filepath.Join(dir, "projects")); projects != "" {
			dir = projects
		} else if !explicit {
			continue
		}
		if existingDir(dir) == "" {
			continue
		}
		resolved, err := filepath.EvalSymlinks(dir)
		if err != nil {
			continue
		}
		resolved, err = filepath.Abs(resolved)
		if err != nil || seen[resolved] {
			continue
		}
		seen[resolved] = true
		c.roots = append(c.roots, resolved)
	}
	return c
}

func (c *Claude) Agent() model.Agent { return model.AgentClaude }

func (c *Claude) Roots() []string {
	var roots []string
	for _, dir := range c.roots {
		if existingDir(dir) != "" {
			roots = append(roots, dir)
		}
	}
	return roots
}

type claudeRecord struct {
	Type        string `json:"type"`
	Timestamp   string `json:"timestamp"`
	RequestID   string `json:"requestId"`
	SessionID   string `json:"sessionId"`
	CWD         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content []claudeToolUse `json:"content"`
		Usage   struct {
			Input         int64  `json:"input_tokens"`
			Output        int64  `json:"output_tokens"`
			CacheRead     int64  `json:"cache_read_input_tokens"`
			CacheCreate   int64  `json:"cache_creation_input_tokens"`
			ServiceTier   string `json:"service_tier"`
			Speed         string `json:"speed"`
			CacheCreation struct {
				Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			Iterations []claudeIteration `json:"iterations"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeIteration struct {
	Type          string `json:"type"`
	Model         string `json:"model"`
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	CacheCreate   int64  `json:"cache_creation_input_tokens"`
	CacheCreation struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func (c *Claude) Scan(ctx context.Context, emit func(model.Turn)) error {
	roots := c.Roots()
	if len(roots) == 0 {
		return nil
	}
	// Explicit roots may be collected archives with extra directory levels.
	// Native request identities still deduplicate copies across every root.
	var paths []string
	seen := make(map[string]bool)
	var scanErrors []error
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				scanErrors = append(scanErrors, err)
				return nil
			}
			if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || filepath.Ext(path) != ".jsonl" || seen[path] {
				return nil
			}
			seen[path] = true
			paths = append(paths, path)
			return nil
		})
		if err != nil {
			return err
		}
	}
	panicked := mapFiles(ctx, paths, func(path string) []model.Turn {
		subagent := strings.Contains(filepath.ToSlash(path), "/subagents/")
		return cachedParsedFile(ctx, path, "claude-jsonl-v1", func() []model.Turn {
			return c.scanFile(path, subagent)
		})
	}, emit)
	return errors.Join(append(scanErrors, panicked)...)
}

func globJSONL(pattern string) []string {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	return matches
}

var (
	claudeUsageKey   = []byte(`"usage"`)
	claudeToolUseKey = []byte(`"tool_use"`)
)

type claudeMetaRecord struct {
	Type        string `json:"type"`
	Timestamp   string `json:"timestamp"`
	RequestID   string `json:"requestId"`
	SessionID   string `json:"sessionId"`
	CWD         string `json:"cwd"`
	GitBranch   string `json:"gitBranch"`
	IsSidechain bool   `json:"isSidechain"`
	Message     struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			Input         int64  `json:"input_tokens"`
			Output        int64  `json:"output_tokens"`
			CacheRead     int64  `json:"cache_read_input_tokens"`
			CacheCreate   int64  `json:"cache_creation_input_tokens"`
			ServiceTier   string `json:"service_tier"`
			Speed         string `json:"speed"`
			CacheCreation struct {
				Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation"`
			Iterations []claudeIteration `json:"iterations"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeToolUse struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Input struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
	} `json:"input"`
}

func claudeContentOnly(err error) bool {
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &typeErr) && strings.HasPrefix(typeErr.Field, "message.content")
}

func claudeCommandDir(blocks []claudeToolUse, home string) string {
	dir := ""
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		switch b.Name {
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			if d := fileDir(cmp.Or(b.Input.FilePath, b.Input.NotebookPath), home); d != "" {
				dir = d
			}
		case "Bash":
			if d := commandDir(b.Input.Command, home); d != "" {
				dir = d
			}
		}
	}
	return dir
}

func (c *Claude) scanFile(path string, subagent bool) []model.Turn {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var turns []model.Turn
	home, _ := os.UserHomeDir()
	// Claude Code writes one API call as several records, one per content
	// block, so a call's tool use and its counted copy can be different lines
	var dirByCall map[string]string
	var r claudeRecord
	var m claudeMetaRecord
	var contentBuf []claudeToolUse

	for line := range jsonLines(f) {
		// only assistant records carry usage, and the rest are the huge tool
		// outputs, so skipping them before decoding is most of the parse
		if !bytes.Contains(line, claudeUsageKey) {
			continue
		}
		if bytes.Contains(line, claudeToolUseKey) {
			clear(contentBuf)
			r = claudeRecord{}
			r.Message.Content = contentBuf[:0]
			if err := json.Unmarshal(line, &r); err != nil && !claudeContentOnly(err) {
				contentBuf = r.Message.Content
				continue // a truncated tail line is normal on a live session
			}
			contentBuf = r.Message.Content
		} else {
			m = claudeMetaRecord{}
			if err := json.Unmarshal(line, &m); err != nil {
				continue
			}
			r = claudeRecord{
				Type:        m.Type,
				Timestamp:   m.Timestamp,
				RequestID:   m.RequestID,
				SessionID:   m.SessionID,
				CWD:         m.CWD,
				GitBranch:   m.GitBranch,
				IsSidechain: m.IsSidechain,
			}
			r.Message.ID = m.Message.ID
			r.Message.Model = m.Message.Model
			r.Message.Usage = m.Message.Usage
		}
		if r.Type != "assistant" {
			continue
		}
		u := r.Message.Usage
		usage := model.Usage{
			Input:        u.Input,
			Output:       u.Output,
			CacheRead:    u.CacheRead,
			CacheWrite:   u.CacheCreate,
			CacheWrite1h: u.CacheCreation.Ephemeral1h,
		}
		usage, ok := usage.Sanitize()
		if !ok {
			continue
		}
		// "<synthetic>" marks messages Claude Code fabricates locally (error
		// placeholders, interrupts). They carry no real usage.
		if r.Message.Model == "" || r.Message.Model == "<synthetic>" {
			continue
		}

		ts := parseTime(r.Timestamp)
		modelID := r.Message.Model
		// fast mode bills at its own rates, which the table holds under the
		// -fast id. A model without one stays unpriced rather than cheap.
		if u.Speed == "fast" && !strings.HasSuffix(modelID, "-fast") {
			modelID += "-fast"
		}
		turn := model.Turn{
			Key:       claudeKey(r.Message.ID, r.RequestID),
			SessionID: r.SessionID,
			Agent:     model.AgentClaude,
			Timestamp: ts,
			Model:     modelID,
			// Claude Code talks to Anthropic directly; recording it makes the
			// provider a groupable dimension and lets provider-keyed pricing hit.
			Provider:    "anthropic",
			Project:     r.CWD,
			Branch:      gitBranch(r.GitBranch),
			CommandDir:  claudeCommandDir(r.Message.Content, home),
			Usage:       usage,
			ServiceTier: u.ServiceTier,
			Subagent:    subagent || r.IsSidechain,
		}
		// a compaction-only call has empty top-level usage but billed steps
		if !usage.IsZero() {
			turns = append(turns, turn)
		}
		if turn.CommandDir != "" && turn.Key != "" {
			if dirByCall == nil {
				dirByCall = make(map[string]string)
			}
			dirByCall[turn.Key] = turn.CommandDir
		}
		if len(u.Iterations) > 0 {
			turns = append(turns, claudeCompactions(turn, u.Iterations)...)
		}
	}
	if len(dirByCall) > 0 {
		for i := range turns {
			call, _, _ := strings.Cut(turns[i].Key, "|compaction|")
			if turns[i].CommandDir == "" && call != "" {
				turns[i].CommandDir = dirByCall[call]
			}
		}
	}
	return turns
}

func claudeCompactions(call model.Turn, iterations []claudeIteration) []model.Turn {
	var turns []model.Turn
	for i, it := range iterations {
		if it.Type != "compaction" && it.Type != "advisor_message" {
			continue
		}
		if it.Type == "advisor_message" && (it.Model == "" || it.Model == "<synthetic>") {
			continue
		}
		usage, ok := (model.Usage{
			Input:        it.Input,
			Output:       it.Output,
			CacheRead:    it.CacheRead,
			CacheWrite:   it.CacheCreate,
			CacheWrite1h: it.CacheCreation.Ephemeral1h,
		}).Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		turn := call
		turn.Usage = usage
		kind := "compaction"
		if it.Type == "advisor_message" {
			kind = "advisor"
			turn.Model = it.Model
		}
		if call.Key != "" {
			turn.Key = call.Key + "|" + kind + "|" + strconv.Itoa(i)
		}
		turns = append(turns, turn)
	}
	return turns
}

func claudeKey(messageID, requestID string) string {
	if messageID == "" && requestID == "" {
		return "" // unkeyed: counted, never deduped
	}
	return "claude|" + messageID + "|" + requestID
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, ok := parseRFC3339UTC(s); ok {
		return t
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func parseRFC3339UTC(s string) (time.Time, bool) {
	n := len(s)
	if n < 20 || s[n-1] != 'Z' || s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' {
		return time.Time{}, false
	}
	for _, i := range [...]int{0, 1, 2, 3, 5, 6, 8, 9, 11, 12, 14, 15, 17, 18} {
		if s[i] < '0' || s[i] > '9' {
			return time.Time{}, false
		}
	}
	year := int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
	month := int(s[5]-'0')*10 + int(s[6]-'0')
	day := int(s[8]-'0')*10 + int(s[9]-'0')
	hour := int(s[11]-'0')*10 + int(s[12]-'0')
	min := int(s[14]-'0')*10 + int(s[15]-'0')
	sec := int(s[17]-'0')*10 + int(s[18]-'0')
	if month < 1 || month > 12 || day < 1 || day > ingestDaysInMonth(year, month) || hour > 23 || min > 59 || sec > 59 {
		return time.Time{}, false
	}
	nsec := 0
	if n > 20 {
		if s[19] != '.' {
			return time.Time{}, false
		}
		fracLen := n - 21
		if fracLen < 1 || fracLen > 9 {
			return time.Time{}, false
		}
		mult := 100_000_000
		for i := 20; i < n-1; i++ {
			c := s[i]
			if c < '0' || c > '9' {
				return time.Time{}, false
			}
			nsec += int(c-'0') * mult
			mult /= 10
		}
	}
	return time.Date(year, time.Month(month), day, hour, min, sec, nsec, time.UTC), true
}

func ingestDaysInMonth(y, m int) int {
	switch m {
	case 4, 6, 9, 11:
		return 30
	case 2:
		if y%4 == 0 && (y%100 != 0 || y%400 == 0) {
			return 29
		}
		return 28
	default:
		return 31
	}
}

// gitBranch drops the HEAD an agent records for a detached checkout, which
// names no branch
func gitBranch(name string) string {
	name = strings.TrimSpace(name)
	if name == "HEAD" {
		return ""
	}
	return name
}
