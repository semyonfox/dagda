package ingest

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// claudeCopy says what a log repeats from another, so that the steps after
// reading only look at the few logs that do
type claudeCopy struct{ session, inherited, side bool }

func claudeCopies(ctx context.Context, paths []string, logs [][]model.Record) []claudeCopy {
	copies := make([]claudeCopy, len(logs))
	eachFile(ctx, len(logs), func(i int) {
		own, c := filepath.Base(claudeSession(paths[i])), &copies[i]
		session := ""
		for j := range logs[i] {
			t := &logs[i][j]
			if t.SessionID != session {
				session = t.SessionID
				c.session = c.session || session != own && session != ""
			}
			c.inherited = c.inherited || strings.HasPrefix(t.Key, inheritedClaudeCall)
			c.side = c.side || t.Coverage != nil && t.Coverage.Copy
		}
	})
	return copies
}

// a fork gives the last reply it copies a new date. That can bring an old
// reply into the window while the log with its real date stays outside
func forkSources(all, paths []string, logs [][]model.Record, copies []claudeCopy, since time.Time) (older []string, orphans bool) {
	if since.IsZero() {
		return nil, false
	}
	session := func(path string) string { return filepath.Base(claudeSession(path)) }
	var sources map[string]bool
	for i, log := range logs {
		if !copies[i].session {
			continue
		}
		own := session(paths[i])
		for j := range log {
			t := &log[j]
			if t.SessionID != own && t.SessionID != "" && !t.Timestamp.Before(since) {
				if sources == nil {
					sources = map[string]bool{}
				}
				sources[t.SessionID] = true
			}
		}
	}
	if sources == nil {
		return nil, false
	}
	for _, path := range paths {
		delete(sources, session(path))
	}
	found := map[string]bool{}
	for _, path := range all {
		if s := session(path); sources[s] {
			found[s] = true
			older = append(older, path)
		}
	}
	return older, len(found) < len(sources)
}

// older /btw transcripts replay the parent under the side question's
// request id. An ordinary subagent can share a gateway's message id
func dropSideReplays(ctx context.Context, paths []string, logs [][]model.Record, copies []claudeCopy) (orphans bool) {
	var sides []int
	for i := range copies {
		if copies[i].side {
			sides = append(sides, i)
		}
	}
	if len(sides) == 0 {
		return false
	}
	// with its session's own log here, whatever stays is the question's answer
	parents := map[string]bool{}
	for _, path := range paths {
		if !strings.Contains(filepath.ToSlash(path), "/subagents/") {
			parents[claudeSession(path)] = true
		}
	}

	// the key that was kept, as later lines of one reply share it
	seen := map[claudeReply]string{}
	for _, i := range sides {
		for j := range logs[i] {
			seen[replyOf(&logs[i][j])] = ""
		}
	}
	for i := range logs {
		for j := range logs[i] {
			t := &logs[i][j]
			if t.Subagent {
				continue
			}
			if r := replyOf(t); r.message != "" {
				if _, ok := seen[r]; ok {
					seen[r] = t.Key
				}
			}
		}
	}
	for _, i := range sides {
		before, alone := len(logs[i]), !parents[claudeSession(paths[i])]
		copies[i].side = false
		logs[i] = slices.DeleteFunc(logs[i], func(t model.Record) bool {
			r := replyOf(&t)
			if r.message == "" {
				return false
			}
			if kept := seen[r]; kept != "" {
				return kept != t.Key
			}
			// another side transcript may be the only remaining copy
			seen[r] = t.Key
			copies[i].side = alone
			orphans = orphans || alone
			return false
		})
		if before != len(logs[i]) {
			revisedLog(ctx, i)
		}
	}
	return orphans
}

// claudeReply identifies a reply without its session, request id or output, as
// a copy can record different ones
type claudeReply struct {
	message, step, model         string
	input, cacheRead, cacheWrite int64
}

func replyOf(t *model.Record) claudeReply {
	msg, rest, _ := strings.Cut(strings.TrimPrefix(t.Key, claudePrefix), "|")
	_, step, _ := strings.Cut(rest, "|")
	return claudeReply{msg, step, t.Model, t.Usage.Input, t.Usage.CacheRead, t.Usage.CacheWrite}
}

// SDK forks preserve request ids. A copied call belongs to the source
// session even when the fork is the only surviving transcript
func (r *claudeRecord) forkParent(last *repeated) string {
	var parent string
	ok := eachField(r.ForkedFrom, func(k, v []byte) bool {
		return string(k) != "sessionId" || last.into(&parent, v)
	})
	if !ok || parent == r.SessionID {
		return ""
	}
	return parent
}

const inheritedClaudeCall = "inherited|"

// a copy without its request id can still match the original by its message
// id, step and full usage. The session it names can be a fork too
func matchClaudeForks(ctx context.Context, logs [][]model.Record, copies []claudeCopy) {
	type reply struct {
		message, step, model string
		usage                model.Usage
	}
	id := func(t *model.Record) (reply, bool) {
		msg, rest, _ := strings.Cut(strings.TrimPrefix(t.Key, claudePrefix), "|")
		req, step, _ := strings.Cut(rest, "|")
		return reply{msg, step, t.Model, t.Usage}, req != ""
	}
	var missing map[reply][]*model.Record
	for index, log := range logs {
		if !copies[index].inherited {
			continue
		}
		for i := range log {
			t := &log[i]
			if key, ok := strings.CutPrefix(t.Key, inheritedClaudeCall); ok {
				if missing == nil {
					missing = make(map[reply][]*model.Record)
				}
				t.Key = key
				revisedLog(ctx, index)
				// the original can still turn up in the saved history
				t.Coverage = &model.Coverage{Copy: true}
				r, _ := id(t)
				missing[r] = append(missing[r], t)
			}
		}
	}
	if missing == nil {
		return
	}
	for _, log := range logs {
		for i := range log {
			t := &log[i]
			if t.Subagent {
				continue
			}
			r, requested := id(t)
			if !requested {
				continue
			}
			for _, inherited := range missing[r] {
				inherited.Key, inherited.Coverage = t.Key, nil
			}
			delete(missing, r)
			if len(missing) == 0 {
				return
			}
		}
	}
}
