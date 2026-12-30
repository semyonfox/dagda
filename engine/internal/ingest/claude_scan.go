package ingest

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func claudeSubagent(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/subagents/")
}

func (c *Claude) scanLog(log io.Reader, path string) []model.Record {
	rows, _ := c.readPart(log, path)
	return rows
}

func (c *Claude) readPart(log io.Reader, path string) ([]model.Record, bool) {
	subagent := claudeSubagent(path)
	var coverage *model.Coverage
	if strings.HasPrefix(filepath.Base(path), "agent-aside_question-") {
		coverage = &model.Coverage{Copy: true}
	}
	space := newTurnSpace()
	turns := space.free
	canExtend := true
	home, _ := os.UserHomeDir()
	// Claude Code writes one API call as several records, one per content
	// block, so a call's tool use and its counted copy can be different lines
	var dirByCall map[string]string
	var r claudeRecord
	var last claudeRepeats
	var lastParent repeated

	for line := range filteredLines(log, skipClaudeLine) {
		if !r.read(line, &last) {
			r = claudeRecord{}
			if !bytes.Contains(line, claudeUsageKey) && !bytes.Contains(line, []byte(`\u`)) {
				continue
			}
			if err := json.Unmarshal(line, &r); err != nil && !claudeContentOnly(err) {
				continue // a truncated tail line is normal on a live session
			}
			last.id, last.request = r.Message.ID, r.RequestID
			last.key = claudeKey(last.id, last.request)
		}
		if r.Type != "assistant" {
			continue
		}
		u := r.Message.Usage
		usage := model.Usage{
			Input:  u.Input,
			Output: u.Output, Reasoning: min(u.Output, u.OutputDetails.Thinking),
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

		key := last.key
		if len(r.ForkedFrom) != 0 {
			if parent := r.forkParent(&lastParent); parent != "" {
				r.SessionID = parent
				if r.RequestID == "" && r.Message.ID != "" {
					key = inheritedClaudeCall + key
				}
			}
		}
		modelID := r.Message.Model
		// fast mode bills at its own rates, which the table holds under the
		// -fast id. A model without one stays unpriced rather than cheap.
		if u.Speed == "fast" && !strings.HasSuffix(modelID, "-fast") {
			modelID += "-fast"
		}
		turn := model.Turn{
			Key:       key,
			SessionID: r.SessionID,
			Agent:     model.AgentClaude,
			Timestamp: r.Timestamp.Time,
			Model:     modelID,
			// Claude Code talks to Anthropic directly; recording it makes the
			// provider a groupable dimension and lets provider-keyed pricing hit.
			Provider:     "anthropic",
			Project:      r.CWD,
			Branch:       gitBranch(r.GitBranch),
			CommandDir:   claudeCommandDir(r.Message.Content, home),
			Usage:        usage,
			ServiceTier:  u.ServiceTier,
			InferenceGeo: claudeGeo(u.InferenceGeo),
			Subagent:     subagent || r.IsSidechain,
			Coverage:     coverage,
		}
		// a compaction-only call has empty top-level usage but billed steps
		counted := !usage.IsZero()
		if counted {
			if n := len(turns) - 1; n >= 0 && turn.Key != "" && turns[n].Key == turn.Key {
				mergeRecord(&turns[n], turn)
			} else {
				if len(turns) == cap(turns) && len(turns) >= minTurnSpace {
					turns = growLog(turns)
				}
				turns = model.AppendRecord(turns, turn)
			}
		}
		if turn.CommandDir != "" && turn.Key != "" {
			if !counted {
				// a command without a counted call would leave no key to
				// match against a later part of the same reply
				canExtend = false
			}
			if dirByCall == nil {
				dirByCall = claudeCommandDirs.Get().(map[string]string)
			}
			dirByCall[turn.Key] = turn.CommandDir
		}
		if len(u.Iterations) > 0 {
			turns = append(turns, claudeExtraSteps(turn, u.Iterations)...)
		}
	}
	if len(dirByCall) > 0 {
		for i := range turns {
			if turns[i].CommandDir == "" && turns[i].Key != "" {
				call := claudeCall(turns[i].Key)
				if call != "" {
					turns[i].CommandDir = dirByCall[call]
				}
			}
		}
		clear(dirByCall)
		claudeCommandDirs.Put(dirByCall)
	}
	return space.keep(turns), canExtend
}

// claudeGeo drops the values that mean nothing was pinned, so only a real
// region is stored.
func claudeGeo(geo string) string {
	if geo == "us" {
		return geo
	}
	return ""
}

// claudeExtraSteps returns the billed steps a call's top-level usage leaves out.
func claudeExtraSteps(call model.Turn, iterations []claudeIteration) []model.Record {
	var turns []model.Record
	fellBack := slices.ContainsFunc(iterations, func(it claudeIteration) bool { return it.Type == "fallback_message" })
	for i, it := range iterations {
		kind := ""
		switch it.Type {
		case "compaction":
			kind = "compaction"
		case "advisor_message":
			kind = "advisor"
		case "message":
			// a model that declined partway is billed for what it wrote. One that
			// declined before writing is only sometimes billed, so it's left out
			if fellBack && it.Output > 0 {
				kind = "declined"
			}
		}
		named := it.Model != "" && it.Model != "<synthetic>"
		if kind == "" || (kind != "compaction" && !named) {
			continue
		}
		usage, ok := (model.Usage{
			Input:  it.Input,
			Output: it.Output, Reasoning: min(it.Output, it.OutputDetails.Thinking),
			CacheRead:    it.CacheRead,
			CacheWrite:   it.CacheCreate,
			CacheWrite1h: it.CacheCreation.Ephemeral1h,
		}).Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		turn := call
		turn.Usage = usage
		if kind != "compaction" {
			turn.Model = it.Model
		}
		if call.Key != "" {
			turn.Key = call.Key + "|" + kind + "|" + strconv.Itoa(i)
		}
		turns = model.AppendRecord(turns, turn)
	}
	return turns
}

func claudeCall(key string) string {
	call, _, _ := strings.Cut(key, "|compaction|")
	return call
}

const claudePrefix = "claude|"

func claudeKey(messageID, requestID string) string {
	if messageID == "" && requestID == "" {
		return "" // unkeyed: counted, never deduped
	}
	return claudePrefix + messageID + "|" + requestID
}

// keep both IDs in one string. The next read can overwrite the line.
func (last *claudeRepeats) identify(r *claudeRecord, id, request []byte) {
	if string(id) != last.id || string(request) != last.request {
		if len(id)+len(request) == 0 {
			last.id, last.request, last.key = "", "", ""
			return
		}
		key := claudeKey(string(id), string(request))
		last.id = key[len(claudePrefix) : len(claudePrefix)+len(id)]
		last.request = key[len(key)-len(request):]
		last.key = key
	}
	r.Message.ID, r.RequestID = last.id, last.request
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

// logTime is a timestamp, or the zero time for one that can't be read.
type logTime struct{ time.Time }

func (t *logTime) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	t.Time = parseTime(s)
	return nil
}

func timeInto(dst *logTime, v []byte) bool {
	if len(v) > 2 {
		if t, ok := parseRFC3339UTC(v[1 : len(v)-1]); ok && v[0] == '"' {
			dst.Time = t
			return true
		}
	}
	return json.Unmarshal(v, dst) == nil
}

func parseRFC3339UTC[T string | []byte](s T) (time.Time, bool) {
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
