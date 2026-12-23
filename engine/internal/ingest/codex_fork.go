package ingest

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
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

func codexCountOf(r codexRecord) (codexCount, bool) {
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
func codexInherited(records []codexRecord, parentCounts func() []codexCount) (n int, proven bool) {
	var own []codexCount
	legacy := false
	for _, r := range records {
		if c, ok := codexCountOf(r); ok {
			own = append(own, c)
			legacy = legacy || !r.covered
		}
	}
	// a rollout whose calls all have structured records has nothing to judge
	if !legacy || !own[0].hasTotal || parentCounts == nil {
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

// of returns the rollout path was forked from, or "" when it is not a fork or
// the parent is not on this machine.
func (p *codexParents) of(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	header, _ := bufio.NewReaderSize(io.LimitReader(f, maxLine), 32<<10).ReadBytes('\n')
	parent := p.byThread[cmp.Or(codexHeaderID(header, "forked_from_id"), codexHeaderID(header, "parent_thread_id"))]
	if parent == path {
		return ""
	}
	return parent
}

// codexHeaderID finds an id without decoding the header, which carries about
// 20 KB of instructions and is read for every rollout. A quote inside those is
// escaped, so it can't pass for a key.
func codexHeaderID(header []byte, key string) string {
	_, rest, _ := bytes.Cut(header, []byte(`"`+key+`":"`))
	id, _, _ := bytes.Cut(rest, []byte(`"`))
	return string(id)
}

// counts reads each parent once, however many forks it has.
func (p *codexParents) counts(path string) []codexCount {
	if path == "" {
		return nil
	}
	load, _ := p.loaded.LoadOrStore(path, sync.OnceValue(func() []codexCount { return readCodexCounts(path) }))
	return load.(func() []codexCount)()
}

func readCodexCounts(path string) []codexCount {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var counts []codexCount
	for line := range jsonLines(f) {
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			continue
		}
		var r codexRecord
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		if c, ok := codexCountOf(r); ok && r.Type == "event_msg" {
			counts = append(counts, c)
		}
	}
	return counts
}
