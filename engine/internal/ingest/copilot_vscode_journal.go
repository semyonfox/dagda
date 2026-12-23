package ingest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

func copilotVSCodeSessionState(ctx context.Context, path string) (map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if filepath.Ext(path) == ".jsonl" {
		return copilotVSCodeReplayJSONL(ctx, path)
	}

	file, err := os.Open(path)
	if err != nil {
		// A session can disappear between directory discovery and this open.
		return nil, false, nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() > maxLine {
		return nil, false, nil
	}
	value, ok := copilotVSCodeDecode(file)
	if !ok {
		return nil, false, nil
	}
	state, ok := value.(map[string]any)
	return state, ok, nil
}

func copilotVSCodeReplayJSONL(ctx context.Context, path string) (map[string]any, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, false, nil
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 256<<10)
	var overflow []byte
	var state any
	hasBaseline := false
	for {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		line, readErr := reader.ReadSlice('\n')
		if readErr == bufio.ErrBufferFull {
			if len(overflow)+len(line) > maxLine {
				return nil, false, nil
			}
			overflow = append(overflow, line...)
			continue
		}
		if len(overflow) > 0 {
			if len(overflow)+len(line) > maxLine {
				return nil, false, nil
			}
			overflow = append(overflow, line...)
			line = overflow
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			entry, ok := copilotVSCodeDecodeBytes(trimmed)
			if !ok {
				if readErr == io.EOF && hasBaseline {
					break
				}
				return nil, false, nil
			}
			if !copilotVSCodeApplyMutation(&state, entry, &hasBaseline) {
				return nil, false, nil
			}
		}
		overflow = overflow[:0]
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, false, nil
		}
	}
	if !hasBaseline {
		return nil, false, nil
	}
	result, ok := state.(map[string]any)
	return result, ok, nil
}

func copilotVSCodeDecode(reader io.Reader) (any, bool) {
	decoder := json.NewDecoder(reader)
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, false
	}
	var extra any
	return value, decoder.Decode(&extra) == io.EOF
}

func copilotVSCodeDecodeBytes(raw []byte) (any, bool) {
	return copilotVSCodeDecode(bytes.NewReader(raw))
}

type copilotVSCodePathPart struct {
	key     string
	index   int
	isIndex bool
}

func copilotVSCodeApplyMutation(state *any, raw any, hasBaseline *bool) bool {
	entry, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	kind, ok := copilotVSCodeInteger(entry["kind"])
	if !ok {
		return false
	}
	switch kind {
	case 0:
		value, exists := entry["v"]
		if !exists {
			return false
		}
		*state = value
		*hasBaseline = true
		return true
	case 1:
		path, ok := copilotVSCodePath(entry["k"])
		value, exists := entry["v"]
		if !ok || !exists || !*hasBaseline {
			return false
		}
		return copilotVSCodeSet(*state, path, value, false)
	case 2:
		path, ok := copilotVSCodePath(entry["k"])
		if !ok || !*hasBaseline {
			return false
		}
		var values []any
		if rawValues, exists := entry["v"]; exists && rawValues != nil {
			var arrayOK bool
			values, arrayOK = rawValues.([]any)
			if !arrayOK {
				return false
			}
		}
		var start *int
		if rawStart, exists := entry["i"]; exists {
			value, ok := copilotVSCodeInteger(rawStart)
			if !ok || value < 0 || value > int64(^uint(0)>>1) {
				return false
			}
			index := int(value)
			start = &index
		}
		return copilotVSCodePush(*state, path, values, start)
	case 3:
		path, ok := copilotVSCodePath(entry["k"])
		return ok && *hasBaseline && copilotVSCodeSet(*state, path, nil, true)
	default:
		return false
	}
}

func copilotVSCodePath(value any) ([]copilotVSCodePathPart, bool) {
	parts, ok := value.([]any)
	if !ok {
		return nil, false
	}
	path := make([]copilotVSCodePathPart, 0, len(parts))
	for _, part := range parts {
		if key, ok := part.(string); ok {
			path = append(path, copilotVSCodePathPart{key: key})
			continue
		}
		index, ok := copilotVSCodeInteger(part)
		if !ok || index < 0 || index > int64(^uint(0)>>1) {
			return nil, false
		}
		path = append(path, copilotVSCodePathPart{index: int(index), isIndex: true})
	}
	return path, true
}

func (part copilotVSCodePathPart) mapKey() string {
	if part.isIndex {
		return strconv.Itoa(part.index)
	}
	return part.key
}

func copilotVSCodeSet(state any, path []copilotVSCodePathPart, value any, deleting bool) bool {
	if len(path) == 0 {
		// VS Code's ObjectMutationLog treats an empty set/delete path as a no-op.
		return true
	}
	parent, last, ok := copilotVSCodeParent(state, path)
	if !ok {
		return false
	}
	switch current := parent.(type) {
	case map[string]any:
		key := last.mapKey()
		if deleting {
			delete(current, key)
		} else {
			current[key] = value
		}
		return true
	case []any:
		if !last.isIndex || last.index >= len(current) {
			return false
		}
		if deleting {
			// JavaScript deletion in an array leaves a hole. nil is the closest
			// JSON-safe representation and cannot be mistaken for response data.
			current[last.index] = nil
		} else {
			current[last.index] = value
		}
		return true
	default:
		return false
	}
}

func copilotVSCodePush(state any, path []copilotVSCodePathPart, values []any, start *int) bool {
	if len(path) == 0 {
		return false
	}
	parent, last, ok := copilotVSCodeParent(state, path)
	if !ok {
		return false
	}
	var (
		array []any
		store func([]any)
	)
	switch current := parent.(type) {
	case map[string]any:
		key := last.mapKey()
		if existing, exists := current[key]; exists && existing != nil {
			var arrayOK bool
			array, arrayOK = existing.([]any)
			if !arrayOK {
				return false
			}
		}
		store = func(value []any) { current[key] = value }
	case []any:
		if !last.isIndex || last.index >= len(current) {
			return false
		}
		if existing := current[last.index]; existing != nil {
			var arrayOK bool
			array, arrayOK = existing.([]any)
			if !arrayOK {
				return false
			}
		}
		store = func(value []any) { current[last.index] = value }
	default:
		return false
	}
	if start != nil {
		if *start > len(array) {
			return false
		}
		array = array[:*start]
	}
	array = append(array, values...)
	store(array)
	return true
}

func copilotVSCodeParent(state any, path []copilotVSCodePathPart) (any, copilotVSCodePathPart, bool) {
	current := state
	for _, part := range path[:len(path)-1] {
		switch container := current.(type) {
		case map[string]any:
			value, exists := container[part.mapKey()]
			if !exists || value == nil {
				return nil, copilotVSCodePathPart{}, false
			}
			current = value
		case []any:
			if !part.isIndex || part.index >= len(container) || container[part.index] == nil {
				return nil, copilotVSCodePathPart{}, false
			}
			current = container[part.index]
		default:
			return nil, copilotVSCodePathPart{}, false
		}
	}
	return current, path[len(path)-1], true
}
