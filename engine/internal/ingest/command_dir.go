package ingest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"sync"
)

var commandDirPatterns = []struct {
	re      func() *regexp.Regexp
	file    bool
	needles []string
}{
	{re: lazyRegexp("(?:^|[\\s;&|(\"'`])cd\\s+[\"']?((?:/|~/)[^\\s\"';&|)`\\\\]*)"), needles: []string{"cd"}},
	{re: lazyRegexp("\\bgit\\s+-C\\s+[\"']?((?:/|~/)[^\\s\"';&|)`\\\\]*)"), needles: []string{"-C"}},
	{re: lazyRegexp("\\b(?:make|pnpm|npm)\\s+(?:-C|--dir|--prefix)\\s+[\"']?((?:/|~/)[^\\s\"';&|)`\\\\]*)"), needles: []string{"-C", "--dir", "--prefix"}},
	{re: lazyRegexp(`\*\*\* (?:Add|Update|Delete) File:\s*((?:/|~/)[^\s\\]+)`), file: true, needles: []string{"*** "}},
}

// lazyRegexp compiles a pattern on first use. Package-level patterns compiled
// at init would cost every run, including statusline, which never parses a log.
func lazyRegexp(expr string) func() *regexp.Regexp {
	return sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(expr) })
}

func containsAny(text string, needles []string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

// Codex code mode can supply a workdir outside the shell text, which a later cd overrides
var workdirPattern = lazyRegexp(`(?:"workdir"|\bworkdir)\s*:\s*["']((?:/|~/)[^"'\n\\]*)["']`)

type shellArgs struct {
	Cmd     json.RawMessage `json:"cmd"`
	Command json.RawMessage `json:"command"`
	Workdir string          `json:"workdir"`
}

func commandDir(input, home string) string {
	var args shellArgs
	if strings.HasPrefix(strings.TrimSpace(input), "{") && json.Unmarshal([]byte(input), &args) == nil {
		// decoded, so quoted paths inside the command are no longer escaped
		if dir := cmp.Or(commandLocation(args.Cmd, home), commandLocation(args.Command, home)); dir != "" {
			return dir
		}
		if strings.HasPrefix(args.Workdir, "/") || strings.HasPrefix(args.Workdir, "~/") {
			return expandHomeDir(args.Workdir, home)
		}
		return ""
	}
	if dir := locationIn(input, home); dir != "" {
		return dir
	}
	if !strings.Contains(input, "workdir") {
		return ""
	}
	if m := workdirPattern().FindAllStringSubmatch(input, -1); len(m) > 0 {
		return expandHomeDir(m[len(m)-1][1], home)
	}
	return ""
}

func commandLocation(raw json.RawMessage, home string) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return locationIn(text, home)
		}
		return ""
	case '[':
		var argv []string
		if json.Unmarshal(raw, &argv) != nil {
			return ""
		}
		dir := ""
		for i, arg := range argv {
			if d := locationIn(arg, home); d != "" {
				dir = d
			}
			if i > 0 && (strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "~/")) {
				switch argv[i-1] {
				case "cd", "-C", "--dir", "--prefix":
					dir = expandHomeDir(arg, home)
				}
			}
		}
		return dir
	default:
		return ""
	}
}

func locationIn(text, home string) string {
	best, bestAt := "", -1
	for _, p := range commandDirPatterns {
		if !containsAny(text, p.needles) {
			continue
		}
		for _, m := range p.re().FindAllStringSubmatchIndex(text, -1) {
			if m[2] < bestAt {
				continue
			}
			dir := text[m[2]:m[3]]
			if p.file {
				dir = path.Dir(dir)
			}
			best, bestAt = dir, m[2]
		}
	}
	return expandHomeDir(best, home)
}

func fileDir(file, home string) string {
	if !strings.HasPrefix(file, "/") && !strings.HasPrefix(file, "~/") {
		return ""
	}
	return expandHomeDir(path.Dir(file), home)
}

func expandHomeDir(dir, home string) string {
	if strings.HasPrefix(dir, "~/") {
		if home == "" {
			return ""
		}
		return path.Join(home, dir[2:])
	}
	return dir
}
