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
	"slices"
	"strings"
	"sync"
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
	return new(discovery).claude()
}

func (d *discovery) claude() *Claude {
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
			candidates = append(candidates, d.t3Homes(home, "claudeAgent")...)
			candidates = append(candidates, d.hostClaudeHomes(home)...)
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
		} else if !explicit || existingDir(dir) == "" {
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
	Type        string          `json:"type"`
	Timestamp   logTime         `json:"timestamp"`
	RequestID   string          `json:"requestId"`
	SessionID   string          `json:"sessionId"`
	ForkedFrom  json.RawMessage `json:"forkedFrom"`
	CWD         string          `json:"cwd"`
	GitBranch   string          `json:"gitBranch"`
	IsSidechain bool            `json:"isSidechain"`
	Message     struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content []claudeToolUse `json:"content"`
		Usage   claudeUsage     `json:"usage"`
	} `json:"message"`
}

// claudeRepeats holds the last of what a transcript keeps repeating. The lines
// of one reply repeat its whole usage, so that is kept as written too.
type claudeRepeats struct {
	session, cwd, branch, model, tier, speed, geo repeated
	id, request, key                              string

	usage    claudeUsage
	rawUsage []byte
	stamp    logTime
	rawStamp []byte

	// where the folder and session sit depends on the version that wrote the log
	assistant, user, tail claudeRun
}

// claudeRun is a run of fields that says where a line was written. Most lines
// of a transcript repeat it to the byte, so it only has to be read once.
type claudeRun struct {
	raw                  []byte
	cwd, session, branch string
}

const maxClaudeRun = 512

func (l *claudeRun) keep(raw []byte, r *claudeRecord) {
	if len(raw) <= maxClaudeRun {
		l.raw = append(l.raw[:0], raw...)
		l.cwd, l.session, l.branch = r.CWD, r.SessionID, r.GitBranch
	}
}

func (l *claudeRun) match(c *jsonCursor, r *claudeRecord) bool {
	if len(l.raw) == 0 || !bytes.HasPrefix(c.b[c.at:], l.raw) {
		return false
	}
	c.at += len(l.raw)
	l.use(r)
	return true
}

func (l *claudeRun) use(r *claudeRecord) {
	r.CWD, r.SessionID, r.GitBranch = l.cwd, l.session, l.branch
}

type claudeUsage struct {
	Input         int64  `json:"input_tokens"`
	Output        int64  `json:"output_tokens"`
	CacheRead     int64  `json:"cache_read_input_tokens"`
	CacheCreate   int64  `json:"cache_creation_input_tokens"`
	ServiceTier   string `json:"service_tier"`
	Speed         string `json:"speed"`
	InferenceGeo  string `json:"inference_geo"`
	CacheCreation struct {
		Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	Iterations []claudeIteration `json:"iterations"`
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
	return emitLogs(ctx, c, emit)
}

func (c *Claude) scanLogs(ctx context.Context, since time.Time) ([][]model.Record, error) {
	roots := c.Roots()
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
			return nil, err
		}
	}
	logs, err := readLogs(ctx, paths, since, logParser{
		group: claudeSession, name: "claude-jsonl-v2", extend: c.growingLog,
		parse: func(path string, r io.Reader) ([]model.Record, string, error) {
			return c.scanLog(r, path), "", nil
		},
	})
	dropSideReplays(logs)
	return logs, errors.Join(append(scanErrors, err)...)
}

// dropSideReplays removes the parent history a /btw question copies into its
// own transcript. The copies keep their message ids but carry the side
// question's request id, so the usual key doesn't match them.
func dropSideReplays(logs [][]model.Record) {
	type reply struct{ session, message string }
	id := func(t *model.Record) (r reply, request string) {
		message, rest, _ := strings.Cut(strings.TrimPrefix(t.Key, claudePrefix), "|")
		if message == "" {
			return reply{}, ""
		}
		request, _, _ = strings.Cut(rest, "|")
		return reply{t.SessionID, message}, request
	}
	each := func(subagent bool, visit func(r reply, request string)) {
		for _, turns := range logs {
			for i := range turns {
				if t := &turns[i]; t.Subagent == subagent {
					visit(id(t))
				}
			}
		}
	}
	side := make(map[reply]bool)
	each(true, func(r reply, _ string) { side[r] = true })
	delete(side, reply{})
	if len(side) == 0 {
		return
	}
	original := make(map[reply]string)
	each(false, func(r reply, request string) {
		if side[r] {
			original[r] = request
		}
	})
	if len(original) == 0 {
		return
	}
	for n := range logs {
		logs[n] = slices.DeleteFunc(logs[n], func(t model.Record) bool {
			if !t.Subagent {
				return false
			}
			r, request := id(&t)
			kept, copied := original[r]
			return copied && kept != request
		})
	}
}

func globJSONL(pattern string) []string {
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return nil
	}
	return matches
}

var claudeUsageKey = []byte(`"usage"`)

type claudeToolUse struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Input struct {
		FilePath     string          `json:"file_path"`
		NotebookPath string          `json:"notebook_path"`
		Command      json.RawMessage `json:"command"`
	} `json:"input"`
}

