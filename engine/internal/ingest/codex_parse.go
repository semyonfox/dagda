package ingest

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func (r *codexRecord) read(line []byte, head codexHead, last *codexRepeats) bool {
	*r = codexRecord{}
	ok := true
	c := jsonCursor{b: line}
	var key []byte
	var more bool
	if head.at > 0 {
		c.at = head.at
		ok = timeInto(&r.Timestamp, head.stamp) && codexNameInto(&r.Type, head.top) && r.readPayload(&c, head.payload, last)
		if c.take("}") {
			return ok && c.done()
		}
		key, more = c.next()
	} else {
		key, more = c.object()
	}
	for ; more && ok; key, more = c.next() {
		switch string(key) {
		case "timestamp":
			ok = timeInto(&r.Timestamp, c.value())
		case "type":
			ok = codexNameInto(&r.Type, c.value())
		case "payload":
			if c.peek() == 'n' {
				c.value()
				continue
			}
			ok = r.readPayload(&c, nil, last)
		default:
			c.value()
		}
	}
	return ok && c.done()
}

// readPayload reads the payload at c, or the rest of one whose type has been
// read already.
func (r *codexRecord) readPayload(c *jsonCursor, kind []byte, last *codexRepeats) bool {
	p := &r.Payload
	ok := true
	var key []byte
	var more bool
	if kind != nil {
		ok = codexNameInto(&p.Type, kind)
		if c.take(`,"info":`) {
			key, more = []byte("info"), true
		} else {
			key, more = c.next()
		}
	} else {
		key, more = c.object()
	}
	for ; more && ok; key, more = c.next() {
		switch string(key) {
		case "type":
			ok = codexNameInto(&p.Type, c.value())
		case "thread_id":
			ok = last.thread.into(&p.ThreadID, c.value())
		case "turn_id":
			ok = last.turn.into(&p.TurnID, c.value())
		case "response_id":
			ok = textInto(&p.ResponseID, c.value())
		case "id":
			ok = textInto(&p.ID, c.value())
		case "session_id":
			ok = textInto(&p.SessionID, c.value())
		case "forked_from_id":
			ok = textInto(&p.ForkedFromID, c.value())
		case "parent_thread_id":
			ok = textInto(&p.ParentThreadID, c.value())
		case "source":
			ok = p.Source.UnmarshalJSON(c.value()) == nil
		case "thread_source":
			ok = textInto(&p.ThreadSource, c.value())
		case "model":
			ok = last.model.into(&p.Model, c.value())
		case "model_provider":
			ok = textInto(&p.ModelProvider, c.value())
		case "cwd":
			ok = last.cwd.into(&p.CWD, c.value())
		case "arguments":
			if v := c.value(); !isNull(v) {
				p.Arguments = v
			}
		case "input":
			if v := c.value(); !isNull(v) {
				p.Input = v
			}
		case "usage":
			last.usage = codexUsage{}
			ok = codexUsageInto(&p.Usage, &last.usage, c)
		case "info":
			if c.peek() == 'n' {
				c.value()
				continue
			}
			last.counts = codexCounts{}
			counts := &last.counts
			p.Info = &counts.info
			if c.take(`{"total_token_usage":`) {
				ok = codexUsageInto(&p.Info.Total, &counts.total, c)
				if ok && c.take(`,"last_token_usage":`) {
					ok = codexUsageInto(&p.Info.Last, &counts.last, c)
				}
				if ok && c.take(`,"model_context_window":`) {
					ok = c.count(&p.Info.Context)
					if c.take(`},"rate_limits":null}`) {
						return ok
					}
				}
				key, more = c.next()
			} else {
				key, more = c.object()
			}
			for ; more && ok; key, more = c.next() {
				switch string(key) {
				case "total_token_usage":
					ok = codexUsageInto(&p.Info.Total, &counts.total, c)
				case "last_token_usage":
					ok = codexUsageInto(&p.Info.Last, &counts.last, c)
				case "model_context_window":
					ok = c.count(&p.Info.Context)
				default:
					c.value()
				}
			}
		case "thread_settings":
			ok = json.Unmarshal(c.value(), &p.ThreadSettings) == nil
		case "git":
			ok = json.Unmarshal(c.value(), &p.Git) == nil
		case "state":
			ok = json.Unmarshal(c.value(), &p.State) == nil
		default:
			c.value()
		}
	}
	return ok
}

