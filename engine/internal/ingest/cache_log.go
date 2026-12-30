package ingest

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zeebo/xxh3"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ADR-0003
// logCache keeps the calls parsed from each of one agent's log files in a
// single file. A changed log adds a record at the end and the later record
// wins, so a run writes only what is new. The file is rewritten once more than
// half of it is out of date.
type logCache struct {
	path string
	head string
	seed uint32

	history *historyStage
	tags    []historyTag
	records map[string]string // log path to its whole record
	size    int64             // bytes on disk, or 0 to start the file again
	hits    atomic.Int64

	mu    sync.Mutex
	used  map[string]int64 // payload bytes still in use, by log path
	added [][]byte

	// on a first scan, stream the records straight to a new cache.
	// the reader can reuse its encoding buffer for the next file
	fresh    *os.File
	writer   *bufio.Writer
	writeErr error
}

// cachedLog says what a record was parsed from. parent names another log the
// calls depend on, as a Codex fork does. check holds that parent's stamp
// or, for a standalone transcript, an optional digest of its contents.
type cachedLog struct {
	path, parser, stamp string
	parent, check       string
	warning             string
}

// logWarning is about the contents of a log that was read in full, so it can
// be cached with the calls and repeated
type logWarning struct{ text string }

func (w logWarning) Error() string { return w.text }

var crcTable = crc32.MakeTable(crc32.Castagnoli)

const logRecordHeader = 8 // length and checksum, four bytes each