// read fills r from an ordinary line, reusing its room for tool calls. It stops
// at a type other than assistant, which has no usage. Those are mostly huge
// tool outputs, and the type comes before the output.
func (r *claudeRecord) read(line []byte, last *claudeRepeats) bool {
	tools := r.Message.Content[:0]
	*r = claudeRecord{}
	r.Message.Content = tools
	ok := true
	seenUsage := false
	var id, request []byte
	c := jsonCursor{b: line}
	// older logs alternate between two headers after parentUuid. Newer
	// ones repeat the same fields after the timestamp instead
	head, tail := 0, 0
	var key []byte
	var more bool
	if c.take(`{"parentUuid":`) {
		c.value()
		switch {
		case last.assistant.match(&c, r):
			r.Type = "assistant"
			if c.take(`,"uuid":`) {
				c.value()
			}
			if c.take(`,"requestId":`) {
				ok = textInto(&request, c.value())
			}
		case last.user.match(&c, r):
			r.Type = "user"
			return true
		default:
			head = c.at
			c.take(`,"isSidechain":false`)
		}
		key, more = c.next()
	} else {
		key, more = c.object()
	}
	for ; more && ok; key, more = c.next() {
		switch string(key) {
		case "type":
			switch v := c.value(); string(v) {
			case `"assistant"`:
				if head > 0 {
					last.assistant.keep(c.b[head:c.at], r)
				}
				r.Type = "assistant"
			case `"user"`:
				if head > 0 {
					last.user.keep(c.b[head:c.at], r)
				}
				r.Type = "user"
				return true
			default:
				if ok = textInto(&r.Type, v); r.Type != "" && r.Type != "assistant" {
					return ok
				}
			}
			head, tail = 0, 0
		case "timestamp":
			v := c.value()
			if len(last.rawStamp) > 0 && bytes.Equal(v, last.rawStamp) {
				r.Timestamp = last.stamp
			} else if ok = timeInto(&r.Timestamp, v); ok && len(v) > 0 && v[0] == '"' && len(v) <= len(`"2006-01-02T15:04:05.999999999+00:00"`) {
				last.rawStamp = append(last.rawStamp[:0], v...)
				last.stamp = r.Timestamp
			}
			head, tail = 0, 0
			if ok && r.CWD == "" && r.SessionID == "" && r.GitBranch == "" {
				if tail = c.at; !c.bad && len(last.tail.raw) > 0 && bytes.Equal(c.b[tail:], last.tail.raw) {
					last.tail.use(r)
					last.identify(r, id, request)
					return true
				}
			}
		case "requestId":
			head, tail = 0, 0
			ok = textInto(&request, c.value())
		case "forkedFrom":
			head, tail = 0, 0
			r.ForkedFrom = c.value()
		case "sessionId":
			ok = last.session.into(&r.SessionID, c.value())
		case "cwd":
			ok = last.cwd.into(&r.CWD, c.value())
		case "gitBranch":
			ok = last.branch.into(&r.GitBranch, c.value())
		case "isSidechain":
			ok = boolInto(&r.IsSidechain, c.value())
			tail = 0
			if r.IsSidechain {
				head = 0
			}
		case "message":
			head, tail = 0, 0
			if c.peek() == 'n' {
				c.value()
				continue
			}
			for key, more := c.object(); more && ok; key, more = c.next() {
				switch string(key) {
				case "id":
					ok = textInto(&id, c.value())
					c.take(`,"type":"message","role":"assistant"`)
				case "model":
					ok = last.model.into(&r.Message.Model, c.value())
				case "content":
					r.Message.Content = claudeTools(r.Message.Content, &c)
					if !c.take(`,"usage":`) {
						continue
					}
					fallthrough
				case "usage":
					// a second object merges into the first. Leave that to the
					// full decoder so the merged counts never become a template
					if seenUsage {
						return false
					}
					seenUsage = true
					if len(last.rawUsage) > 0 && bytes.HasPrefix(c.b[c.at:], last.rawUsage) {
						c.at += len(last.rawUsage)
						r.Message.Usage = last.usage
						continue
					}
					start := c.at
					if ok = r.Message.Usage.read(&c, last); ok && !c.bad {
						last.usage, last.rawUsage = r.Message.Usage, append(last.rawUsage[:0], c.b[start:c.at]...)
					}
				default:
					c.value()
				}
			}
		default:
			c.value()
		}
	}
	if !ok || !c.done() {
		return false
	}
	if tail > 0 {
		last.tail.keep(c.b[tail:], r)
	}
	last.identify(r, id, request)
	return true
}