// codexNameInto is textInto for a record type, which is nearly always one of
// the few that matter here.
func codexNameInto(dst *string, v []byte) bool {
	if len(v) > 2 {
		for _, name := range codexNames {
			if string(v[1:len(v)-1]) == name {
				*dst = name
				return true
			}
		}
	}
	return textInto(dst, v)
}

func codexUsageInto(dst **codexUsage, u *codexUsage, c *jsonCursor) bool {
	if c.peek() == 'n' {
		c.value()
		return true
	}
	*dst = u
	// codex always writes the counts in this order
	start, was := c.at, *u
	if c.take(`{"input_tokens":`) && c.count(&u.Input) &&
		c.take(`,"cached_input_tokens":`) && c.count(&u.Cached) &&
		(!c.take(`,"cache_write_input_tokens":`) || c.count(&u.CacheWrite)) &&
		c.take(`,"output_tokens":`) && c.count(&u.Output) &&
		c.take(`,"reasoning_output_tokens":`) && c.count(&u.Reasoning) &&
		(!c.take(`,"total_tokens":`) || c.count(&u.Total)) && c.take("}") {
		return true
	}
	c.at, *u = start, was
	ok := true
	for key, more := c.object(); more && ok; key, more = c.next() {
		switch string(key) {
		case "input_tokens":
			ok = c.count(&u.Input)
		case "cached_input_tokens":
			ok = c.count(&u.Cached)
		case "cache_write_input_tokens":
			ok = c.count(&u.CacheWrite)
		case "output_tokens":
			ok = c.count(&u.Output)
		case "reasoning_output_tokens":
			ok = c.count(&u.Reasoning)
		case "total_tokens":
			ok = c.count(&u.Total)
		default:
			c.value()
		}
	}
	return ok
}

var codexNames = []string{
	"event_msg", "token_count", "token_usage_record", "response_item", "function_call", "custom_tool_call",
	"turn_context", "task_started", "turn_started", "session_meta", "world_state", "thread_settings_applied",
}

var codexMarkers = [][]byte{
	[]byte(`"world_state"`), []byte(`"session_meta"`), []byte(`"turn_context"`), []byte(`"token_usage_record"`),
	[]byte(`"token_count"`), []byte(`"task_started"`), []byte(`"turn_started"`),
	[]byte(`"function_call"`), []byte(`"custom_tool_call"`), []byte(`"thread_settings_applied"`), []byte(`\u`),
}

// codexServiceTier maps codex's service_tier setting onto the billing tier
// names pricing uses. Codex calls priority processing "fast" in its ui.
func codexServiceTier(setting string) string {
	switch setting {
	case "priority", "fast":
		return "priority"
	case "ultrafast":
		return "ultrafast"
	default:
		return ""
	}
}

// codexWanted decides from the start of a line when it can, so the tool output
// that fills most of a rollout is never read.
func codexWanted(line []byte, modelKnown bool) (codexHead, bool) {
	head, ok := readCodexHead(line)
	if !ok {
		return head, slices.ContainsFunc(codexMarkers, func(marker []byte) bool { return bytes.Contains(line, marker) })
	}
	return head, head.wanted(line, modelKnown)
}

// a nil line means only the header is available. A tool call might
// name a working directory anywhere in the rest of the line
func (head codexHead) wanted(line []byte, modelKnown bool) bool {
	switch string(head.top) {
	case `"session_meta"`, `"turn_context"`, `"token_usage_record"`:
		return true
	case `"world_state"`:
		return !modelKnown
	case `"event_msg"`:
		switch string(head.payload) {
		case `"token_count"`, `"task_started"`, `"turn_started"`, `"thread_settings_applied"`:
			return true
		}
	case `"response_item"`:
		switch string(head.payload) {
		case `"function_call"`, `"custom_tool_call"`:
			// a call only matters for the folder it names
			return line == nil || namesAPath(line)
		}
	}
	// an escaped event name must reach the decoder before we can reject it
	return head.escapedType()
}

func (h codexHead) escapedType() bool {
	return bytes.IndexByte(h.top, '\\') >= 0 || bytes.IndexByte(h.payload, '\\') >= 0
}

// codexHead is the start of a line, with its strings still quoted. at is where
// reading can carry on, or 0 if the line has to be read from the beginning. The
// payload's type is only needed for events and responses.
type codexHead struct {
	stamp, top, payload []byte
	at                  int
}

