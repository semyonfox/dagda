package ingest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
	"github.com/zeebo/xxh3"
)

// history v1 uses the packed turn representation, independently of the
// disposable cache header, parser fingerprint and local time zone
const historyHeader = "dagda usage history 1\n"

// stream new calls while the first scan still owns the encoding buffer
type historyStage struct {
	agent   model.Agent
	skipped []uint64
	path    string
	file    *os.File
	writer  *bufio.Writer
	size    int64
	err     error
	torn    bool      // the saved file ends in an incomplete write
	since   time.Time // blocks with nothing later can stay unread
}

func (h *historyStage) stage(t *historyTag) {
	if h.err != nil {
		return
	}
	if h.file == nil {
		if _, err := os.Lstat(h.path); !errors.Is(err, os.ErrNotExist) {
			h.err = os.ErrExist
			return
		}
		dir := filepath.Dir(h.path)
		if h.err = os.MkdirAll(dir, 0700); h.err != nil {
			return
		}
		h.file, h.err = os.CreateTemp(dir, ".history-*")
		if h.err != nil {
			return
		}
		h.writer = bufio.NewWriterSize(h.file, 64<<10)
	}
	t.offset = h.size
	t.size = uint32(len(t.raw))
	t.checksum = crc32.Checksum(t.raw, crcTable)
	_, h.err = h.writer.Write(t.raw)
	h.size += int64(len(t.raw))
}

func (h *historyStage) cancel() {
	if h.file != nil {
		h.file.Close()
		os.Remove(h.file.Name())
	}
}

// one block holds one log or one database snapshot. Tags let an unchanged
// live source stand in for its saved calls without decoding them twice
type historyTag struct {
	offset         int64
	size, checksum uint32
	sum            uint64
	source, stamp  uint32
	copies         bool
	raw            []byte
	count          int
	first          string
}

func sourceTag(path string) uint32 { return uint32(xxh3.HashString(path)) }

// cached logs keep their original keys. If another file supplies an ID,
// the saved copy must use the reconciled records instead
func revisedLog(ctx context.Context, i int) {
	if cache, _ := ctx.Value(fileCacheContextKey{}).(*logCache); cache != nil && cache.tags != nil {
		cache.tags[i] = historyTag{source: cache.tags[i].source, stamp: cache.tags[i].stamp, copies: cache.tags[i].copies}
	}
}

type historyBlock struct {
	raw                   []byte
	tag                   uint64
	count, size, checksum uint32
	source, reader        uint32 // where the calls were read, and by which build
	stamp                 uint32 // how the source looked, if one file or database
	copies                bool   // it repeats calls from another log, which can hold their real date
	newest                uint32 // Unix time of the last call
	offset                int64
	logs                  [][]model.Record
	damaged               bool
	live                  [][]model.Record // the same calls, if their log still exists
}

const historyEntrySize = 48

var (
	errHistoryTail    = errors.New("incomplete save")
	errHistoryVersion = errors.New("unrecognised history version")
	errHistoryBusy    = errors.New("another scan is saving")
	errHistoryBlock   = errors.New("history checksum failed")
)