func (u *claudeUsage) read(c *jsonCursor, last *claudeRepeats) bool {
	if c.peek() == 'n' {
		c.value()
		return true
	}
	ok := true
	for key, more := c.object(); more && ok; key, more = c.next() {
		switch string(key) {
		case "input_tokens":
			ok = c.count(&u.Input)
		case "output_tokens":
			ok = c.count(&u.Output)
		case "cache_read_input_tokens":
			ok = c.count(&u.CacheRead)
		case "cache_creation_input_tokens":
			ok = c.count(&u.CacheCreate)
		case "service_tier":
			ok = last.tier.into(&u.ServiceTier, c.value())
		case "speed":
			ok = last.speed.into(&u.Speed, c.value())
		case "inference_geo":
			ok = last.geo.into(&u.InferenceGeo, c.value())
		case "cache_creation":
			if c.peek() == 'n' {
				c.value()
				continue
			}
			for key, more := c.object(); more && ok; key, more = c.next() {
				if string(key) == "ephemeral_5m_input_tokens" {
					c.value()
					if c.take(`,"ephemeral_1h_input_tokens":`) {
						ok = c.count(&u.CacheCreation.Ephemeral1h)
					}
				} else if string(key) == "ephemeral_1h_input_tokens" {
					ok = c.count(&u.CacheCreation.Ephemeral1h)
				} else {
					c.value()
				}
			}
		case "iterations":
			// nearly every call lists one plain step, which adds nothing
			if v := c.value(); claudeExtraStep(v) {
				ok = json.Unmarshal(v, &u.Iterations) == nil
			}
		default:
			c.value()
		}
	}
	return ok
}

func claudeExtraStep(iterations []byte) bool {
	kinds := [...]string{`"compaction"`, `"advisor_message"`, `"fallback_message"`}
	for _, quoted := range kinds {
		if bytes.Contains(iterations, []byte(quoted)) {
			return true
		}
	}
	// an escape in a plain step is not a reason to require its counters
	if bytes.Contains(iterations, []byte(`\u`)) {
		var steps []struct{ Type string }
		if json.Unmarshal(iterations, &steps) == nil {
			for _, step := range steps {
				for _, quoted := range kinds {
					if step.Type == quoted[1:len(quoted)-1] {
						return true
					}
				}
			}
		}
	}
	return false
}

// claudeTools collects the tool calls that can say which folder was worked in.
func claudeTools(tools []claudeToolUse, c *jsonCursor) []claudeToolUse {
	if start := c.at; c.take(`[{"type":"text","text":`) {
		c.value()
		if c.take("}]") {
			return tools
		}
		c.at = start
	}
	if start := c.at; c.take(`[{"type":"tool_use","id":`) {
		c.value()
		if c.take(`,"name":"Bash","input":{"command":`) {
			command := c.value()
			if c.take("}}]") {
				return appendBash(tools, command)
			}
		}
		c.at = start
	}
	if c.peek() != '[' {
		c.value()
		return tools
	}
	for more := c.opens('[', ']'); more; more = c.comma(']') {
		if c.peek() != '{' {
			c.value()
			continue
		}
		var kind, name, file, notebook, command []byte
		for key, more := c.object(); more; key, more = c.next() {
			switch string(key) {
			case "type":
				kind = c.value()
				if c.take(`,"id":`) {
					c.value()
				}
				if c.take(`,"name":`) {
					name = c.value()
				}
			case "name":
				name = c.value()
			case "input":
				if c.peek() != '{' {
					c.value()
					continue
				}
				for key, more := c.object(); more; key, more = c.next() {
					v := c.value()
					switch string(key) {
					case "file_path":
						file = v
					case "notebook_path":
						notebook = v
					case "command":
						command = v
					}
				}
			default:
				c.value()
			}
		}
		if string(c.label(kind)) != "tool_use" {
			continue
		}
		tool := claudeToolUse{Type: "tool_use"}
		switch string(c.label(name)) {
		case "Bash":
			tools = appendBash(tools, command)
			continue
		case "Edit", "Write", "MultiEdit", "NotebookEdit":
			tool.Name = "Edit"
			textInto(&tool.Input.FilePath, file)
			textInto(&tool.Input.NotebookPath, notebook)
		default:
			continue
		}
		tools = append(tools, tool)
	}
	return tools
}

func appendBash(tools []claudeToolUse, command []byte) []claudeToolUse {
	if namesAPath(command) {
		tool := claudeToolUse{Type: "tool_use", Name: "Bash"}
		tool.Input.Command = command
		tools = append(tools, tool)
	}
	return tools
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
			if d := quotedLocation(b.Input.Command, home, commandDir); d != "" {
				dir = d
			}
		}
	}
	return dir
}

// read returns early for a non-assistant envelope, even on a partial line
func skipClaudeLine(head []byte) bool {
	var r claudeRecord
	return r.read(head[:min(512, len(head))], &claudeRepeats{}) && r.Type != "" && r.Type != "assistant"
}

var claudeCommandDirs = sync.Pool{New: func() any { return make(map[string]string) }}

// SDK forks can give inherited replies new IDs and omit requestId.
func (r *claudeRecord) forkCopy(path string) bool {
	if len(r.ForkedFrom) == 0 {
		return false
	}
	var parent struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(r.ForkedFrom, &parent) != nil || parent.SessionID == "" {
		return false
	}
	session := r.SessionID
	if session == "" {
		session = filepath.Base(claudeSession(path))
	}
	return parent.SessionID != session
}
