package ingest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"encoding/json/jsontext"
	"iter"
	"path"
	"strings"
	"sync"
)

// a command can be quoted twice, once in the arguments and once in the log
var shellBuffers = sync.Pool{New: func() any { return new([]byte) }}

func quotedLocation(raw []byte, home string, locate func([]byte, string) string) string {
	if len(raw) < 3 || raw[0] != '"' {
		return ""
	}
	if text := raw[1 : len(raw)-1]; plainText(text) {
		return locate(text, home)
	}
	buf := shellBuffers.Get().(*[]byte)
	text, err := jsontext.AppendUnquote((*buf)[:0], raw)
	if err != nil {
		var v string
		if json.Unmarshal(raw, &v) != nil {
			shellBuffers.Put(buf)
			return ""
		}
		text = append(text[:0], v...)
	}
	dir := locate(text, home)
	*buf = text[:0]
	shellBuffers.Put(buf)
	return dir
}

func commandDir(input []byte, home string) string {
	var cmd, command []byte
	var workdir string
	if bytes.HasPrefix(bytes.TrimLeft(input, shellSpace), []byte("{")) && eachField(input, func(key, v []byte) bool {
		switch string(key) {
		case "cmd":
			cmd = v
		case "command":
			command = v
		case "workdir":
			return textInto(&workdir, v)
		}
		return true
	}) {
		// decoded, so quoted paths inside the command are no longer escaped
		if dir := cmp.Or(commandLocation(cmd, home), commandLocation(command, home)); dir != "" {
			return dir
		}
		if strings.HasPrefix(workdir, "/") || strings.HasPrefix(workdir, "~/") {
			return expandHomeDir(workdir, home)
		}
		return ""
	}
	if dir := locationIn(input, home); dir != "" {
		return dir
	}
	return expandHomeDir(workdirIn(input), home)
}

// namesAPath is a cheap way to tell that a tool call, still in JSON, can't say
// where it worked. Every folder commandDir returns is an absolute or home path.
func namesAPath(raw []byte) bool {
	if bytes.Contains(raw, []byte(`\u`)) {
		return true
	}
	return bytes.IndexByte(raw, '/') >= 0 && (bytes.Contains(raw, []byte("workdir")) || namesShellDir(raw))
}

func namesShellDir(raw []byte) bool {
	if bytes.Contains(raw, []byte("cd")) || bytes.Contains(raw, []byte("*** ")) {
		return true
	}
	return bytes.IndexByte(raw, '-') >= 0 && (bytes.Contains(raw, []byte("-C")) || bytes.Contains(raw, []byte("--dir")) || bytes.Contains(raw, []byte("--prefix")))
}

func commandLocation(raw []byte, home string) string {
	if len(raw) == 0 || !(namesShellDir(raw) || bytes.Contains(raw, []byte(`\u`))) {
		return ""
	}
	switch raw[0] {
	case '"':
		return quotedLocation(raw, home, locationIn)
	case '[':
		var argv []string
		if json.Unmarshal(raw, &argv) != nil {
			return ""
		}
		dir := ""
		for i, arg := range argv {
			if d := locationIn([]byte(arg), home); d != "" {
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

// locationIn returns the last folder a shell command names with cd, git -C, a
// package manager's folder flag or a patch header. Every command an agent ran
// comes through here, so it looks for the words instead of running a regexp.
func locationIn(text []byte, home string) string {
	best, bestAt := "", -1
	keep := func(at int, dir string) {
		if dir != "" && at >= bestAt {
			best, bestAt = dir, at
		}
	}
	for at := range occurrences(text, "cd") {
		if at == 0 || strings.IndexByte(shellSpace+";&|(\"'`", text[at-1]) >= 0 {
			keep(at, folderArg(text[at+2:]))
		}
	}
	if bytes.IndexByte(text, '-') >= 0 {
		for at := range occurrences(text, "git") {
			if rest, ok := flagArg(text[at+3:], "-C"); ok && wordStart(text, at) {
				keep(at, folderArg(rest))
			}
		}
		for _, tool := range []string{"make", "npm", "pnpm"} {
			for at := range occurrences(text, tool) {
				if rest, ok := flagArg(text[at+len(tool):], "-C", "--dir", "--prefix"); ok && wordStart(text, at) {
					keep(at, folderArg(rest))
				}
			}
		}
	}
	for at := range occurrences(text, "*** ") {
		for _, change := range []string{"Add File:", "Update File:", "Delete File:"} {
			if rest, ok := bytes.CutPrefix(text[at+4:], []byte(change)); ok {
				if file := leadingPath(bytes.TrimLeft(rest, shellSpace), shellSpace+"\\"); file != "/" && file != "~/" && file != "" {
					keep(at, path.Dir(file))
				}
			}
		}
	}
	return expandHomeDir(best, home)
}

// workdirIn returns the last workdir set outside the shell text, which is how
// Codex code mode passes one. A cd inside the command overrides it.
func workdirIn(text []byte) string {
	dir := ""
	for at := range occurrences(text, "workdir") {
		rest := text[at+len("workdir"):]
		if at > 0 && text[at-1] == '"' && len(rest) > 0 && rest[0] == '"' {
			rest = rest[1:]
		} else if !wordStart(text, at) {
			continue
		}
		rest, ok := bytes.CutPrefix(bytes.TrimLeft(rest, shellSpace), []byte(":"))
		rest = bytes.TrimLeft(rest, shellSpace)
		if !ok || len(rest) == 0 || (rest[0] != '"' && rest[0] != '\'') {
			continue
		}
		found := leadingPath(rest[1:], "\"'\n\\")
		if end := 1 + len(found); found != "" && end < len(rest) && (rest[end] == '"' || rest[end] == '\'') {
			dir = found
		}
	}
	return dir
}

const shellSpace = " \t\n\f\r"

func occurrences(text []byte, word string) iter.Seq[int] {
	return func(yield func(int) bool) {
		for from := 0; ; {
			i := bytes.Index(text[from:], []byte(word))
			if i < 0 || !yield(from+i) {
				return
			}
			from += i + len(word)
		}
	}
}

func wordStart(text []byte, at int) bool {
	if at == 0 {
		return true
	}
	c := text[at-1]
	return c != '_' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z')
}

func flagArg(text []byte, flags ...string) (rest []byte, ok bool) {
	trimmed := bytes.TrimLeft(text, shellSpace)
	if len(trimmed) == len(text) {
		return nil, false
	}
	for _, flag := range flags {
		if rest, ok := bytes.CutPrefix(trimmed, []byte(flag)); ok {
			return rest, true
		}
	}
	return nil, false
}

// folderArg reads an absolute or home path that follows a space, with or
// without an opening quote.
func folderArg(text []byte) string {
	trimmed := bytes.TrimLeft(text, shellSpace)
	if len(trimmed) == len(text) || len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' || trimmed[0] == '\'' {
		trimmed = trimmed[1:]
	}
	return leadingPath(trimmed, shellSpace+"\"';&|)`\\")
}

func leadingPath(text []byte, stop string) string {
	if !bytes.HasPrefix(text, []byte("/")) && !bytes.HasPrefix(text, []byte("~/")) {
		return ""
	}
	if end := bytes.IndexAny(text, stop); end >= 0 {
		return string(text[:end])
	}
	return string(text)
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
