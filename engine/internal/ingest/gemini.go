package ingest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Gemini struct {
	root string
}

func NewGemini() *Gemini {
	return &Gemini{root: envDir("GEMINI_CONFIG_DIR", ".gemini")}
}

func (g *Gemini) knownSlugs() map[string]struct{} {
	slugs := map[string]struct{}{}
	if g.root == "" {
		return slugs
	}
	raw, err := os.ReadFile(filepath.Join(g.root, "projects.json"))
	if err != nil {
		return slugs
	}
	var doc struct {
		Projects map[string]string `json:"projects"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return slugs
	}
	for _, slug := range doc.Projects {
		slugs[slug] = struct{}{}
	}
	return slugs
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

type geminiSession struct {
	SessionID   string `json:"sessionId"`
	ProjectHash string `json:"projectHash"`
	// Antigravity can write main-kind chats too, so require a known Gemini project hash
	Kind     string `json:"kind"`
	Messages []struct {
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
	} `json:"messages"`
}

func (g *Gemini) Scan(ctx context.Context, emit func(model.Turn)) error {
	roots := g.Roots()
	if len(roots) == 0 {
		return nil
	}
	projects, err := os.ReadDir(roots[0])
	if err != nil {
		return err
	}
	known := g.knownSlugs()
	var paths []string
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		// Hashes projects.json doesn't know are Antigravity's, not Gemini
		// CLI's — see knownSlugs.
		if _, ok := known[p.Name()]; !ok {
			continue
		}
		paths = append(paths, globJSONL(filepath.Join(roots[0], p.Name(), "chats", "session-*.json"))...)
	}
	return mapFiles(ctx, paths, g.scanFile, emit)
}

func (g *Gemini) scanFile(path string) []model.Turn {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s geminiSession
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	if s.Kind != "main" {
		return nil
	}
	var turns []model.Turn
	for i, m := range s.Messages {
		if m.Type != "gemini" || m.Tokens == nil || m.Model == "" {
			continue
		}
		// Prompt input includes cache reads. Thinking is separate and billed as output. A negative cache or thought count is rejected.
		tok := m.Tokens
		if tok.Input < 0 || tok.Output < 0 || tok.Cached < 0 || tok.Thoughts < 0 || tok.Cached > tok.Input ||
			tok.Input > model.MaxPerCallTokens || tok.Output > model.MaxPerCallTokens-tok.Thoughts {
			continue
		}
		usage := model.Usage{
			Input:         tok.Input - tok.Cached,
			Output:        tok.Output + tok.Thoughts,
			CacheRead:     tok.Cached,
			Reasoning:     tok.Thoughts,
			ContextTokens: tok.Input,
		}
		usage, ok := usage.Sanitize()
		if !ok || usage.IsZero() {
			continue
		}
		key := ""
		if s.SessionID != "" {
			key = "gemini|" + s.SessionID + "|" + strconv.Itoa(i)
		}
		turns = append(turns, model.Turn{
			Key:       key,
			SessionID: s.SessionID,
			Agent:     model.AgentGemini,
			Timestamp: parseTime(m.Timestamp),
			Model:     m.Model,
			Provider:  "google",
			Usage:     usage,
		})
	}
	return turns
}