func readCodexHead(line []byte) (h codexHead, ok bool) {
	line = line[:min(len(line), 256)]
	c := jsonCursor{b: line}
	// most rollouts begin with the timestamp and an optional ordinal
	if c.take(`{"timestamp":`) {
		h.stamp = c.value()
		if c.take(`,"ordinal":`) {
			c.value()
		}
		if c.take(`,"type":`) && c.peek() == '"' {
			h.top = c.value()
			if c.take(`,"payload":{`) {
				h.at = c.at - 1
				if c.take(`"type":`) && c.peek() == '"' {
					h.payload = c.value()
					h.at = c.at
				}
				if !c.bad && (h.payload != nil || !codexNeedsPayload(h.top)) {
					return h, true
				}
			}
		}
		h, c = codexHead{}, jsonCursor{b: line}
	}
	key, ok := c.object()
	for ; ok && string(key) != "type"; key, ok = c.next() {
		if string(key) == "payload" {
			return codexHead{}, false
		}
		c.value()
	}
	if !ok || c.peek() != '"' {
		return codexHead{}, false
	}
	h.top = c.value()
	if key, ok := c.next(); !ok || string(key) != "payload" {
		return codexHead{}, false
	}
	if !codexNeedsPayload(h.top) {
		return h, true
	}
	key, ok = c.object()
	if !ok || string(key) != "type" || c.peek() != '"' {
		return codexHead{}, false
	}
	h.payload = c.value()
	return h, !c.bad
}

func codexNeedsPayload(top []byte) bool {
	return string(top) == `"event_msg"` || string(top) == `"response_item"`
}

func scanCodexLegacy(records []codexSnapshot, parent func() []codexCount, turns []model.Record, progress *rolloutProgress, modelID, project string, issues *int) []model.Record {
	var (
		sessionID, branch, provider string
		forked                      bool
		subagent                    bool
		marks                       = make([]int, 0, len(records)) // zero for a repeated snapshot

		lastSig         codexSig
		latest, startAt time.Time
		start, running  codexUsage
		counts          int // token counts read, for the inherited prefix
		seq             int // position a call's key is built from
	)
	if progress != nil && progress.prior != nil {
		p := progress.prior
		sessionID, provider, branch = p.SessionID, p.Provider, p.Branch
		lastSig = codexSig{true, progress.HasTotal, progress.Snapshot}
		seq = progress.Sequence
		latest = p.Timestamp
	}
	inherited, proven := codexInherited(records, parent)

	for i := range records {
		r := &records[i]
		if h := r.header; h != nil {
			sessionID, branch, provider = h.id, h.branch, h.provider
			subagent, forked = h.subagent, h.forked
			continue
		}
		lu := r.count.last
		sig := codexSig{set: true, hasTotal: r.count.hasTotal, usage: lu}
		if r.count.hasTotal {
			sig.usage = r.count.total
		}
		repeat := sig == lastSig
		if sig.hasTotal && !lastSig.hasTotal && lastSig.set {
			// a last-only series has no saved cumulative counter to resume from
			if progress != nil && progress.prior != nil && !progress.HasTotal {
				return nil
			}
			repeat = sig.usage == running
		}
		// a counter rewind describes a later request. Re-emitting an old
		// snapshot must not move the baseline back for the next one
		if !repeat && !r.covered && sig.hasTotal && lastSig.set && !r.at.IsZero() && !r.at.After(latest) {
			lower := sig.usage.lowerThan(lastSig.usage)
			if r.at.Before(latest) && (lower || !lastSig.hasTotal || sig.usage != lastSig.usage.plus(lu) && r.repeats(records[:i])) {
				repeat = true
			} else if lower {
				if progress != nil && progress.prior != nil && r.at.Equal(progress.prior.Timestamp) {
					// the start of this sequence can be in the cached prefix
					return nil
				}
				repeat = sig.usage != lu || (startAt.Equal(r.at) && start == lu)
			}
		}
		if !r.covered && !repeat && (!lu.balanced() || !forked && !r.bridged && !r.count.reconciles(lastSig)) {
			*issues++
		}
		if !repeat {
			if sig.hasTotal {
				if sig.usage == lu {
					startAt, start = r.at, lu
				}
			} else {
				if lastSig.hasTotal {
					running = lastSig.usage
				}
				running = running.plus(lu)
			}
			lastSig, latest = sig, r.at
		}
		counts++
		if r.covered {
			continue
		}
		// Skip a snapshot whose cache is negative or larger than gross input.
		usage, ok := structuredCodexUsage(lu)
		if !ok {
			continue
		}
		// dropped history still takes a position, so a call has the same key on
		// a machine that has the parent and one that does not
		seq++
		if counts <= inherited {
			continue
		}

		turns = model.AppendRecord(turns, model.Turn{
			SessionID:       sessionID,
			Agent:           model.AgentCodex,
			Timestamp:       r.at,
			Model:           r.model,
			Provider:        provider,
			Project:         r.project,
			Branch:          branch,
			CommandDir:      r.dir,
			Usage:           usage,
			Subagent:        subagent,
			ReplayHeuristic: forked && !proven,
			ServiceTier:     r.tier,
		})
		if repeat {
			marks = append(marks, 0)
		} else {
			marks = append(marks, seq)
		}
	}
	backfillModels(turns)
	n := 0
	for i, mark := range marks {
		if mark == 0 {
			continue
		}
		if n != i {
			turns[n] = turns[i]
		}
		turns[n].Key = codexKey(sessionID, mark)
		n++
	}
	if progress != nil && !forked && lastSig.set && progress.matches(turns[:n], modelID, project) {
		progress.ready = true
		progress.HasTotal, progress.Snapshot, progress.Sequence = lastSig.hasTotal, lastSig.usage, seq
	}
	return turns[:n]
}

