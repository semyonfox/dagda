package ingest

import (
	"bytes"
	"io"
	"iter"
	"sync"
)

// transcripts may embed whole files, so only reject records well beyond ordinary multi-megabyte lines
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
	ignored func([]byte, bool)
}

func locatedLines(r io.Reader, skip func([]byte) bool, span *lineCursor) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		var offset int64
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
					if discard || len(br.long)+len(rest) > maxLine || (len(br.long) == 0 && skip != nil && skip(rest)) {
						if span != nil && span.ignored != nil {
							span.ignored(rest, discard)
						}
						discard = true
					} else if err == nil && len(br.long) == 0 && len(rest) < len(br.buf) {
						// keep the start of the next record in the same buffer
						tail = append(tail, rest...)
					} else {
						br.long = append(br.long, rest...)
					}
					break
				}
				line := rest[:i+1]
				rest = rest[i+1:]
				if discard || len(br.long)+len(line) > maxLine {
					if discard && span != nil && span.ignored != nil {
						span.ignored(line, true)
					}
					discard = false
					br.long = br.long[:0]
					continue
				}
				if len(br.long) > 0 {
					line = append(br.long, line...)
					br.long = line[:0]
				}
				if span != nil {
					span.lineSpan = lineSpan{offset - int64(len(rest)+len(line)), uint32(len(line))}
				}
				if b := bytes.TrimSpace(line); len(b) > 0 && !yield(b) {
					return
				}
			}
			if err != nil {
				if span != nil {
					span.done = err == io.EOF
				}
				if line := bytes.TrimSpace(br.long); !discard && len(line) > 0 {
					if span != nil {
						span.lineSpan = lineSpan{offset - int64(len(br.long)), uint32(len(br.long))}
					}
					yield(line)
				}
				return
			}
		}
	}
}
