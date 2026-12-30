package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/clipperhouse/displaywidth"
)

// ANSI codes. Kept to the 16-colour basic set so the output looks right on a
// default terminal, over SSH, and inside tmux without a 256-colour TERM.
const (
	ansiReset         = "\x1b[0m"
	ansiBold          = "\x1b[1m"
	ansiDim           = "\x1b[2m"
	ansiRed           = "\x1b[31m"
	ansiGreen         = "\x1b[32m"
	ansiYellow        = "\x1b[33m"
	ansiBlue          = "\x1b[34m"
	ansiMagenta       = "\x1b[35m"
	ansiCyan          = "\x1b[36m"
	ansiWhite         = "\x1b[37m"
	ansiGrey          = "\x1b[90m"
	ansiBrightRed     = "\x1b[91m"
	ansiBrightGreen   = "\x1b[92m"
	ansiBrightBlue    = "\x1b[94m"
	ansiBrightMagenta = "\x1b[95m"
	ansiBrightCyan    = "\x1b[96m"
	ansiBrightWhite   = "\x1b[97m"
)

// richColor reports whether TERM or COLORTERM promise 256 colours, which is
// what lets brand shades be told apart; otherwise only the basic 16 are used.
func richColor() bool {
	term, colorterm := os.Getenv("TERM"), os.Getenv("COLORTERM")
	return strings.Contains(term, "256color") || colorterm == "truecolor" || colorterm == "24bit"
}

func ansi256(n int) string { return fmt.Sprintf("\x1b[38;5;%dm", n) }

type theme struct{ on, hideCost bool }

func (t theme) wrap(code, s string) string {
	if !t.on || s == "" {
		return s
	}
	return code + s + ansiReset
}

func (t theme) accent(s string) string { return t.wrap(ansiBold+ansiBlue, s) }
func (t theme) head(s string) string   { return t.wrap(ansiBold, s) }
func (t theme) rule(s string) string   { return t.wrap(ansiDim, s) }
func (t theme) dim(s string) string    { return t.wrap(ansiDim, s) }
func (t theme) warn(s string) string   { return t.wrap(ansiYellow, s) }
func (t theme) money(s string) string  { return t.wrap(ansiGreen, s) }
func (t theme) strong(s string) string { return t.wrap(ansiBold, s) }
func (t theme) label(s string) string  { return t.wrap(ansiCyan, s) }

// cells measures what a terminal draws, one grapheme cluster at a time, with
// styling escapes taking no room.
var cells = displaywidth.Options{ControlSequences: true}

func displayWidth(s string) int { return cells.String(s) }

func truncate(s string, width int) string {
	// a grapheme takes at most as many cells as its UTF-8 bytes
	if width <= 1 || len(s) <= width {
		return s
	}
	return cells.TruncateString(s, width, "…")
}

func truncateMiddle(s string, width int) string {
	remaining := displayWidth(s)
	if remaining <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	head := cells.TruncateString(s, width/2, "")
	tail := 0
	g := cells.StringGraphemes(s)
	for g.Next() && remaining > (width-1)/2 {
		tail += len(g.Value())
		remaining -= g.Width()
	}
	return head + "…" + s[tail:]
}

func pad(s string, width int, right bool) string {
	gap := width - displayWidth(s)
	if gap <= 0 {
		return s
	}
	fill := strings.Repeat(" ", gap)
	if right {
		return fill + s
	}
	return s + fill
}

func repeat(s string, n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(s, n)
}