func historyIndex(f *os.File, size int64) ([]historyBlock, error) {
	var end [8 + len(historyHeader)]byte
	tail := size - int64(len(end))
	if tail < 0 {
		return nil, io.ErrUnexpectedEOF
	}
	if _, err := f.ReadAt(end[:], tail); err != nil {
		return nil, err
	}
	if string(end[8:]) != historyHeader {
		return nil, errHistoryTail
	}
	n := int64(binary.LittleEndian.Uint32(end[4:])) * historyEntrySize
	if n > tail || n > maxScanCacheSize {
		return nil, errors.New("invalid history index length")
	}
	raw := make([]byte, n)
	if _, err := f.ReadAt(raw, tail-n); err != nil {
		return nil, err
	}
	if binary.LittleEndian.Uint32(end[:]) != crc32.Checksum(raw, crcTable) {
		return nil, errors.New("history index checksum failed")
	}
	blocks := make([]historyBlock, n/historyEntrySize)
	for i := range blocks {
		b := &blocks[i]
		b.tag = binary.LittleEndian.Uint64(raw)
		b.offset = int64(binary.LittleEndian.Uint64(raw[8:]))
		b.count = binary.LittleEndian.Uint32(raw[16:])
		b.size = binary.LittleEndian.Uint32(raw[20:])
		b.checksum = binary.LittleEndian.Uint32(raw[24:])
		b.source = binary.LittleEndian.Uint32(raw[28:])
		b.reader = binary.LittleEndian.Uint32(raw[32:])
		b.newest = binary.LittleEndian.Uint32(raw[36:])
		b.stamp = binary.LittleEndian.Uint32(raw[40:])
		b.copies = binary.LittleEndian.Uint32(raw[44:]) != 0
		if b.offset < 0 || b.offset > tail-n-int64(b.size) || b.size > maxScanCacheSize || b.count == 0 || b.count > b.size/5 {
			return nil, errors.New("invalid history entry")
		}
		raw = raw[historyEntrySize:]
	}
	return blocks, nil
}

// look backwards only after an interrupted write. The next save adds a
// complete snapshot after the damaged bytes, so nothing is overwritten
func lastCompleteIndex(f *os.File, size int64) ([]historyBlock, error) {
	if size == 0 {
		return nil, nil
	}
	blocks, err := historyIndex(f, size)
	if err == nil {
		return blocks, nil
	}
	var end [len(historyHeader) + 4]byte
	n, _ := f.ReadAt(end[:], max(0, size-int64(len(end))))
	if later, _ := regexp.Match(`dagda usage history ([2-9]|\d\d+)\n$`, end[:n]); later {
		return nil, errHistoryVersion
	}
	var window [64 << 10]byte
	for end := size - 1; end > int64(len(historyHeader)); {
		start := max(0, end-int64(len(window)))
		buf := window[:end-start]
		if _, readErr := f.ReadAt(buf, start); readErr != nil {
			break
		}
		for {
			at := bytes.LastIndex(buf, []byte(historyHeader))
			if at < 0 {
				break
			}
			if earlier, readErr := historyIndex(f, start+int64(at+len(historyHeader))); readErr == nil {
				return earlier, fmt.Errorf("%w, using an earlier complete snapshot", err)
			}
			buf = buf[:at]
		}
		if start == 0 {
			break
		}
		end = start + int64(len(historyHeader)) - 1
	}
	return nil, err
}

func (b *historyBlock) read(f *os.File, buf []byte) ([]byte, error) {
	buf = slices.Grow(buf[:0], int(b.size))[:b.size]
	if _, err := f.ReadAt(buf, b.offset); err != nil {
		return nil, err
	}
	if crc32.Checksum(buf, crcTable) != b.checksum {
		return buf, errHistoryBlock
	}
	return buf, nil
}