// a higher count dated in the past is only old news if we have read it
// before. The clock can also have stepped back
func (r *codexSnapshot) repeats(earlier []codexSnapshot) bool {
	return slices.ContainsFunc(earlier, func(e codexSnapshot) bool {
		return e.header == nil && e.at.Equal(r.at) && e.count.hasTotal && e.count.total == r.count.total
	})
}

func (u codexUsage) balanced() bool {
	// a context fill has a size but no billable components
	if u.Input == 0 && u.Output == 0 && u.Total > 0 {
		return true
	}
	return u.Input >= 0 && u.Output >= 0 && u.Cached >= 0 && u.CacheWrite >= 0 && u.Cached <= u.Input-u.CacheWrite && u.Reasoning >= 0 && u.Reasoning <= u.Output && (u.Total == 0 || u.Total == u.Input+u.Output)
}

// a cumulative counter can include an inherited prefix or rewind when
// the process resumes. A gap does not tell us who made the missing calls
func (c codexCount) reconciles(prev codexSig) bool {
	t, last, p := c.total, c.last, prev.usage
	if !c.hasTotal || t == last || last.Input == 0 && last.Output == 0 {
		return true
	}
	if t.Input < last.Input || t.Output < last.Output || t.Cached < last.Cached || t.CacheWrite < last.CacheWrite || t.Reasoning < last.Reasoning {
		return false
	}
	if !prev.hasTotal || t.Input < p.Input || t.Output < p.Output {
		return true
	}
	return t.Input-p.Input == last.Input && t.Output-p.Output == last.Output && t.Cached-p.Cached == last.Cached && t.CacheWrite-p.CacheWrite == last.CacheWrite && t.Reasoning-p.Reasoning == last.Reasoning
}

// older versions omit total_tokens. Treat a repeated reading with that
// redundant field filled in as the same snapshot
func (u codexUsage) withTotal() codexUsage {
	if u.Total == 0 {
		u.Total = u.Input + u.Output
	}
	return u
}

func (u codexUsage) plus(v codexUsage) codexUsage {
	u.Input += v.Input
	u.Cached += v.Cached
	u.CacheWrite += v.CacheWrite
	u.Output += v.Output
	u.Reasoning += v.Reasoning
	u.Total += v.Total
	return u
}

func (u codexUsage) lowerThan(v codexUsage) bool {
	return u.Input < v.Input || u.Output < v.Output || u.Cached < v.Cached || u.CacheWrite < v.CacheWrite || u.Reasoning < v.Reasoning
}

type codexSig struct {
	set      bool
	hasTotal bool
	usage    codexUsage
}

func backfillModels(turns []model.Record) {
	firstKnown := -1
	for i := range turns {
		if turns[i].Model != "" {
			firstKnown = i
			break
		}
	}
	if firstKnown <= 0 {
		return
	}
	for i := range firstKnown {
		turns[i].Model = turns[firstKnown].Model
	}
}

func codexKey(sessionID string, seq int) string {
	if sessionID == "" {
		return ""
	}
	return "codex|" + sessionID + "|" + strconv.Itoa(seq)
}
