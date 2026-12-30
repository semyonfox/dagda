package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func copilotVSCodeSessionPaths(ctx context.Context, roots []string) ([]string, error) {
	byLocation := make(map[string]copilotVSCodeSessionPath)
	seenRoots := make(map[string]struct{})
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		if _, seen := seenRoots[root]; seen {
			continue
		}
		seenRoots[root] = struct{}{}

		info, err := os.Stat(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read VS Code Copilot root %q: %w", root, err)
		}
		useLog := copilotVSCodeUseLogSessionStorage(root)
		if !info.IsDir() {
			if !info.Mode().IsRegular() {
				continue
			}
			copilotVSCodeAddSessionFile(byLocation, root, useLog)
			continue
		}

		switch filepath.Base(root) {
		case "workspaceStorage":
			if err := copilotVSCodeWorkspacePaths(ctx, root, byLocation, useLog); err != nil {
				return nil, err
			}
		case "globalStorage":
			if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(root, "emptyWindowChatSessions"), byLocation, useLog); err != nil {
				return nil, err
			}
			if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(root, "transferredChatSessions"), byLocation, false); err != nil {
				return nil, err
			}
		case "no-workspace":
			if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(root, "chatSessions"), byLocation, useLog); err != nil {
				return nil, err
			}
		case "chatSessions", "emptyWindowChatSessions":
			if err := copilotVSCodeSessionDirPaths(ctx, root, byLocation, useLog); err != nil {
				return nil, err
			}
		case "transferredChatSessions":
			if err := copilotVSCodeSessionDirPaths(ctx, root, byLocation, false); err != nil {
				return nil, err
			}
		default:
			if err := copilotVSCodeWorkspacePaths(ctx, filepath.Join(root, "workspaceStorage"), byLocation, useLog); err != nil {
				return nil, err
			}
			if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(root, "globalStorage", "emptyWindowChatSessions"), byLocation, useLog); err != nil {
				return nil, err
			}
			if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(root, "globalStorage", "transferredChatSessions"), byLocation, false); err != nil {
				return nil, err
			}
		}
	}

	paths := make([]string, 0, len(byLocation))
	for _, candidate := range byLocation {
		paths = append(paths, candidate.path)
	}
	sort.Strings(paths)
	return paths, nil
}

type copilotVSCodeSessionPath struct {
	path string
	log  bool
}

func copilotVSCodeWorkspacePaths(ctx context.Context, workspaceStorage string, paths map[string]copilotVSCodeSessionPath, useLog bool) error {
	entries, err := os.ReadDir(workspaceStorage)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read VS Code workspace storage %q: %w", workspaceStorage, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		if err := copilotVSCodeSessionDirPaths(ctx, filepath.Join(workspaceStorage, entry.Name(), "chatSessions"), paths, useLog); err != nil {
			return err
		}
	}
	return nil
}

func copilotVSCodeSessionDirPaths(ctx context.Context, dir string, paths map[string]copilotVSCodeSessionPath, useLog bool) error {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read VS Code chat sessions %q: %w", dir, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() && (entry.Type()&os.ModeSymlink == 0 || !fileExists(filepath.Join(dir, entry.Name()))) {
			continue
		}
		copilotVSCodeAddSessionFile(paths, filepath.Join(dir, entry.Name()), useLog)
	}
	return nil
}

func copilotVSCodeAddSessionFile(paths map[string]copilotVSCodeSessionPath, path string, useLog bool) {
	extension := filepath.Ext(path)
	if extension != ".json" && extension != ".jsonl" {
		return
	}
	location := filepath.Join(filepath.Dir(path), strings.TrimSuffix(filepath.Base(path), extension))
	candidate := copilotVSCodeSessionPath{path: path, log: extension == ".jsonl"}
	current, exists := paths[location]
	// VS Code defaults to its operation log, but transferred sessions are always flat files
	if !exists || (candidate.log == useLog && current.log != useLog) {
		paths[location] = candidate
	}
}

const copilotVSCodeMaxSettingsBytes = 1 << 20

func copilotVSCodeUseLogSessionStorage(root string) bool {
	dir := filepath.Clean(root)
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		dir = filepath.Dir(dir)
	}
	// A direct session file can sit four levels below User. Do not wander above
	// the VS Code data tree looking for unrelated settings files.
	for depth := 0; depth < 5; depth++ {
		path := filepath.Join(dir, "settings.json")
		if fileExists(path) {
			return copilotVSCodeLogStorageSetting(path)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return true
}

func copilotVSCodeLogStorageSetting(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return true
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, int64(copilotVSCodeMaxSettingsBytes)+1))
	if err != nil || len(raw) > copilotVSCodeMaxSettingsBytes {
		return true
	}
	jsonBytes, ok := copilotVSCodeJSONC(raw)
	if !ok {
		return true
	}
	var settings map[string]json.RawMessage
	if json.Unmarshal(jsonBytes, &settings) != nil {
		return true
	}
	value, exists := settings["chat.useLogSessionStorage"]
	if !exists {
		return true
	}
	var enabled bool
	if json.Unmarshal(value, &enabled) != nil {
		return true
	}
	return enabled
}

// VS Code allows comments and trailing commas in settings.json, which
// encoding/json rejects, so blank them out first
func copilotVSCodeJSONC(raw []byte) ([]byte, bool) {
	withoutComments := make([]byte, 0, len(raw))
	inString, escaped := false, false
	for index := 0; index < len(raw); {
		current := raw[index]
		if inString {
			withoutComments = append(withoutComments, current)
			if escaped {
				escaped = false
			} else if current == '\\' {
				escaped = true
			} else if current == '"' {
				inString = false
			}
			index++
			continue
		}
		if current == '"' {
			inString = true
			withoutComments = append(withoutComments, current)
			index++
			continue
		}
		if current != '/' || index+1 == len(raw) {
			withoutComments = append(withoutComments, current)
			index++
			continue
		}
		switch raw[index+1] {
		case '/':
			index += 2
			for index < len(raw) && raw[index] != '\n' {
				index++
			}
			if index < len(raw) {
				withoutComments = append(withoutComments, '\n')
				index++
			}
		case '*':
			index += 2
			closed := false
			for index+1 < len(raw) {
				if raw[index] == '\n' {
					withoutComments = append(withoutComments, '\n')
				}
				if raw[index] == '*' && raw[index+1] == '/' {
					index += 2
					closed = true
					break
				}
				index++
			}
			if !closed {
				return nil, false
			}
			withoutComments = append(withoutComments, ' ')
		default:
			withoutComments = append(withoutComments, current)
			index++
		}
	}
	if inString {
		return nil, false
	}

	withoutTrailingCommas := make([]byte, 0, len(withoutComments))
	inString, escaped = false, false
	for index, current := range withoutComments {
		if inString {
			withoutTrailingCommas = append(withoutTrailingCommas, current)
			if escaped {
				escaped = false
			} else if current == '\\' {
				escaped = true
			} else if current == '"' {
				inString = false
			}
			continue
		}
		if current == '"' {
			inString = true
			withoutTrailingCommas = append(withoutTrailingCommas, current)
			continue
		}
		if current == ',' {
			next := index + 1
			for next < len(withoutComments) && (withoutComments[next] == ' ' || withoutComments[next] == '\t' || withoutComments[next] == '\r' || withoutComments[next] == '\n') {
				next++
			}
			if next < len(withoutComments) && (withoutComments[next] == '}' || withoutComments[next] == ']') {
				continue
			}
		}
		withoutTrailingCommas = append(withoutTrailingCommas, current)
	}
	return withoutTrailingCommas, !inString
}
