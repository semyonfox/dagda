package ingest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type hermesAggregate struct {
	task    string
	session string
	calls   int64
	turn    model.Turn
}

type hermesLogCall struct {
	session, model, provider, key string
	timestamp                     time.Time
	usage                         model.Usage
}

// the first well-formed value wins when an option occurs more than once
func hermesOptions(tail string) (read, den, write, id string) {
	for s := range strings.SplitSeq(tail, " ") {
		name, value, ok := strings.Cut(s, "=")
		if !ok || value == "" {
			continue
		}
		switch name {
		case "cache":
			a, b, ok := strings.Cut(value, "/")
			if read == "" && ok && decimal(a) && decimal(b) {
				read, den = a, b
			}
		case "write":
			if write == "" && decimal(value) {
				write = value
			}
		case "id":
			if id == "" {
				if n := strings.IndexAny(value, "\t\n\f\r"); n >= 0 {
					value = value[:n]
				}
				id = value
			}
		}
	}
	return
}

func decimal(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

func parseHermesCall(line string) (hermesLogCall, bool) {
	// time.Parse also accepts a space-padded hour, a dot or signed milliseconds
	const layout = "2006-01-02 15:04:05,000"
	stamp, text, ok := strings.Cut(line, " INFO [")
	if !ok || len(stamp) != len(layout) || !decimal(stamp[11:13]) || stamp[19] != ',' || !decimal(stamp[20:]) {
		return hermesLogCall{}, false
	}
	ts, err := time.ParseInLocation(layout, stamp, time.Local)
	if err != nil {
		return hermesLogCall{}, false
	}
	session, rest, ok := strings.Cut(text, "]")
	if !ok || session == "" {
		return hermesLogCall{}, false
	}
	text, ok = strings.CutPrefix(rest, " agent.conversation_loop: API call #")
	if !ok {
		text, ok = strings.CutPrefix(rest, " agent.turn_usage: API call #")
	}
	if !ok {
		return hermesLogCall{}, false
	}
	ordinal, text, _ := strings.Cut(text, ": model=")
	modelID, text, _ := strings.Cut(text, " provider=")
	provider, text, _ := strings.Cut(text, " in=")
	input, text, _ := strings.Cut(text, " out=")
	output, text, _ := strings.Cut(text, " total=")
	sum, text, _ := strings.Cut(text, " latency=")
	latency, tail, ok := strings.Cut(text, "s")
	if !ok || !decimal(ordinal) || modelID == "" || provider == "" || latency == "" ||
		strings.ContainsAny(modelID, " \t\r\n\f") || strings.ContainsAny(provider, " \t\r\n\f") {
		return hermesLogCall{}, false
	}
	for i := range len(latency) {
		if latency[i] != '.' && (latency[i] < '0' || latency[i] > '9') {
			return hermesLogCall{}, false
		}
	}
	parse := func(s string) (int64, bool) {
		n, e := strconv.ParseUint(s, 10, 63)
		return int64(n), e == nil && n <= model.MaxPerCallTokens
	}
	in, ok1 := parse(input)
	out, ok2 := parse(output)
	total, err := strconv.ParseUint(sum, 10, 63)
	if !ok1 || !ok2 || err != nil || int64(total) != in+out {
		return hermesLogCall{}, false
	}
	var read, write int64
	// the logged prompt includes both cache buckets
	readText, prompt, writeText, id := hermesOptions(tail)
	if readText != "" {
		var ok bool
		read, ok = parse(readText)
		den, ok2 := parse(prompt)
		if !ok || !ok2 || den != in {
			return hermesLogCall{}, false
		}
	} else if strings.Contains(tail, "cache=") {
		return hermesLogCall{}, false
	}
	if writeText != "" {
		var ok bool
		write, ok = parse(writeText)
		if !ok {
			return hermesLogCall{}, false
		}
	} else if strings.Contains(tail, "write=") {
		return hermesLogCall{}, false
	}
	if read+write > in {
		return hermesLogCall{}, false
	}
	var key string
	if id != "" {
		key = identityKey("response", session, id)
	} else {
		key = identityKey("log-line", session, stamp, ordinal)
	}
	return hermesLogCall{session: session, model: modelID, provider: provider, key: key, timestamp: ts, usage: model.Usage{
		Input: in - read - write, Output: out, CacheRead: read, CacheWrite: write, ContextTokens: in,
	}}, true
}

type hermesLogGroup struct{ session, model, provider string }

func reconcileHermesLogs(ctx context.Context, dbPath, source string, aggregates []hermesAggregate, emit func(model.Turn)) error {
	if len(aggregates) == 0 {
		return nil
	}
	groups := map[hermesLogGroup][]*hermesLogCall{}
	invalid := map[hermesLogGroup]bool{}
	seen := map[string]*hermesLogCall{}
	paths, _ := filepath.Glob(filepath.Join(filepath.Dir(dbPath), "logs", "agent.log*"))
	sort.Strings(paths)
	for _, path := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// RotatingFileHandler uses numeric suffixes. Ignore other copies
		suffix := strings.TrimPrefix(filepath.Base(path), "agent.log")
		if suffix != "" {
			if !strings.HasPrefix(suffix, ".") {
				continue
			}
			if _, err := strconv.Atoi(suffix[1:]); err != nil {
				continue
			}
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		for raw := range jsonLines(f) {
			if ctx.Err() != nil {
				f.Close()
				return ctx.Err()
			}
			if !bytes.Contains(raw, []byte(": API call #")) {
				continue
			}
			call, ok := parseHermesCall(string(raw))
			if !ok {
				continue
			}
			group := hermesLogGroup{call.session, call.model, call.provider}
			if old, exists := seen[call.key]; exists {
				if *old != call {
					invalid[group] = true
					invalid[hermesLogGroup{old.session, old.model, old.provider}] = true
				}
				continue
			}
			seen[call.key] = &call
			groups[group] = append(groups[group], &call)
		}
		f.Close()
	}
	counts := map[hermesLogGroup]int{}
	for _, a := range aggregates {
		counts[hermesLogGroup{a.session, a.turn.Model, a.turn.Provider}]++
	}
	for _, a := range aggregates {
		t := a.turn
		group := hermesLogGroup{a.session, t.Model, t.Provider}
		calls := groups[group]
		if a.task != "" || len(calls) == 0 || invalid[group] || counts[group] != 1 ||
			a.calls != 0 && int64(len(calls)) != a.calls {
			emit(t)
			continue
		}
		var total model.Usage
		for _, c := range calls {
			total.Add(c.usage)
		}
		if total.Input != t.Usage.Input || total.Output != t.Usage.Output ||
			total.CacheRead != t.Usage.CacheRead || total.CacheWrite != t.Usage.CacheWrite {
			emit(t)
			continue
		}
		for _, c := range calls {
			call := t
			call.Key = identityKey("hermes-call", source, c.key)
			call.Timestamp = c.timestamp
			call.Usage = c.usage
			call.Aggregate = false
			// a session's current binding doesn't apply to direct API calls
			call.RuntimeAgent, call.RuntimeSessionID = "", ""
			emit(call)
		}
		// reasoning is part of output. Keep the metadata since the log
		// doesn't say which calls it belongs to
		if t.Usage.Reasoning > 0 {
			t.Key += "|reasoning"
			t.Usage = model.Usage{Reasoning: t.Usage.Reasoning}
			t.RuntimeAgent, t.RuntimeSessionID = "", ""
			emit(t)
		}
	}
	return nil
}
