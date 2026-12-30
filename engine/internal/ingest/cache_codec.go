package ingest

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ADR-0003

var errCacheCodec = errors.New("damaged scan cache record")

type cacheEncoder struct {
	buf     []byte
	strings map[string]uint64
}

func (e *cacheEncoder) uint(v uint64) { e.buf = binary.AppendUvarint(e.buf, v) }
func (e *cacheEncoder) int(v int64)   { e.buf = binary.AppendVarint(e.buf, v) }

func (e *cacheEncoder) text(s string) {
	e.uint(uint64(len(s)))
	e.buf = append(e.buf, s...)
}

// shared writes a string that is likely to come up again.
func (e *cacheEncoder) shared(s string) {
	if i, ok := e.strings[s]; ok {
		e.uint(i)
		return
	}
	i := uint64(len(e.strings))
	e.strings[s] = i
	e.uint(i)
	e.text(s)
}

// a turn's shared strings take the low bits of its mask, set when one changed
const (
	turnShared       = 15
	modelIndex       = 2
	commandIndex     = 6
	attributeChanges = (1<<turnShared - 1) &^ (1<<modelIndex | 1<<commandIndex)
)

const (
	turnSubagent = 1 << (turnShared + iota)
	turnAggregate
	turnReplay
	turnCredits
	turnZoned
	turnCopies
	turnCoverage
)

func sharedStrings(t *model.Record) [turnShared]string {
	return [turnShared]string{
		t.SessionID, string(t.Agent), t.Model, t.Provider, t.Endpoint, t.Project, t.CommandDir, t.ProjectRemote,
		t.Branch, string(t.RuntimeAgent), t.RuntimeSessionID, t.ExcludedReason, t.ServiceTier, t.InferenceGeo, t.UnpricedReason,
	}
}

func turnCount(logs [][]model.Record) int {
	n := 0
	for _, turns := range logs {
		n += len(turns)
	}
	return n
}

// encode all the blocks as one run of changes, including across block boundaries
func (e *cacheEncoder) turns(logs ...[]model.Record) error {
	e.uint(uint64(turnCount(logs)))
	if e.strings == nil {
		e.strings = map[string]uint64{}
	}
	clear(e.strings)
	var last, now [turnShared]string
	var clock int64
	for _, turns := range logs {
		for i := range turns {
			t := &turns[i]
			var mask uint64
			if i > 0 && t.Attributes == turns[i-1].Attributes {
				if last[modelIndex] != t.Model {
					now[modelIndex] = t.Model
					mask |= 1 << modelIndex
				}
				if last[commandIndex] != t.CommandDir {
					now[commandIndex] = t.CommandDir
					mask |= 1 << commandIndex
				}
			} else {
				now = sharedStrings(t)
				for j := range now {
					if now[j] != last[j] {
						mask |= 1 << j
					}
				}
			}
			zoned := t.Timestamp.Location() != time.UTC
			mask |= flag(t.Subagent, turnSubagent) | flag(t.Aggregate, turnAggregate) | flag(t.ReplayHeuristic, turnReplay) |
				flag(t.Credits != nil, turnCredits) | flag(zoned, turnZoned) | flag(t.Copies != 0, turnCopies) | flag(t.Coverage != nil, turnCoverage)
			e.uint(mask)
			// only write the changed fields, in their original order
			for changed := mask & (1<<turnShared - 1); changed != 0; changed &= changed - 1 {
				j := bits.TrailingZeros64(changed)
				e.shared(now[j])
				last[j] = now[j]
			}
			e.text(t.Key)
			if zoned {
				stamp, err := t.Timestamp.MarshalBinary()
				if err != nil {
					return err
				}
				e.text(string(stamp))
			} else {
				sec := t.Timestamp.Unix()
				e.int(sec - clock)
				e.uint(uint64(t.Timestamp.Nanosecond()))
				clock = sec
			}
			u := &t.Usage
			counts := [...]int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.CacheWrite1h, u.Reasoning, u.ContextTokens, u.Unclassified}
			at := len(e.buf)
			e.buf = append(e.buf, 0)
			var present byte
			for j, v := range counts {
				if v != 0 {
					present |= 1 << j
					e.int(v)
				}
			}
			e.buf[at] = present
			if t.Credits != nil {
				e.buf = binary.LittleEndian.AppendUint64(e.buf, math.Float64bits(*t.Credits))
			}
			if t.Copies != 0 {
				e.int(t.Copies)
			}
			if c := t.Coverage; c != nil {
				e.int(int64(c.CounterDelay))
				e.uint(uint64(len(c.Included))<<2 | flag(c.Copy, 1) | flag(c.Shutdown != nil, 2))
				if u := c.Shutdown; u != nil {
					for _, n := range [...]int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.CacheWrite1h, u.Reasoning, u.ContextTokens, u.Unclassified} {
						e.int(n)
					}
				}
				for _, key := range c.Included {
					e.text(key)
				}
			}
		}
	}
	return nil
}