// append the changed blocks and an index of all active blocks. Unchanged
// calls retain their offsets until compaction
func writeHistory(f, old *os.File, blocks []historyBlock, offset int64) error {
	index := make([]byte, 0, len(blocks)*historyEntrySize+8+len(historyHeader))
	extend := offset != 0
	w := bufio.NewWriterSize(f, 64<<10)
	e := cacheEncoders.Get().(*cacheEncoder)
	defer func() { clear(e.strings); cacheEncoders.Put(e) }()
	for i := range blocks {
		b := &blocks[i]
		if b.size == 0 || !extend {
			raw := b.raw
			if b.logs == nil {
				var err error
				e.buf, err = b.read(old, e.buf)
				if errors.Is(err, errHistoryBlock) && b.live != nil {
					b.logs = b.live
				} else if err != nil && !(b.damaged && errors.Is(err, errHistoryBlock)) {
					return err
				}
				raw = e.buf
			}
			if b.logs != nil && b.raw == nil {
				for j, log := range b.logs {
					b.logs[j] = withoutBadEndpoints(log)
				}
				e.buf = e.buf[:0]
				if err := e.turns(b.logs...); err != nil {
					return err
				}
				raw = e.buf
			}
			if len(raw) > maxScanCacheSize {
				return errors.New("usage history block too large")
			}
			b.offset = offset
			b.size = uint32(len(raw))
			if !b.damaged {
				b.checksum = crc32.Checksum(raw, crcTable)
			}
			if _, err := w.Write(raw); err != nil {
				return err
			}
			offset += int64(len(raw))
		}
		index = binary.LittleEndian.AppendUint64(index, b.tag)
		index = binary.LittleEndian.AppendUint64(index, uint64(b.offset))
		index = binary.LittleEndian.AppendUint32(index, b.count)
		index = binary.LittleEndian.AppendUint32(index, b.size)
		index = binary.LittleEndian.AppendUint32(index, b.checksum)
		index = binary.LittleEndian.AppendUint32(index, b.source)
		index = binary.LittleEndian.AppendUint32(index, b.reader)
		index = binary.LittleEndian.AppendUint32(index, b.newest)
		index = binary.LittleEndian.AppendUint32(index, b.stamp)
		var copies uint32
		if b.copies {
			copies = 1
		}
		index = binary.LittleEndian.AppendUint32(index, copies)
	}
	index = binary.LittleEndian.AppendUint32(index, crc32.Checksum(index, crcTable))
	index = binary.LittleEndian.AppendUint32(index, uint32(len(blocks)))
	index = append(index, historyHeader...)
	if _, err := w.Write(index); err != nil {
		return err
	}
	return w.Flush()
}

func (b *scanBatch) saveHistory(stage *historyStage, before os.FileInfo, prev *os.File, blocks []historyBlock) error {
	path := stage.path
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if b.commit == nil {
			lock.Close()
		}
	}()
	if err := lockHistory(lock); err != nil {
		if errors.Is(err, errLocked) {
			return errHistoryBusy
		}
		return fmt.Errorf("cannot lock %s: %w", path, err)
	}
	after, statErr := os.Lstat(path)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	if (after != nil || before != nil) && (!os.SameFile(before, after) || logStamp(before) != logStamp(after)) {
		return errHistoryBusy
	}
	var kept int64
	for _, b := range blocks {
		kept += int64(b.size)
	}
	var f *os.File
	var offset int64
	appending := prev != nil && (stage.torn || before.Size() < 2*kept+1<<20)
	if prev == nil && stage.file != nil && stage.err == nil {
		if err := stage.writer.Flush(); err != nil {
			return err
		}
		f, offset = stage.file, stage.size
		stage.file = nil
	} else if appending {
		offset = before.Size()
		f, err = os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	} else {
		f, err = os.CreateTemp(dir, ".history-*")
	}
	if err != nil {
		return err
	}
	if err = writeHistory(f, prev, blocks, offset); err != nil {
		if appending {
			err = errors.Join(err, f.Truncate(offset))
		}
		f.Close()
		if !appending {
			os.Remove(f.Name())
		}
		return err
	}
	// new calls are normally still in the agent's logs if a power cut stops them
	// reaching the disk. Older ones may only be here, and nothing can recover
	// a torn first save, so a whole file waits for the disk in parallel with
	// sorting and pricing
	replaces := !appending
	done := make(chan error, 1)
	b.commit = done
	go func() {
		defer close(done)
		defer lock.Close()
		if !appending {
			defer os.Remove(f.Name())
		}
		var err error
		if replaces {
			err = f.Sync()
		}
		err = errors.Join(err, f.Close())
		if err == nil && !appending {
			err = os.Rename(f.Name(), path)
		}
		if err != nil {
			done <- fmt.Errorf("could not save usage history %s: %w", path, err)
		}
	}()
	return nil
}
