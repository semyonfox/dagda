package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const baseline = "engine/scripts/comment-baseline"

var (
	generated  = regexp.MustCompile(`(?im)^\s*(?://|/\*|#)\s*(?:code generated [^\r\n]* do not edit\.?|@generated\b[^\r\n]*?)\s*(?:\*/)?\s*$`)
	directive  = regexp.MustCompile(`^(?:go:\S+|line\s+|\+build\s+|nolint\b|lint:(?:ignore|file-ignore)\b|eslint-(?:disable|enable|env)\b|@ts-(?:expect-error|ignore|check|nocheck)\b|pragma\b|shellcheck\b|gofmt\b|indirect$)`)
	adr        = regexp.MustCompile(`^ADR-[0-9]{4}(?:\s.*)?$`)
	licence    = regexp.MustCompile(`(?i)^(?:copyright\b|spdx-(?:filecopyrighttext|license-identifier):|licensed under\b)`)
	jsTokens   = regexp.MustCompile("(?s)`(?:\\\\.|[^`\\\\])*`|\"(?:\\\\.|[^\"\\\\])*\"|'(?:\\\\.|[^'\\\\])*'|//[^\\r\\n]*|/\\*.*?\\*/")
	hashTokens = regexp.MustCompile(`"(?:\\.|[^"\\])*"|'[^']*'|^#![^\r\n]*|(?:^|[\t ;])#[^\r\n]*`)
)

func main() {
	printBaseline := flag.Bool("print", false, "print the current per-file counts")
	flag.Parse()
	if err := run(*printBaseline); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(printBaseline bool) error {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return err
	}
	if err := os.Chdir(strings.TrimSpace(string(root))); err != nil {
		return err
	}
	files, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return err
	}
	attributes := exec.Command("git", "check-attr", "-z", "--stdin", "linguist-generated", "linguist-vendored")
	attributes.Stdin = bytes.NewReader(files)
	values, err := attributes.Output()
	if err != nil {
		return err
	}
	skipped := make(map[string]bool)
	fields := strings.Split(string(values), "\x00")
	for i := 0; i+2 < len(fields); i += 3 {
		if fields[i+2] == "set" || fields[i+2] == "true" {
			skipped[fields[i]] = true
		}
	}
	paths := strings.Split(string(files), "\x00")
	slices.Sort(paths)
	var current bytes.Buffer
	for _, path := range slices.Compact(paths) {
		kind := sourceKind(path)
		if kind == "" || skipped[path] {
			continue
		}
		src, err := os.ReadFile(filepath.FromSlash(path))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if count := commentLines(kind, src); count > 0 {
			fmt.Fprintf(&current, "%d\t%s\n", count, path)
		}
	}
	if printBaseline {
		_, err := os.Stdout.Write(current.Bytes())
		return err
	}
	expected, err := os.ReadFile(baseline)
	if err != nil {
		return err
	}
	expected = bytes.ReplaceAll(expected, []byte("\r\n"), []byte("\n"))
	if bytes.Equal(expected, current.Bytes()) {
		return nil
	}
	previous := strings.Split(strings.TrimSpace(string(expected)), "\n")
	actual := strings.Split(strings.TrimSpace(current.String()), "\n")
	for _, line := range previous {
		if line != "" && !slices.Contains(actual, line) {
			fmt.Fprintln(os.Stderr, "baseline:", line)
		}
	}
	for _, line := range actual {
		if line != "" && !slices.Contains(previous, line) {
			fmt.Fprintln(os.Stderr, "current: ", line)
		}
	}
	return errors.New("comment counts differ from " + baseline +
		". Remove unnecessary comments, then run 'make comment-baseline' and review the diff")
}

func sourceKind(path string) string {
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "vendor", "third_party", "node_modules", "testdata", "fixtures", "generated", "migration", "migrations":
			return ""
		}
	}
	name := filepath.Base(path)
	if strings.HasSuffix(name, ".pb.go") || strings.HasSuffix(name, "_gen.go") ||
		strings.HasPrefix(name, "zz_generated") || strings.Contains(name, "_generated.") ||
		strings.Contains(name, ".generated.") || strings.HasSuffix(name, ".min.js") {
		return ""
	}
	switch filepath.Ext(name) {
	case ".go":
		return "go"
	case ".js", ".mjs", ".cjs", ".mod":
		return "js"
	case ".sh", ".yml", ".yaml", ".gitignore", ".gitattributes":
		return "hash"
	}
	if name == "Makefile" || strings.HasPrefix(path, ".githooks/") {
		return "hash"
	}
	return ""
}

func commentLines(kind string, src []byte) int {
	src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
	count := 0
	header := true
	skip := false
	licenceEnd := -1
	add := func(raw string, offset int, leading bool) {
		if leading && generated.MatchString(raw) {
			skip = true
		}
		body := strings.TrimSpace(strings.TrimSuffix(strings.TrimLeft(raw, "/#*"), "*/"))
		if strings.HasPrefix(raw, "#!") || directive.MatchString(body) ||
			(!strings.Contains(raw, "\n") && adr.MatchString(body)) {
			return
		}
		if leading {
			continuesLicence := licenceEnd >= 0 &&
				len(bytes.TrimSpace(src[licenceEnd:offset])) == 0 &&
				bytes.Count(src[licenceEnd:offset], []byte("\n")) == 1
			if licence.MatchString(body) || continuesLicence {
				licenceEnd = offset + len(raw)
				return
			}
		}
		count += 1 + strings.Count(raw, "\n")
	}
	switch kind {
	case "go":
		var lexer scanner.Scanner
		file := token.NewFileSet().AddFile("", -1, len(src))
		lexer.Init(file, src, nil, scanner.ScanComments)
		for {
			pos, tok, lit := lexer.Scan()
			switch tok {
			case token.EOF:
				return count
			case token.COMMENT:
				add(lit, file.Offset(pos), header)
				if skip {
					return 0
				}
			default:
				header = false
			}
		}
	case "js":
		end := 0
		for _, span := range jsTokens.FindAllIndex(src, -1) {
			header = header && len(bytes.TrimSpace(src[end:span[0]])) == 0
			raw := string(src[span[0]:span[1]])
			if strings.HasPrefix(raw, "/") {
				add(raw, span[0], header)
			} else {
				header = false
			}
			end = span[1]
		}
	default:
		offset := 0
		for _, line := range bytes.Split(src, []byte("\n")) {
			for _, span := range hashTokens.FindAllIndex(line, -1) {
				raw := strings.TrimSpace(string(line[span[0]:span[1]]))
				if strings.HasPrefix(raw, "#") {
					start := span[0] + bytes.IndexByte(line[span[0]:span[1]], '#')
					add(raw, offset+start, header && len(bytes.TrimSpace(line[:start])) == 0)
				}
			}
			trimmed := bytes.TrimSpace(line)
			header = header && (len(trimmed) == 0 || trimmed[0] == '#')
			offset += len(line) + 1
		}
	}
	if skip {
		return 0
	}
	return count
}