func openLogCache(path, namespace string) *logCache {
	c := &logCache{path: path, head: fmt.Sprintf("dagda logs %d %s\n", scanCacheVersion, namespace), used: map[string]int64{}}
	// the checksum covers the namespace too, so a record another build adds to
	// this file can't be read as one of ours
	c.seed = crc32.Checksum([]byte(c.head), crcTable)
	c.records = map[string]string{}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxScanCacheSize || info.Size() < int64(len(c.head)) {
		return c
	}
	f, err := os.Open(path)
	if err != nil {
		return c
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	header := make([]byte, len(c.head))
	if _, err := io.ReadFull(r, header); err != nil || string(header) != c.head {
		return c
	}
	c.size = info.Size()
	remain := c.size - int64(len(c.head))
	// keep one immutable copy of each record. The decoder takes its strings
	// directly from that copy and can keep them for the whole report
	record := header[:logRecordHeader]
	for remain >= logRecordHeader {
		if _, err := io.ReadFull(r, record[:logRecordHeader]); err != nil {
			break
		}
		n := int64(binary.LittleEndian.Uint32(record)) + logRecordHeader
		if n > remain {
			break
		}
		record = slices.Grow(record[:logRecordHeader], int(n)-logRecordHeader)[:n]
		body := record[logRecordHeader:]
		if _, err := io.ReadFull(r, body); err != nil {
			break
		}
		if name, ok := recordPath(body); ok {
			if crc32.Update(c.seed, crcTable, body) == binary.LittleEndian.Uint32(record[4:]) {
				c.records[name] = string(record)
			} else {
				delete(c.records, name)
			}
		}
		remain -= n
	}
	if remain != 0 {
		c.size = 0 // a write was cut short, so nothing can follow it
	}
	return c
}

func readLogHeader(record, parser string) (cachedLog, cacheDecoder) {
	if len(record) < logRecordHeader {
		return cachedLog{}, cacheDecoder{}
	}
	d := cacheDecoder{buf: record[logRecordHeader:]}
	log := cachedLog{path: d.text(), parser: d.text(), stamp: d.text(), parent: d.text(), check: d.text(), warning: d.text()}
	if d.err != nil || log.parser != parser {
		return cachedLog{}, cacheDecoder{}
	}
	return log, d
}

// a longer file can have been edited anywhere. Hash the old bytes as we
// read past them and only reuse calls up to a complete line.
type transcript struct {
	f    *os.File
	hash xxh3.Hasher128
	last byte
	err  error
}

func (r *transcript) Read(dst []byte) (int, error) {
	n, err := r.f.Read(dst)
	if n > 0 {
		r.last = dst[n-1]
		r.hash.Write(dst[:n])
	}
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

func (r *transcript) checksum() string {
	if r.last != '\n' {
		return ""
	}
	return string(r.hash.Sum(nil))
}

func (r *transcript) matches(old *logPrefix) bool {
	br := lineReaders.Get().(*lineReader)
	defer lineReaders.Put(br)
	for left := old.size; left > 0; {
		n, err := io.ReadFull(r, br.buf[:min(int64(len(br.buf)), left)])
		if err != nil {
			return false
		}
		left -= int64(n)
	}
	return r.checksum() == old.check
}

func (r *transcript) restart() error {
	if _, err := r.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r.hash.Reset()
	r.last, r.err = 0, nil
	return nil
}

type logPrefix struct {
	stamp string
	size  int64
	check string
	calls cacheDecoder
}

// leave small logs and compressed archives on the plain reader. Only
// prepare a checksum for a recent log or one we have seen grow.
func (c *logCache) prefix(log cachedLog, info fs.FileInfo) (logPrefix, bool) {
	if info.Size() < 8<<20 || strings.HasSuffix(log.path, ".zst") {
		return logPrefix{}, false
	}
	old, d := readLogHeader(c.records[log.path], log.parser)
	if old.parent == "" {
		n, w := binary.Varint([]byte(old.stamp))
		if w > 0 && n > 0 && n < info.Size() {
			return logPrefix{stamp: old.stamp, size: n, check: old.check, calls: d}, true
		}
	}
	return logPrefix{}, time.Since(info.ModTime()) < time.Hour
}

// load returns the calls parsed from path if nothing they came from changed.
// stampOf says how a parent log looks now.
func (c *logCache) load(path, parser, stamp string, stampOf func(parent string) string) (turns []model.Record, warning string, ok bool) {
	record := c.records[path]
	log, d := readLogHeader(record, parser)
	if log.stamp != stamp || (log.parent != "" && stampOf(log.parent) != log.check) {
		return nil, "", false
	}
	turns = d.turns()
	if d.err != nil || d.buf != "" {
		return nil, "", false
	}
	c.hits.Add(1)
	c.mu.Lock()
	c.used[path] = int64(len(record))
	c.mu.Unlock()
	return turns, log.warning, true
}

// keep holds on to the calls of a log this run has no use for.
func (c *logCache) keep(path string) {
	if record, ok := c.records[path]; ok {
		c.mu.Lock()
		c.used[path] = int64(len(record))
		if c.history != nil {
			c.history.skipped = append(c.history.skipped, historyRecordTag(record))
		}
		c.mu.Unlock()
	}
}

var cacheEncoders = sync.Pool{New: func() any { return new(cacheEncoder) }}

// The first eight bytes already include a checksum of the entire record
func historyRecordTag(record string) uint64 { return xxh3.HashString(record[:min(128, len(record))]) }

func (c *logCache) changed() bool {
	return len(c.added) != 0 || c.fresh != nil || c.writeErr != nil
}

func (c *logCache) store(log cachedLog, turns []model.Record) (tag historyTag) {
	// a log usually repeats the same prefix and similar length keys
	size := 256
	if len(turns) > 0 {
		size += len(turns) * min(len(turns[0].Key)+28, 112)
	}
	e := cacheEncoders.Get().(*cacheEncoder)
	defer func() {
		clear(e.strings)
		cacheEncoders.Put(e)
	}()
	if cap(e.buf) < size {
		e.buf = make([]byte, 0, size)
	}
	e.buf = e.buf[:logRecordHeader]
	for _, s := range []string{log.path, log.parser, log.stamp, log.parent, log.check, log.warning} {
		e.text(s)
	}
	start := len(e.buf)
	if e.turns(turns) != nil || len(e.buf) > maxScanCacheSize {
		return
	}
	binary.LittleEndian.PutUint32(e.buf, uint32(len(e.buf)-logRecordHeader))
	binary.LittleEndian.PutUint32(e.buf[4:], crc32.Update(c.seed, crcTable, e.buf[logRecordHeader:]))
	if c.history != nil && len(turns) > 0 {
		tag.sum = xxh3.Hash(e.buf[:min(128, len(e.buf))])
		tag.count = len(turns)
		tag.first = turns[0].Key
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.size != 0 || len(c.records) != 0 {
		c.added = append(c.added, e.buf)
		if tag.count != 0 {
			tag.raw = e.buf[start:]
		}
		c.used[log.path] = int64(len(e.buf))
		e.buf = nil
		return
	}
	if c.writeErr != nil {
		return
	}
	if c.fresh == nil {
		c.fresh, c.writeErr = newCacheFile(c.path)
		if c.writeErr != nil {
			return
		}
		c.writer = bufio.NewWriterSize(c.fresh, 64<<10)
		if _, c.writeErr = c.writer.WriteString(c.head); c.writeErr != nil {
			return
		}
	}
	_, c.writeErr = c.writer.Write(e.buf)
	if tag.count != 0 {
		tag.raw = e.buf[start:]
		c.history.stage(&tag)
		tag.raw = nil
	}
	return tag
}

func (c *logCache) cancel() {
	if c.fresh != nil {
		c.fresh.Close()
		os.Remove(c.fresh.Name())
		c.fresh = nil
	}
}

func (c *logCache) save() error {
	if c.writeErr != nil {
		c.cancel()
		return c.writeErr
	}
	if c.fresh != nil {
		tmp := c.fresh
		defer os.Remove(tmp.Name())
		err := c.writer.Flush()
		c.fresh = nil
		return finishCacheFile(c.path, tmp, err)
	}
	var live int64
	for _, n := range c.used {
		live += n
	}
	total := c.size
	for _, record := range c.added {
		total += int64(len(record))
	}
	if c.size > 0 && total < 2*live+1<<20 {
		if len(c.added) == 0 {
			return nil
		}
		f, err := os.OpenFile(c.path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		// one append keeps concurrent writers from interleaving records
		data := c.added[0]
		if len(c.added) > 1 {
			data = bytes.Join(c.added, nil)
		}
		_, err = f.Write(data)
		return cmp.Or(err, f.Close())
	}
	return replaceCacheFile(c.path, func(f *os.File) error {
		// stream a new cache instead of joining another copy of every record
		w := bufio.NewWriterSize(f, 128<<10)
		if _, err := w.WriteString(c.head); err != nil {
			return err
		}
		for _, record := range c.added {
			if name, ok := recordPath(record[logRecordHeader:]); ok {
				delete(c.records, name)
			}
		}
		for name, record := range c.records {
			if c.used[name] == 0 {
				continue
			}
			if _, err := w.WriteString(record); err != nil {
				return err
			}
		}
		for _, record := range c.added {
			if _, err := w.Write(record); err != nil {
				return err
			}
		}
		return w.Flush()
	})
}

func recordPath(body []byte) (string, bool) {
	n, w := binary.Uvarint(body)
	if w <= 0 || n > uint64(len(body)-w) {
		return "", false
	}
	return string(body[w : w+int(n)]), true
}

func logStamp(info fs.FileInfo) string {
	var b [4 * binary.MaxVarintLen64]byte
	stamp := binary.AppendVarint(b[:0], info.Size())
	stamp = binary.AppendVarint(stamp, info.ModTime().UnixNano())
	if id, change := logIdentity(info); id != 0 || change != 0 {
		stamp = binary.AppendUvarint(stamp, id)
		stamp = binary.AppendVarint(stamp, change)
	}
	return string(stamp)
}

func replaceCacheFile(path string, write func(*os.File) error) error {
	tmp, err := newCacheFile(path)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	return finishCacheFile(path, tmp, write(tmp))
}

func newCacheFile(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(filepath.Dir(path), ".scan-*.tmp")
}

func finishCacheFile(path string, tmp *os.File, writeErr error) error {
	// no fsync: the cache is rebuilt from the logs, and a record torn by a
	// crash fails its length or checksum and is read again
	if err := cmp.Or(writeErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
