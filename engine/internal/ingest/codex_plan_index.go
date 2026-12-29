package ingest

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/zeebo/xxh3"
)

// keep only the location of the latest reading in each of the five
// rollouts. A zero length means a complete scan found no reading.
type limitEntry struct {
	Key       [16]byte
	Span      lineSpan
	Check     uint64
	CanExtend bool
}

type limitIndex [codexPlanFiles]limitEntry

func loadLimitIndex(path string) limitIndex {
	f, err := os.Open(path)
	if err != nil {
		return limitIndex{}
	}
	defer f.Close()
	var entries limitIndex
	data := make([]byte, binary.Size(entries)+4)
	if _, err := io.ReadFull(f, data); err != nil || crc32.ChecksumIEEE(data[4:]) != binary.LittleEndian.Uint32(data) {
		return limitIndex{}
	}
	if _, err := binary.Decode(data[4:], binary.LittleEndian, &entries); err != nil {
		return limitIndex{}
	}
	return entries
}

func (x limitIndex) save(path string) {
	data, err := binary.Append(make([]byte, 4), binary.LittleEndian, x)
	if err != nil {
		return
	}
	binary.LittleEndian.PutUint32(data, crc32.ChecksumIEEE(data[4:]))
	_ = replaceCacheFile(path, func(f *os.File) error {
		_, err := f.Write(data)
		return err
	})
}

func sameLog(f *os.File, info fs.FileInfo) bool {
	after, err := f.Stat()
	return err == nil && os.SameFile(info, after) && logStamp(info) == logStamp(after)
}

func (e limitEntry) read(f *os.File, info fs.FileInfo) (limitReading, bool) {
	n := int64(e.Span.Size)
	if n == 0 {
		return limitReading{}, true
	}
	if n > maxLine || e.Span.Offset < 0 || e.Span.Offset > info.Size()-n {
		return limitReading{}, false
	}
	raw := make([]byte, n)
	if _, err := f.ReadAt(raw, e.Span.Offset); err != nil {
		return limitReading{}, false
	}
	raw = bytes.TrimSpace(raw)
	if xxh3.Hash(raw) != e.Check {
		return limitReading{}, false
	}
	r := readLimits(raw, info.ModTime())
	return r, r.limits != nil
}

type limitCandidate struct {
	ready  bool
	entry  limitEntry
	latest time.Time
	base   int64
}

func (c *limitCandidate) observe(line []byte, span lineSpan) bool {
	if !hasRateLimits(line, false) {
		return true
	}
	at, ok := limitTime(line)
	if !ok {
		return false
	}
	if c.entry.Span.Size == 0 || !at.Before(c.latest) {
		c.latest = at
		c.entry.Span = span
		c.entry.Span.Offset += c.base
		c.entry.Check = xxh3.Hash(line)
	}
	return true
}

// only rank records with a single, unescaped timestamp. A second
// timestamp key would end in p" or P" or contain an escape. Unusual
// layouts, or a winner the decoder rejects, get a full scan.
func limitTime(line []byte) (time.Time, bool) {
	const prefix = `{"timestamp":"`
	rest, ok := bytes.CutPrefix(line, []byte(prefix))
	if !ok {
		return time.Time{}, false
	}
	stamp, tail, ok := bytes.Cut(rest, []byte{'"'})
	if !ok || bytes.Contains(tail, []byte(`p"`)) || bytes.Contains(tail, []byte(`P"`)) || bytes.IndexByte(tail, '\\') >= 0 {
		return time.Time{}, false
	}
	return parseRFC3339UTC(stamp)
}

func limitKey(path, stamp string) [16]byte {
	return xxh3.HashString128(parserVersion() + "\x00" + path + "\x00" + stamp).Bytes()
}

func (x *limitIndex) find(key [16]byte) (limitEntry, bool) {
	for _, e := range x {
		if e.Key == key {
			return e, true
		}
	}
	return limitEntry{}, false
}

// only reuse the position after the usage reader has checked every byte
// in the prefix. The fallback decoder can use the file's modification
// time as the observation time, which changes when a file grows.
func (s *windowScan) resume(f *os.File, old logPrefix) *limitCandidate {
	if s == nil {
		return nil
	}
	hint := s.track(f.Name())
	if hint == nil {
		return nil
	}
	e, ok := s.index.find(limitKey(f.Name(), old.stamp))
	if !ok || !e.CanExtend {
		return nil
	}
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	prior, ok := e.read(f, info)
	if !ok {
		return nil
	}
	*hint = limitCandidate{latest: prior.at, entry: e, base: old.size}
	return hint
}
