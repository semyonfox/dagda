package ingest

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func rememberCalls(stage *historyStage, b *scanBatch) error {
	path := stage.path
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var old []historyBlock
	var prev *os.File
	var damage, torn error
	if info != nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected a regular file at %s", path)
		}
		prev, err = os.Open(path)
		if err != nil {
			return err
		}
		defer prev.Close()
		old, torn = lastCompleteIndex(prev, info.Size())
		if errors.Is(torn, errHistoryVersion) {
			return fmt.Errorf("%w, left %s unchanged", torn, path)
		}
		if torn != nil && len(old) == 0 {
			// saving here would hide that the earlier calls can't be read
			return fmt.Errorf("%w, left %s unchanged", torn, path)
		}
	}

	var next []historyBlock
	// each source read by this run, and how it looked
	sources := map[uint32]uint32{}
	if b.source != 0 {
		sources[b.source] = b.stamp
	}
	if len(b.tags) > 0 && len(b.tags) == len(b.logs) {
		next = make([]historyBlock, 0, len(b.tags)+1)
		for i, log := range b.logs {
			tag := &b.tags[i]
			sources[tag.source] = tag.stamp
			if len(log) > 0 {
				block := historyBlock{tag: tag.sum, source: tag.source, stamp: tag.stamp, copies: tag.copies, count: uint32(len(log)), logs: b.logs[i : i+1]}
				// a reader can still remove a copy or revise its identity
				if tag.sum == 0 {
					var e cacheEncoder
					if err := e.turns(withoutBadEndpoints(log)); err != nil {
						return err
					}
					block.raw, block.tag = e.buf, xxh3.Hash(e.buf)
				} else if tag.count == len(log) && tag.first == log[0].Key {
					block.raw = tag.raw
					if info == nil && stage.err == nil {
						block.offset, block.size, block.checksum = tag.offset, tag.size, tag.checksum
					}
				}
				next = append(next, block)
			}
		}
	} else if b.snapshot != 0 {
		if n := turnCount(b.logs); n > 0 {
			next = []historyBlock{{raw: b.raw, tag: b.snapshot, source: b.source, stamp: b.stamp, count: uint32(n), logs: b.logs}}
		}
	} else if n := turnCount(b.logs); n > 0 {
		// readers without source stamps still supply a stable account
		// of a session. An append changes only that session's block
		e := cacheEncoder{buf: make([]byte, 0, min(n*80, 8<<20))}
		for _, log := range b.logs {
			for len(log) > 0 {
				end := 1
				for end < len(log) && end < turnBlock && log[end].SessionID == log[0].SessionID {
					end++
				}
				safe := withoutBadEndpoints(log[:end])
				start := len(e.buf)
				if err := e.turns(safe); err != nil {
					return err
				}
				raw := e.buf[start:]
				next = append(next, historyBlock{raw: raw, tag: xxh3.Hash(raw), source: b.source, stamp: b.stamp, count: uint32(end), logs: [][]model.Record{safe}})
				log = log[end:]
			}
		}
	}

	reader := sourceTag(parserVersion())
	for i := range next {
		next[i].reader = reader
	}

	// existing blocks are in scan order. A lost or moved log can shift the rest
	byTag := make(map[uint64]*historyBlock, len(old))
	for i := range old {
		byTag[old[i].tag] = &old[i]
	}
	var changed [][]model.Record
	restamped := false
	for i := range next {
		block := &next[i]
		prior := byTag[block.tag]
		if block.tag != 0 && prior != nil && prior.count == block.count {
			// this reader has just confirmed the saved calls
			live, stamp := block.logs, block.stamp
			restamped = restamped || prior.reader != reader || prior.stamp != stamp
			*block = *prior
			block.live, block.reader, block.stamp = live, reader, stamp
			prior.count = 0
			delete(byTag, block.tag)
		} else {
			block.newest = newestCall(block.logs)
			changed = append(changed, block.logs...)
		}
	}

	// a deleted copy can carry a later date than its original, so look for
	// that in every block and in the logs this run left out
	since := stage.since.Unix()
	if stage.since.IsZero() || slices.ContainsFunc(old, func(b historyBlock) bool {
		_, live := sources[b.source]
		return b.count != 0 && b.copies && int64(b.newest) >= since && (!live || b.source == 0)
	}) {
		since = math.MinInt64
	}
	// a log can move, or come back, with calls from long before the window.
	// This is the only run that compares them with the saved ones. A log that
	// only grew has been compared before
	since = min(since, oldestNew(next, old, reader, b.source))
	skipped := map[uint64]bool{}
	for _, tag := range stage.skipped {
		prior := byTag[tag]
		if prior == nil {
			continue
		}
		if since == math.MinInt64 {
			skipped[tag] = true
			continue
		}
		next = append(next, *prior)
		prior.count = 0
		delete(byTag, tag)
	}
	var gone []savedBlock
	for i := range old {
		b := &old[i]
		_, live := sources[b.source]
		switch {
		case b.count == 0:
		case int64(b.newest) < since && !live:
			next = append(next, *b)
		default:
			gone = append(gone, savedBlock{block: b, upgraded: b.reader != reader, skipped: skipped[b.tag]})
		}
	}
	eachFile(context.Background(), len(gone), func(i int) {
		s := &gone[i]
		var raw []byte
		if raw, s.err = s.block.read(prev, nil); s.err != nil {
			return
		}
		// a growing database commonly repeats every call in the same order
		single := len(next) == 1 && next[0].source == s.block.source && next[0].count >= s.block.count && !s.skipped
		if single && len(next[0].raw) > 0 {
			_, start := binary.Uvarint(next[0].raw)
			_, prefix := binary.Uvarint(raw)
			if start > 0 && prefix > 0 && bytes.HasPrefix(next[0].raw[start:], raw[prefix:]) {
				s.repeated = true
				return
			}
		}
		d := cacheDecoder{buf: string(raw)}
		if single && s.block.count >= turnBlock && historyCovered(d, s.block.count, changed) {
			s.repeated = true
			return
		}
		s.turns = d.turns()
		if d.err != nil || len(d.buf) > 0 || uint32(len(s.turns)) != s.block.count {
			s.err = errors.New("invalid saved calls")
		}
	})
	gone = slices.DeleteFunc(gone, func(s savedBlock) bool {
		if s.err != nil {
			damage = s.err
			s.block.damaged = true
			next = append(next, *s.block)
		}
		return s.err != nil || s.repeated
	})
	var superseded, settled bool
	if len(gone) > 0 {
		superseded = dropSuperseded(gone, b.logs, sources)
		if len(changed) > 0 {
			distinctCalls(eachRecord(changed), turnCount(changed), gone, true)
		}
		logs := slices.Clip(b.logs)
		for _, s := range gone {
			for i := range s.turns {
				if s.turns[i].Attributes != nil {
					s.turns[i].Retained = !s.skipped
				}
			}
			logs = append(logs, s.turns)
		}
		var stale map[*model.Record]bool
		// most Claude logs repeat nothing, which their tags already say
		if stage.agent != model.AgentClaude || len(b.tags) == 0 || slices.ContainsFunc(b.tags, func(t historyTag) bool { return t.copies }) ||
			slices.ContainsFunc(gone, func(s savedBlock) bool { return s.block.copies }) {
			stale = replacedRecords(eachRecord(logs))
		}
		if since == math.MinInt64 {
			settled = settleCopies(gone, logs)
		}
		// most of these logs are long gone. Leave their blocks where they are
		var moved []model.Record
		copies, movedBy := false, reader
		for _, s := range gone {
			n := len(s.turns)
			for i := range s.turns {
				if stale[&s.turns[i]] {
					s.turns[i].Attributes = nil
				}
			}
			s.turns = slices.DeleteFunc(s.turns, covered)
			if len(s.turns) > 0 {
				b.retained = true
				b.logs = append(b.logs, s.turns)
			}
			if s.revised || len(s.turns) != n {
				moved, copies = append(moved, s.turns...), copies || s.block.copies
				if s.upgraded {
					movedBy = 0 // some names are still the older build's
				}
			} else {
				next = append(next, *s.block)
			}
		}
		if len(moved) > 0 {
			next = append(next, historyBlock{reader: movedBy, newest: newestCall([][]model.Record{moved}), copies: copies, count: uint32(len(moved)), logs: [][]model.Record{moved}})
		}
	}
	// keep the damaged bytes, but let the calls around them carry on
	if damage != nil {
		damage = fmt.Errorf("%w, some saved calls in %s can't be read", damage, path)
	}
	if torn != nil {
		stage.torn = true
		torn = fmt.Errorf("%w in %s", torn, path)
	} else if len(changed) == 0 && !superseded && !restamped && !settled {
		return damage
	}
	if len(next) == 0 && !superseded {
		return torn
	}
	err = b.saveHistory(stage, info, prev, next)
	if errors.Is(err, errHistoryBusy) {
		// another run is saving. Its unfinished write is no damage, and the
		// next run picks up anything only this one saw
		return damage
	}
	return errors.Join(torn, damage, err)
}

