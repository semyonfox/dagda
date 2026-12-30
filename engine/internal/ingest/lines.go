package ingest

import (
	"bytes"
	"io"
	"iter"
	"sync"
)

// bound the remaining JSON structure after removing large embedded strings
const maxLine = 64 << 20

// lineReader is reused, as thousands of short transcripts would otherwise each
// allocate one. The buffer stays in a core's own cache, which is faster than a
// larger one, and long holds a line that doesn't fit it.
type lineReader struct {
	buf  [256 << 10]byte
	long []byte
}

var lineReaders = sync.Pool{New: func() any { return new(lineReader) }}

func jsonLines(r io.Reader) iter.Seq[[]byte] {
	return filteredLines(r, nil)
}

// skip checks the first piece of a line that runs past the buffer. Tool output
// can run to megabytes and its header is often enough to discard it without
// joining the pieces
func filteredLines(r io.Reader, skip func([]byte) bool) iter.Seq[[]byte] {
	return locatedLines(r, skip, nil)
}

type lineSpan struct {
	Offset int64
	Size   uint32
}

// a summary needs the original line boundaries for ReadAt and must
// distinguish EOF from a short read. Positions include surrounding whitespace.
type lineCursor struct {
	lineSpan
	done    bool
	err     error
	ignored func([]byte, bool)
}

func locatedLines(r io.Reader, skip func([]byte) bool, span *lineCursor) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		var offset int64
		var large longJSON
		br := lineReaders.Get().(*lineReader)
		defer lineReaders.Put(br)
		br.long = br.long[:0]
		discard := false
		tail := br.buf[:0]
		for empty := 0; empty < 100; { // a reader that never returns anything is broken
			n, err := r.Read(br.buf[len(tail):])
			if n == 0 && err == nil {
				empty++
				continue
			}
			empty = 0
			offset += int64(n)
			rest := br.buf[:len(tail)+n]
			tail = br.buf[:0]
			for len(rest) > 0 {
				i := bytes.IndexByte(rest, '\n')
				if i < 0 {
					if discard || (len(br.long) == 0 && skip != nil && skip(rest)) {
						if span != nil && span.ignored != nil {
							span.ignored(rest, discard)
						}
						discard = true
					} else if err == nil && len(br.long) == 0 && len(rest) < len(br.buf) {
						// keep the start of the next record in the same buffer
						tail = append(tail, rest...)
					} else {
						br.long = large.add(br.long, rest)
						discard = len(br.long) > maxLine
					}
					break
				}
				line := rest[:i+1]
				rest = rest[i+1:]
				if discard {
					if span != nil && span.ignored != nil {
						span.ignored(line, true)
					}
					discard = false
					large = longJSON{}
					br.long = br.long[:0]
					continue
				}
				if len(br.long) > 0 {
					line = large.add(br.long, line)
					br.long = line[:0]
					if span != nil {
						span.lineSpan = large.span(offset-int64(len(rest)), len(line))
					}
					large = longJSON{}
					if len(line) > maxLine {
						continue
					}
				} else if span != nil {
					span.lineSpan = lineSpan{offset - int64(len(rest)+len(line)), uint32(len(line))}
				}
				if b := bytes.TrimSpace(line); len(b) > 0 && !yield(b) {
					return
				}
			}
			if err != nil {
				if span != nil {
					span.done = err == io.EOF
					if !span.done {
						span.err = err
					}
				}
				if line := bytes.TrimSpace(br.long); !discard && len(line) > 0 {
					if span != nil {
						span.lineSpan = large.span(offset, len(br.long))
					}
					yield(line)
				}
				return
			}
		}
	}
}

// reduce bulky JSON strings in place. at points at the first unread byte or
// the opening quote of a string that continues in the next buffer
type longJSON struct {
	at       int
	removed  int64
	dropping bool
}

func (p *longJSON) reduce(line []byte) []byte {
	const maxString = 256 << 10
	dst := line[:p.at]
	src := line[p.at:]
	for len(src) > 0 {
		i := bytes.IndexByte(src, '"')
		if i < 0 {
			dst = append(dst, src...)
			break
		}
		dst = append(dst, src[:i]...)
		src = src[i:]
		end := skipString(src, 0)
		if end < 0 {
			if len(src) > maxString {
				p.dropping = true
			}
			break
		}
		if p.dropping || end > maxString {
			dst = append(dst, '"', '"')
		} else {
			dst = append(dst, src[:end]...)
		}
		p.dropping = false
		src = src[end:]
	}
	p.at = len(dst)
	if p.dropping {
		// only the parity of the trailing backslashes affects the next quote
		escaped := false
		for i := len(src) - 1; i >= 0 && src[i] == '\\'; i-- {
			escaped = !escaped
		}
		dst = append(dst, '"')
		if escaped {
			dst = append(dst, '\\')
		}
	} else if len(src) != 0 && src[0] == '"' {
		dst = append(dst, src...)
	}
	p.removed += int64(len(line) - len(dst))
	return dst
}

func (p *longJSON) add(line, part []byte) []byte {
	line = append(line, part...)
	if len(line) > 2<<20 || p.removed > 0 {
		return p.reduce(line)
	}
	return line
}

func (p *longJSON) span(end int64, length int) lineSpan {
	n := int64(length) + p.removed
	return lineSpan{end - n, uint32(min(n, maxLine+1))}
}