func flag(set bool, bit uint64) uint64 {
	if set {
		return bit
	}
	return 0
}

func encodeCacheRecord(namespace, fingerprint string, logs ...[]model.Record) ([]byte, []byte, error) {
	e := cacheEncoder{buf: make([]byte, 0, 64+turnCount(logs)*96)}
	e.uint(scanCacheVersion)
	e.text(namespace)
	e.text(fingerprint)
	start := len(e.buf)
	if err := e.turns(logs...); err != nil {
		return nil, nil, err
	}
	// a fixed trailer catches a file cut short at a field boundary
	e.buf = append(e.buf, "end"...)
	return e.buf, e.buf[start : len(e.buf)-3], nil
}

// cacheDecoder hands out strings that share the record's memory, so a call
// costs no allocation of its own.
type cacheDecoder struct {
	buf     string
	strings []string
	err     error
}

func (d *cacheDecoder) uint() uint64 {
	if len(d.buf) >= 3 {
		a := d.buf[0]
		if a < 128 {
			d.buf = d.buf[1:]
			return uint64(a)
		}
		b := d.buf[1]
		if b < 128 {
			d.buf = d.buf[2:]
			return uint64(a-128) | uint64(b)<<7
		}
		if c := d.buf[2]; c < 128 {
			d.buf = d.buf[3:]
			return uint64(a-128) | uint64(b-128)<<7 | uint64(c)<<14
		}
	}
	return d.long()
}

func (d *cacheDecoder) long() uint64 {
	var v uint64
	for i := range min(len(d.buf), binary.MaxVarintLen64) {
		c := d.buf[i]
		if c < 0x80 {
			d.buf = d.buf[i+1:]
			return v | uint64(c)<<(7*i)
		}
		v |= uint64(c&0x7f) << (7 * i)
	}
	d.fail()
	return 0
}

func (d *cacheDecoder) int() int64 {
	v := d.uint()
	return int64(v>>1) ^ -int64(v&1)
}

func (d *cacheDecoder) bytes(n uint64) string {
	if n > uint64(len(d.buf)) {
		d.fail()
		return ""
	}
	b := d.buf[:n]
	d.buf = d.buf[n:]
	return b
}

func (d *cacheDecoder) text() string { return d.bytes(d.uint()) }

func (d *cacheDecoder) shared() string {
	i := d.uint()
	switch {
	case d.err != nil:
		return ""
	case i < uint64(len(d.strings)):
		return d.strings[i]
	case i == uint64(len(d.strings)):
		s := d.text()
		d.strings = append(d.strings, s)
		return s
	}
	d.fail()
	return ""
}

func (d *cacheDecoder) fail() {
	if d.err == nil {
		d.err = errCacheCodec
	}
	d.buf = ""
}

func (d *cacheDecoder) turns() []model.Record { return d.turnsExtra(0) }
func (d *cacheDecoder) turnsExtra(extra int) []model.Record {
	n := d.uint()
	// at least a mask, key length, two clock fields and a token mask
	if d.err != nil || n > uint64(len(d.buf))/5 {
		d.fail()
		return nil
	}
	var turns []model.Record
	var space *turnSpace
	if n > 0 && n <= minTurnSpace && extra == 0 {
		space = newTurnSpace()
		turns = space.free[:n]
	} else {
		turns = make([]model.Record, n, int(n)+extra)
	}
	if !d.decodeTurns(int(n), turns, nil) {
		return nil
	}
	if space != nil {
		return space.keep(turns)
	}
	return turns
}