// Inserts can land between old rows when the source orders calls by id.
// Match the old sequence, falling back to full reconciliation on the first gap
func historyCovered(d cacheDecoder, n uint32, live [][]model.Record) bool {
	if d.uint() != uint64(n) {
		return false
	}
	var log []model.Record
	return d.decodeTurns(int(n), make([]model.Record, 1), func(old *model.Record) bool {
		for {
			for len(log) == 0 {
				if len(live) == 0 {
					return false
				}
				log, live = live[0], live[1:]
			}
			t := &log[0]
			log = log[1:]
			if t.Key == old.Key && t.Timestamp.Equal(old.Timestamp) && t.Usage == old.Usage && t.SessionID == old.SessionID && t.Model == old.Model && old.Coverage == nil {
				return true
			}
		}
	}) && d.buf == "" && d.err == nil
}

// settleCopies gives each call saved from a deleted copy its real date, which
// needs every block and only has to happen once
func settleCopies(gone []savedBlock, logs [][]model.Record) (settled bool) {
	dates := map[string]time.Time{}
	for i := range gone {
		if gone[i].block.copies && !gone[i].skipped {
			for j := range gone[i].turns {
				dates[gone[i].turns[j].Key] = time.Time{}
			}
		}
	}
	if len(dates) == 0 {
		return false
	}
	for t := range eachRecord(logs) {
		if first, wanted := dates[t.Key]; wanted && !t.Timestamp.IsZero() && (first.IsZero() || t.Timestamp.Before(first)) {
			dates[t.Key] = t.Timestamp
		}
	}
	for i := range gone {
		s := &gone[i]
		if !s.block.copies || s.skipped {
			continue
		}
		for j := range s.turns {
			if first := dates[s.turns[j].Key]; !first.IsZero() {
				s.turns[j].Timestamp = first
			}
		}
		s.block.copies, s.revised, settled = false, true, true
	}
	return settled
}

