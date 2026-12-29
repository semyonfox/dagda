package ingest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gojson "github.com/goccy/go-json"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Gemini struct {
	root string
}

func NewGemini() *Gemini {
	return &Gemini{root: envDir("GEMINI_CONFIG_DIR", ".gemini")}
}

// knownProjects maps the tmp folders Gemini CLI registered to their project
// paths. Folders were named by the path's sha256 before slugs. indexed is false
// when there is no readable index to judge a folder by.
func (g *Gemini) knownProjects() (known map[string]string, indexed bool) {
	raw, err := os.ReadFile(filepath.Join(g.root, "projects.json"))
	if err != nil {
		return nil, false
	}
	var doc struct {
		Projects map[string]string `json:"projects"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, false
	}
	known = make(map[string]string, 2*len(doc.Projects))
	for path, slug := range doc.Projects {
		hash := sha256.Sum256([]byte(path))
		known[hex.EncodeToString(hash[:])] = path
		known[slug] = path
	}
	return known, true
}

func (g *Gemini) Agent() model.Agent { return model.AgentGemini }

func (g *Gemini) Roots() []string {
	if g.root == "" {
		return nil
	}
	if d := existingDir(filepath.Join(g.root, "tmp")); d != "" {
		return []string{d}
	}
	return nil
}

type geminiMessage struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Model     string `json:"model"`
	Tokens    *struct {
		Input    int64 `json:"input"`
		Output   int64 `json:"output"`
		Cached   int64 `json:"cached"`
		Thoughts int64 `json:"thoughts"`
		Tool     int64 `json:"tool"`
		Total    int64 `json:"total"`
	} `json:"tokens"`
}

type geminiSession struct {
	SessionID string          `json:"sessionId"`
	Kind      string          `json:"kind"`
	Messages  []geminiMessage `json:"messages"`
}

// geminiRecord is one line of a .jsonl session: the header, a message, or a
// $set that can carry the whole message list again. $rewindTo only drops
// messages from the conversation. Their calls were still made, so it is ignored.
type geminiRecord struct {
	geminiMessage
	SessionID string         `json:"sessionId"`
	Kind      string         `json:"kind"`
	Set       *geminiSession `json:"$set"`
}

func (g *Gemini) Scan(ctx context.Context, emit func(model.Turn)) error {
	return emitLogs(ctx, g, emit)
}

func (g *Gemini) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	roots := g.Roots()
	if len(roots) == 0 {
		return nil, nil
	}
	known, indexed := g.knownProjects()
	var paths []string
	var scanErr error
	err := filepath.WalkDir(roots[0], func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			scanErr = errors.Join(scanErr, err)
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, _ := filepath.Rel(roots[0], path)
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if entry.IsDir() {
			if len(parts) >= 2 && parts[1] != "chats" {
				return filepath.SkipDir
			}
			return nil
		}
		// a subagent's file sits in a folder named after its parent session
		ext := filepath.Ext(path)
		if len(parts) >= 3 && (ext == ".json" || ext == ".jsonl") && (len(parts) > 3 || strings.HasPrefix(entry.Name(), "session-")) {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	logs, err := readLogs(ctx, paths, time.Time{}, logParser{
		name: "gemini-v1",
		parse: func(path string, r io.Reader) ([]model.Record, string, error) {
			rel, _ := filepath.Rel(roots[0], path)
			folder, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
			project, registered := known[folder]
			return scanGemini(r, filepath.Ext(path) == ".json", project, registered || !indexed), folder, nil
		},
		// a project can move or disappear without its session files changing
		stamp: func(folder string) string {
			if project, registered := known[folder]; registered || !indexed {
				return "+" + project
			}
			return "-"
		},
	})
	return logs, errors.Join(scanErr, err)
}

func scanGemini(r io.Reader, snapshot bool, project string, trusted bool) []model.Record {
	s, ok := readGeminiSession(r, snapshot)
	// Antigravity writes main-kind chats into the same tree under folders the
	// index doesn't list. Sessions from before kind existed are Gemini CLI's own
	if !ok || (s.Kind != "" && !trusted) {
		return nil
	}
	turns := make([]model.Record, 0, min(len(s.Messages), turnBlock))
	for i, m := range s.Messages {
		if m.Type != "gemini" || m.Tokens == nil || m.Model == "" {
			continue
		}
		// prompt input includes cache reads and output excludes thinking
		tok := m.Tokens
		if tok.Input < 0 || tok.Output < 0 || tok.Cached < 0 || tok.Thoughts < 0 || tok.Tool < 0 ||
			tok.Cached > tok.Input || tok.Input > model.MaxPerCallTokens-tok.Tool || tok.Output > model.MaxPerCallTokens-tok.Thoughts {
			continue
		}
		// Gemini CLI also records tool-use prompts. Only add them when
		// the request total confirms they are separate from prompt input
		prompt := tok.Input
		if tok.Total == prompt+tok.Tool+tok.Output+tok.Thoughts {
			prompt += tok.Tool
		}
		usage := model.Usage{
			Input:         prompt - tok.Cached,
			Output:        tok.Output + tok.Thoughts,
			CacheRead:     tok.Cached,
			Reasoning:     tok.Thoughts,
			ContextTokens: prompt,
		}
		usage, ok := usage.Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		key := ""
		if s.SessionID != "" {
			// resuming a .json session copies it into a .jsonl beside it
			key = "gemini|" + s.SessionID + "|" + cmp.Or(m.ID, strconv.Itoa(i))
		}
		turns = model.AppendRecord(turns, model.Turn{
			Key:       key,
			SessionID: s.SessionID,
			Agent:     model.AgentGemini,
			Timestamp: parseTime(m.Timestamp),
			Model:     m.Model,
			Provider:  "google",
			Project:   project,
			Usage:     usage,
			Subagent:  s.Kind == "subagent",
		})
	}
	return turns
}

func readGeminiSession(f io.Reader, snapshot bool) (geminiSession, bool) {
	var s geminiSession
	if snapshot {
		return s, jsonv2.UnmarshalRead(f, &s, recordOptions) == nil
	}
	// a message is appended again each time it changes, so its last copy wins
	at := map[string]int{}
	add := func(m geminiMessage) {
		if m.Tokens == nil {
			return
		}
		if i, seen := at[m.ID]; seen && m.ID != "" {
			s.Messages[i] = m
			return
		}
		at[m.ID] = len(s.Messages)
		s.Messages = append(s.Messages, m)
	}
	var r geminiRecord
	for line := range jsonLines(f) {
		if s.SessionID != "" && !geminiMayHaveTokens(line) {
			continue
		}
		r = geminiRecord{}
		if gojson.Unmarshal(line, &r) != nil {
			continue
		}
		if r.SessionID != "" && s.SessionID == "" {
			s.SessionID, s.Kind = r.SessionID, r.Kind
		}
		add(r.geminiMessage)
		if r.Set != nil {
			for _, m := range r.Set.Messages {
				add(m)
			}
		}
	}
	return s, true
}

// a $set can also carry tokens. Leave escaped field names to the decoder
func geminiMayHaveTokens(line []byte) bool {
	for {
		i := bytes.IndexByte(line, ':')
		if i < 0 {
			return false
		}
		key := bytes.TrimRight(line[:i], " \t\r\n")
		if n := len(key); n >= 8 && key[n-1] == '"' {
			name := key[bytes.LastIndexByte(key[:n-1], '"')+1 : n-1]
			if bytes.EqualFold(name, []byte("tokens")) || bytes.IndexByte(name, '\\') >= 0 {
				return true
			}
		}
		line = line[i+1:]
	}
}
