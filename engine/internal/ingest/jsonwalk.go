package ingest

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"math/bits"
	"strings"
	"unicode/utf8"
)

// string values worth decoding alongside assistant messages
type usageHeaders uint8

const (
	sessionHeader usageHeaders = 1 << iota
	modelHeader
	workspaceHeader
	userHeader
	junieHeader
	piHeader
)

// a relevant record must have a matching string value.
// an escape in either of the first two letters still needs decoding.
func usageCandidate(line []byte, headers usageHeaders) bool {
	for {
		i := bytes.IndexByte(line, ':')
		if i < 0 {
			return false
		}
		next := skipSpace(line, i+1)
		if headers&piHeader != 0 && i >= 7 && next < len(line) && line[next] == '{' {
			key := line[:i]
			if key[i-1] != '"' {
				key = bytes.TrimRight(key, " \t\n\r")
			}
			if bytes.HasSuffix(key, []byte(`"usage"`)) || bytes.IndexByte(key[max(0, len(key)-32):], '\\') >= 0 {
				return true
			}
		}
		line = line[next:]
		if len(line) < 3 {
			return false
		}
		if line[0] != '"' {
			continue
		}
		switch string(line[1:3]) {
		case "as", `a\`, `\u`:
			return true
		case "se", `s\`:
			if headers&sessionHeader != 0 {
				return true
			}
		case "mo", `m\`:
			if headers&modelHeader != 0 {
				return true
			}
		case "us", `u\`:
			if headers&userHeader != 0 {
				return true
			}
		case "Ll", `L\`:
			if headers&junieHeader != 0 {
				return true
			}
		case "wo", `w\`:
			if headers&workspaceHeader != 0 {
				return true
			}
		}
	}
}

// discard the whole record on error. Keep v1's field matching and
// merge rules, but skip its extra validation pass for error reporting
var recordOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))

// These helpers read a few fields out of a transcript line without decoding
// the prompts and tool output around them. They only accept the plain shapes
// agents write and report false for anything else, and the caller then falls
// back to encoding/json.

// jsonCursor reads one JSON value front to back, so a line is only gone over
// once however deep the fields a reader wants are.
//
//	for key, ok := c.object(); ok; key, ok = c.next() { ... c.value() ... }
//
// Each value must be consumed before the next member is asked for.
type jsonCursor struct {
	b   []byte
	at  int
	bad bool
}

func (c *jsonCursor) peek() byte {
	c.at = skipSpace(c.b, c.at)
	if c.bad || c.at >= len(c.b) {
		return 0
	}
	return c.b[c.at]
}

// opens consumes the bracket a container starts with and reports whether it
// holds anything.
func (c *jsonCursor) opens(open, end byte) bool {
	if c.peek() != open {
		c.bad = true
		return false
	}
	c.at++
	if c.peek() == end {
		c.at++
		return false
	}
	return !c.bad
}

// comma moves past the comma before another member, or the closing bracket.
func (c *jsonCursor) comma(end byte) bool {
	switch c.peek() {
	case ',':
		c.at++
		return true
	case end:
		c.at++
	default:
		c.bad = true
	}
	return false
}

func (c *jsonCursor) object() (key []byte, ok bool) {
	if at := c.at; !c.bad && at+1 < len(c.b) && c.b[at] == '{' && c.b[at+1] == '"' {
		return c.compactKey(at)
	}
	if !c.opens('{', '}') {
		return nil, false
	}
	return c.key()
}

func (c *jsonCursor) next() (key []byte, ok bool) {
	// agents write no spaces, so nearly every member starts right here
	if at := c.at; !c.bad && at+1 < len(c.b) && c.b[at] == ',' && c.b[at+1] == '"' {
		return c.compactKey(at)
	}
	if c.at < len(c.b) && c.b[c.at] == '}' {
		c.at++
		return nil, false
	}
	if !c.comma('}') {
		return nil, false
	}
	return c.key()
}

// a key just after {" or ," has no whitespace to skip
func (c *jsonCursor) compactKey(at int) ([]byte, bool) {
	start := at + 2
	b := c.b
	for rest := b[start:]; len(rest) >= 8; rest = rest[8:] {
		const ones, high = 0x0101010101010101, 0x8080808080808080
		data := binary.LittleEndian.Uint64(rest)
		quote, slash := data^('"'*ones), data^('\\'*ones)
		// the first quote or escape in the next eight bytes
		hits := ((quote-ones)&^quote | (slash-ones)&^slash) & high
		if hits != 0 {
			i := len(b) - len(rest) + bits.TrailingZeros64(hits)/8
			if i+1 < len(b) && b[i] == '"' && b[i+1] == ':' {
				c.at = i + 2
				return b[start:i], true
			}
			break
		}
	}

	c.at++
	return c.key()
}

func (c *jsonCursor) key() ([]byte, bool) {
	if c.peek() != '"' {
		c.bad = true
		return nil, false
	}
	start := c.at
	end := skipString(c.b, c.at)
	if end < 0 {
		c.bad = true
		return nil, false
	}
	c.at = end
	if c.peek() != ':' {
		c.bad = true
		return nil, false
	}
	c.at++
	key := c.label(c.b[start:end])
	return key, !c.bad
}

// compare field and tool names in place unless JSON escaped the spelling
func (c *jsonCursor) label(v []byte) []byte {
	if len(v) < 2 || v[0] != '"' {
		return nil
	}
	if bytes.IndexByte(v, '\\') < 0 {
		return v[1 : len(v)-1]
	}
	var name string
	if json.Unmarshal(v, &name) != nil {
		c.bad = true
		return nil
	}
	return []byte(name)
}

// value consumes the next value and returns its text.
func (c *jsonCursor) value() []byte {
	// a short string with nothing escaped is by far the most common value
	if at := c.at; !c.bad && at < len(c.b) && c.b[at] == '"' {
		if n := bytes.IndexByte(c.b[at+1:], '"'); n >= 0 && c.b[at+n] != '\\' {
			c.at = at + n + 2
			return c.b[at:c.at]
		}
	}
	start := skipSpace(c.b, c.at)
	end := skipValue(c.b, start)
	if c.bad || end < 0 {
		c.bad = true
		return nil
	}
	c.at = end
	return c.b[start:end]
}

// done reports whether the value was well formed and nothing follows it.
func (c *jsonCursor) done() bool {
	return !c.bad && skipSpace(c.b, c.at) == len(c.b)
}

// eachField visits the members of a JSON object, which must fill b.
func eachField(b []byte, visit func(key, value []byte) bool) bool {
	c := jsonCursor{b: b}
	for key, ok := c.object(); ok; key, ok = c.next() {
		if v := c.value(); c.bad || !visit(key, v) {
			return false
		}
	}
	return c.done()
}

func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	return i
}

// skipString returns the index after the string that opens at i, or -1.
func skipString(b []byte, i int) int {
	start := i + 1
	for j := start; ; {
		n := bytes.IndexByte(b[j:], '"')
		if n < 0 {
			return -1
		}
		j += n
		escapes := 0
		for k := j - 1; k >= start && b[k] == '\\'; k-- {
			escapes++
		}
		j++
		if escapes%2 == 0 {
			return j
		}
	}
}

// skipValue returns the index after the value that starts at i, or -1.
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return -1
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				if i = skipString(b, i); i < 0 {
					return -1
				}
				continue
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return -1
	}
	start := i
	for i < len(b) && (b[i] == '-' || b[i] == '+' || b[i] == '.' || b[i] >= '0' && b[i] <= '9' || b[i] >= 'a' && b[i] <= 'z' || b[i] == 'E') {
		i++
	}
	if i == start {
		return -1
	}
	return i
}

func isNull(v []byte) bool { return string(v) == "null" }

// repeated is a string most lines of a log hold again, such as its session,
// folder or model.
type repeated string

// into is textInto, but a repeat shares the earlier string.
func (r *repeated) into(dst *string, v []byte) bool {
	last := string(*r)
	if len(v) == len(last)+2 && string(v[1:len(v)-1]) == last && v[0] == '"' && strings.IndexByte(last, '\\') < 0 {
		*dst = last
		return true
	}
	ok := textInto(dst, v)
	*r = repeated(*dst)
	return ok
}

// textInto decodes a JSON string. Byte slices may refer to the current line.
func textInto[T string | []byte](dst *T, v []byte) bool {
	if isNull(v) {
		return true
	}
	if len(v) < 2 || v[0] != '"' {
		return false
	}
	text := v[1 : len(v)-1]
	if !plainText(text) {
		if s, ok := unescape(text); ok {
			*dst = T(s)
			return true
		}
		// passing dst to Unmarshal would put the whole tool call on the heap
		var decoded string
		if json.Unmarshal(v, &decoded) != nil {
			return false
		}
		*dst = T(decoded)
		return true
	}
	if string(text) != string(*dst) {
		*dst = T(text)
	}
	return true
}

// plainText reports whether a JSON string is written exactly as it reads and
// is all ASCII. It checks eight bytes at a time.
func plainText(b []byte) bool {
	const ones, high = 0x0101010101010101, 0x8080808080808080
	for ; len(b) >= 8; b = b[8:] {
		w := binary.LittleEndian.Uint64(b)
		// a byte below a space or equal to a backslash borrows into its top bit
		if (w|(w-' '*ones)|((w^'\\'*ones)-ones))&high != 0 {
			return false
		}
	}
	for _, c := range b {
		if c < ' ' || c == '\\' || c >= 0x80 {
			return false
		}
	}
	return true
}

// unescape reads the short escapes that fill shell commands. Anything rarer is
// left to encoding/json.
func unescape(text []byte) (string, bool) {
	var b strings.Builder
	b.Grow(len(text))
	for {
		n := bytes.IndexByte(text, '\\')
		plain := text
		if n >= 0 {
			plain = text[:n]
		}
		for _, c := range plain {
			if c < ' ' {
				return "", false
			}
		}
		b.Write(plain)
		if n < 0 {
			break
		}
		if n+1 == len(text) {
			return "", false
		}
		switch c := text[n+1]; c {
		case '"', '\\', '/':
			b.WriteByte(c)
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		default:
			return "", false
		}
		text = text[n+2:]
	}
	s := b.String()
	return s, utf8.ValidString(s)
}

func (c *jsonCursor) take(prefix string) bool {
	if len(c.b)-c.at < len(prefix) || string(c.b[c.at:c.at+len(prefix)]) != prefix {
		return false
	}
	c.at += len(prefix)
	return true
}

// leave signs and unusually large numbers to encoding/json
func (c *jsonCursor) count(dst *int64) bool {
	start := skipSpace(c.b, c.at)
	at := start
	var n int64
	for at < len(c.b) {
		d := c.b[at] - '0'
		if d > 9 {
			break
		}
		n = n*10 + int64(d)
		at++
	}
	c.at = at
	if c.at == start {
		return isNull(c.value())
	}
	if c.at-start > 18 || c.at-start > 1 && c.b[start] == '0' {
		return false
	}
	*dst = n
	return true
}

func boolInto(dst *bool, v []byte) bool {
	switch string(v) {
	case "true":
		*dst = true
	case "false":
		*dst = false
	case "null":
	default:
		return false
	}
	return true
}
