package ingest

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"time"
)

// codexCount is one token_count as logged. A fork copies its parent's counts
// unchanged apart from their timestamps.
type codexCount struct {
	hasTotal    bool
	total, last codexUsage
}

func codexCountOf(r *codexRecord) (codexCount, bool) {
	info := r.Payload.Info
	if r.Payload.Type != "token_count" || info == nil || info.Last == nil {
		return codexCount{}, false
	}
	c := codexCount{last: info.Last.withTotal()}
	if info.Total != nil {
		c.hasTotal, c.total = true, info.Total.withTotal()
	}
	return c, true
}

// copies can start partway through a parent and omit some snapshots.
// Only the leading counts that match in order belong to the parent
func codexInherited(records []codexSnapshot, parentCounts func() []codexCount) (n int, proven bool) {
	if len(records) < 2 || records[0].header == nil || !records[0].header.forked {
		return 0, false
	}
	header, counts := records[0], records[1:]
	if parentCounts != nil && counts[0].count.hasTotal {
		if parent := parentCounts(); len(parent) > 0 {
			for i := range counts {
				c := &counts[i].count
				if !c.hasTotal {
					break
				}
				for len(parent) > 0 && parent[0] != *c {
					parent = parent[1:]
				}
				if len(parent) == 0 {
					break
				}
				n++
				parent = parent[1:]
			}
			return n, true
		}
	}

	// Without a parent, only suppress a lone count if it was stamped
	// with the fork. Observed copy writes are up to 40 ms apart
	const copyGap = 40 * time.Millisecond
	var prev time.Time
	immediate := false
	for i := range counts {
		r := &counts[i]
		if r.covered {
			break
		}
		if !r.at.IsZero() {
			if prev.IsZero() {
				delay := r.at.Sub(header.at)
				immediate = delay >= 0 && delay <= copyGap
				if !immediate && !header.at.IsZero() && !header.header.copiedHeader {
					break
				}
			} else if r.at.Sub(prev) > copyGap {
				break
			}
			prev = r.at
		}
		n++
	}
	if !immediate && (n < 2 || prev.IsZero()) {
		return 0, false
	}
	return n, false
}

type codexParents struct {
	byThread map[string][]string
	loaded   sync.Map // rollout path to func() []codexCount
	stamps   sync.Map // rollout path to func() string
}

const codexStampLen = len("rollout-2026-08-02T22-48-11-")

func newCodexParents(files map[string]codexFile) *codexParents {
	p := &codexParents{byThread: make(map[string][]string, len(files))}
	for _, f := range files {
		if id := codexThread(f.path); id != "" {
			p.byThread[id] = append(p.byThread[id], f.path)
		}
	}
	for _, paths := range p.byThread {
		if len(paths) > 1 {
			slices.Sort(paths)
		}
	}
	return p
}

// record the parent stamp before reading its counts, even when the
// parent is missing and a later scan might find it
func (p *codexParents) lookup(path string) func(string) func() []codexCount {
	return func(thread string) func() []codexCount {
		p.stamp(thread)
		paths := p.byThread[thread]
		if len(paths) == 0 || slices.Contains(paths, path) {
			return nil
		}
		return func() []codexCount { return p.counts(thread) }
	}
}

// a fork depends on all physical rollouts, including earlier revisions
func (p *codexParents) stamp(thread string) string {
	paths := p.byThread[thread]
	if len(paths) == 0 {
		return ""
	}
	stamp, _ := p.stamps.LoadOrStore(thread, sync.OnceValue(func() string {
		var stamp string
		for _, path := range paths {
			if info, err := os.Stat(path); err == nil {
				stamp += path + "\x00" + logStamp(info)
			}
		}
		return stamp
	}))
	return stamp.(func() string)()
}

// a subagent may name its parent in source.subagent.thread_spawn.
// a plain source name carries no parent link
type codexSource struct{ parent string }

func (s *codexSource) UnmarshalJSON(v []byte) error {
	s.parent = ""
	if len(v) > 0 && v[0] == '{' {
		var src struct {
			Subagent struct {
				Spawn struct {
					Parent string `json:"parent_thread_id"`
				} `json:"thread_spawn"`
			}
		}
		if json.Unmarshal(v, &src) == nil {
			s.parent = src.Subagent.Spawn.Parent
		}
	}
	return nil
}

// counts reads each parent once, however many forks it has.
func (p *codexParents) counts(thread string) []codexCount {
	load, _ := p.loaded.LoadOrStore(thread, sync.OnceValue(func() []codexCount {
		paths := p.byThread[thread]
		counts := readCodexCounts(paths[0])
		for _, path := range paths[1:] {
			counts = append(counts, readCodexCounts(path)...)
		}
		return counts
	}))
	return load.(func() []codexCount)()
}

func (h codexHead) mayCount() bool {
	return string(h.payload) == `"token_count"` || h.escapedType()
}

func readCodexCounts(path string) []codexCount {
	f, err := openCodexRollout(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var counts []codexCount
	var last codexRepeats

	for line := range filteredLines(f, func(prefix []byte) bool {
		h, ok := readCodexHead(prefix)
		return ok && !h.mayCount()
	}) {
		head, ok := readCodexHead(line)
		if ok {
			if !head.mayCount() {
				continue
			}
		} else if !bytes.Contains(line, []byte(`"token_count"`)) && !bytes.Contains(line, []byte(`\u`)) {
			continue
		}
		var r codexRecord
		if !r.read(line, head, &last) {
			r = codexRecord{}
			if json.Unmarshal(line, &r) != nil {
				continue
			}
		}
		if c, ok := codexCountOf(&r); ok && r.Type == "event_msg" {
			counts = append(counts, c)
		}
	}
	return counts
}
