package ingest

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"sync"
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
	c := codexCount{last: *info.Last}
	if info.Total != nil {
		c.hasTotal, c.total = true, *info.Total
	}
	return c, true
}

// codexInherited returns how many of a rollout's leading counts are a run of
// its parent's. proven is false when there is nothing to compare, or the
// counts carry no running total to tell two equal calls apart.
func codexInherited(records []codexSnapshot, parentCounts func() []codexCount) (n int, proven bool) {
	if parentCounts == nil {
		return 0, false
	}
	var own []codexCount
	legacy := false
	for i := range records {
		r := &records[i]
		if r.header == nil {
			own = append(own, r.count)
			legacy = legacy || !r.covered
		}
	}
	// a rollout whose calls all have structured records has nothing to judge
	if !legacy || !own[0].hasTotal {
		return 0, false
	}
	parent := parentCounts()
	if len(parent) == 0 {
		return 0, false
	}
	// the copy can start partway through the parent
	for start := range parent {
		k := 0
		for k < len(own) && start+k < len(parent) && own[k] == parent[start+k] {
			k++
		}
		n = max(n, k)
	}
	return n, true
}

type codexParents struct {
	byThread map[string]string
	loaded   sync.Map // rollout path to func() []codexCount
	stamps   sync.Map // rollout path to func() string
}

const codexStampLen = len("rollout-2026-08-02T22-48-11-")

func newCodexParents(files map[string]codexFile) *codexParents {
	p := &codexParents{byThread: make(map[string]string, len(files))}
	for name, f := range files {
		if id := strings.TrimSuffix(name, ".jsonl"); len(id) > codexStampLen {
			p.byThread[id[codexStampLen:]] = f.path
		}
	}
	return p
}

// record the parent stamp before reading its counts, even when the
// parent is missing and a later scan might find it
func (p *codexParents) lookup(path string) func(string) func() []codexCount {
	return func(thread string) func() []codexCount {
		p.stamp(thread)
		parent := p.byThread[thread]
		if parent == "" || parent == path {
			return nil
		}
		return func() []codexCount { return p.counts(parent) }
	}
}

// stamp says how a thread's rollout looked before its counts were read. It is
// empty while the thread is missing, so a fork is read again if it turns up.
func (p *codexParents) stamp(thread string) string {
	path := p.byThread[thread]
	if path == "" {
		return ""
	}
	stamp, _ := p.stamps.LoadOrStore(path, sync.OnceValue(func() string {
		info, err := os.Stat(path)
		if err != nil {
			return ""
		}
		return path + "\x00" + logStamp(info)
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
func (p *codexParents) counts(path string) []codexCount {
	load, _ := p.loaded.LoadOrStore(path, sync.OnceValue(func() []codexCount { return readCodexCounts(path) }))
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