// database is a source that holds every session, so it is always compared whole
func oldestNew(next, old []historyBlock, reader, database uint32) int64 {
	oldest := int64(math.MaxInt64)
	var known map[uint32]*historyBlock
	for i := range next {
		b := &next[i]
		if b.logs == nil {
			continue
		}
		if known == nil {
			known = make(map[uint32]*historyBlock, len(old))
			for j := range old {
				if old[j].reader == reader && old[j].source != 0 {
					known[old[j].source] = &old[j]
				}
			}
		}
		logs := b.logs
		if prior := known[b.source]; prior != nil {
			if b.source == database {
				continue
			}
			// only what was added since, unless the start has changed too
			if n := int(prior.count); n <= len(logs[0]) && newestCall([][]model.Record{logs[0][:n]}) == prior.newest {
				logs = [][]model.Record{logs[0][n:]}
			}
		}
		for t := range eachRecord(logs) {
			oldest = min(oldest, t.Timestamp.Unix())
		}
	}
	return oldest
}

// undated calls belong to every report
func newestCall(logs [][]model.Record) uint32 {
	var newest int64
	for t := range eachRecord(logs) {
		if t.Timestamp.IsZero() {
			return math.MaxUint32
		}
		newest = max(newest, t.Timestamp.Unix())
	}
	return uint32(min(newest, math.MaxUint32))
}

// a newer reader can count the same log differently, so its account replaces
// the saved one. A log that has changed too may have lost whole sessions, so
// only those it still holds are replaced
func dropSuperseded(saved []savedBlock, logs [][]model.Record, sources map[uint32]uint32) (dropped bool) {
	var sessions map[string]bool
	for _, s := range saved {
		stamp, live := sources[s.block.source]
		if !s.upgraded || s.block.source == 0 || !live {
			continue
		}
		same := stamp != 0 && stamp == s.block.stamp
		if sessions == nil && !same {
			sessions = map[string]bool{}
			for t := range eachRecord(logs) {
				sessions[t.SessionID] = true
			}
		}
		for i := range s.turns {
			if same || sessions[s.turns[i].SessionID] {
				s.turns[i].Attributes = nil
				dropped = true
			}
		}
	}
	return dropped
}