// A comparison reuses a single record instead of materialising the database twice
func (d *cacheDecoder) decodeTurns(n int, turns []model.Record, match func(*model.Record) bool) bool {
	var clock int64
	// only the marked strings change from one call to the next
	var attrs model.Attributes
	var modelID, dir string
	shared := [turnShared]*string{
		&attrs.SessionID, (*string)(&attrs.Agent), &modelID, &attrs.Provider, &attrs.Endpoint, &attrs.Project, &dir, &attrs.ProjectRemote,
		&attrs.Branch, (*string)(&attrs.RuntimeAgent), &attrs.RuntimeSessionID, &attrs.ExcludedReason, &attrs.ServiceTier, &attrs.InferenceGeo, &attrs.UnpricedReason,
	}
	var current *model.Attributes
	var flags uint64
	for i := range n {
		mask := d.uint()
		for changed := mask & (1<<turnShared - 1); changed != 0; changed &= changed - 1 {
			*shared[bits.TrailingZeros64(changed)] = d.shared()
		}
		t := &turns[0]
		if match == nil {
			t = &turns[i]
		}
		*t = model.Record{Model: modelID, CommandDir: dir}
		u := &t.Usage
		fields := [...]*int64{&u.Input, &u.Output, &u.CacheRead, &u.CacheWrite, &u.CacheWrite1h, &u.Reasoning, &u.ContextTokens, &u.Unclassified}
		t.Key = d.text()
		if mask&turnZoned != 0 {
			if err := t.Timestamp.UnmarshalBinary([]byte(d.text())); err != nil {
				d.fail()
			}
		} else {
			clock += d.int()
			t.Timestamp = time.Unix(clock, int64(d.uint())).UTC()
		}
		if len(d.buf) == 0 {
			d.fail()
			return false
		}
		counts := d.buf[0]
		d.buf = d.buf[1:]
		for ; counts != 0; counts &= counts - 1 {
			*fields[bits.TrailingZeros8(counts)] = d.int()
		}
		attrs.Credits = nil
		if mask&turnCredits != 0 {
			if b := d.bytes(8); len(b) == 8 {
				credits := math.Float64frombits(binary.LittleEndian.Uint64([]byte(b)))
				attrs.Credits = &credits
			}
		}
		if mask&turnCopies != 0 {
			t.Copies = d.int()
		}
		if mask&turnCoverage != 0 {
			c := &model.Coverage{CounterDelay: time.Duration(d.int())}
			info := d.uint()
			c.Copy = info&1 != 0
			if info&2 != 0 {
				c.Shutdown = &model.Usage{Input: d.int(), Output: d.int(), CacheRead: d.int(), CacheWrite: d.int(), CacheWrite1h: d.int(), Reasoning: d.int(), ContextTokens: d.int(), Unclassified: d.int()}
			}
			if n := info >> 2; n > 0 {
				if n > uint64(len(d.buf)) {
					d.fail()
					return false
				}
				c.Included = make([]string, n)
				for j := range c.Included {
					c.Included[j] = d.text()
				}
			}
			t.Coverage = c
		}
		if d.err != nil {
			return false
		}
		// model and command directory can change without new shared attributes
		state := mask & (turnSubagent | turnAggregate | turnReplay | turnCredits)
		if current == nil || state != flags || mask&(attributeChanges|turnCredits) != 0 {
			attrs.Subagent, attrs.Aggregate, attrs.ReplayHeuristic = mask&turnSubagent != 0, mask&turnAggregate != 0, mask&turnReplay != 0
			current = new(attrs)
			flags = state
		}
		t.Attributes = current
		if match != nil && !match(t) {
			return false
		}
	}
	return true
}

func decodeCacheRecord(raw []byte) (scanCacheRecord, error) {
	d := cacheDecoder{buf: string(raw)}
	var record scanCacheRecord
	record.Version = int(d.uint())
	record.Namespace = d.text()
	record.Fingerprint = d.text()
	record.Turns = d.turns()
	if d.bytes(3) != "end" || d.buf != "" || d.err != nil {
		return record, errCacheCodec
	}
	return record, nil
}
