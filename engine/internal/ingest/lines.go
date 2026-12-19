package ingest

import (
	"bufio"
	"bytes"
	"io"
	"iter"
)

// transcripts may embed whole files, so only reject records well beyond ordinary multi-megabyte lines
const maxLine = 64 << 20

func jsonLines(r io.Reader) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		br := bufio.NewReaderSize(r, 256<<10)
		var overflow []byte
		for {
			line, err := br.ReadSlice('\n')
			if err == bufio.ErrBufferFull {
				if len(overflow)+len(line) > maxLine {
					overflow = overflow[:0]
					if err := discardLine(br); err != nil {
						return
					}
					continue
				}
				overflow = append(overflow, line...)
				continue
			}
			if len(overflow) > 0 {
				overflow = append(overflow, line...)
				line = overflow
			}
			// A short tail that includes the newline never takes the buffer-full size check.
			if len(line) > maxLine {
				overflow = overflow[:0]
				if err != nil {
					return
				}
				continue
			}
			if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
				if !yield(trimmed) {
					return
				}
			}
			overflow = overflow[:0]
			if err != nil {
				return
			}
		}
	}
}

func discardLine(br *bufio.Reader) error {
	for {
		_, err := br.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			continue
		}
		return err
	}
}
