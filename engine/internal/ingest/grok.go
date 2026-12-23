package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Grok struct {
	root string
}

func NewGrok() *Grok {
	return &Grok{root: envDir("GROK_HOME", ".grok")}
}

func newGrokAt(root string) *Grok { return &Grok{root: root} }

func (g *Grok) Agent() model.Agent { return model.AgentGrok }

func (g *Grok) Roots() []string {
	if g.root == "" {
		return nil
	}
	if sessions := existingDir(filepath.Join(g.root, "sessions")); sessions != "" {
		return []string{sessions}
	}
	if root := existingDir(g.root); root != "" {
		return []string{root}
	}
	return nil
}

type grokUsageFile struct {
	SessionID string          `json:"sessionId"`
	UpdatedAt string          `json:"updatedAt"`
	Turns     []grokTurnUsage `json:"turns"`
}

type grokUsageSummary struct {
	InputTokens         int64                       `json:"inputTokens"`
	OutputTokens        int64                       `json:"outputTokens"`
	CachedReadTokens    int64                       `json:"cachedReadTokens"`
	CacheCreationTokens int64                       `json:"cacheCreationTokens"`
	ReasoningTokens     int64                       `json:"reasoningTokens"`
	TotalTokens         int64                       `json:"totalTokens"`
	ModelCalls          int64                       `json:"modelCalls"`
	UsageIsIncomplete   bool                        `json:"usageIsIncomplete"`
	PrimaryModelID      string                      `json:"primaryModelId"`
	ModelUsage          map[string]grokUsageSummary `json:"modelUsage"`
}

type grokTurnUsage struct {
	TurnNumber int64  `json:"turnNumber"`
	EndedAt    string `json:"endedAt"`
	grokUsageSummary
}

// grokSessionSummary deliberately excludes titles, generated summaries and
// every conversation-derived field from summary.json.
type grokSessionSummary struct {
	Info struct {
		ID  string `json:"id"`
		CWD string `json:"cwd"`
	} `json:"info"`
	Created            string `json:"created_at"`
	Updated            string `json:"updated_at"`
	Last               string `json:"last_active_at"`
	SessionKind        string `json:"session_kind"`
	ParentSessionID    string `json:"parent_session_id"`
	ForkedAt           string `json:"forked_at"`
	InheritedPrefixLen *int64 `json:"inherited_prefix_len"`
}

type grokLedger struct {
	sessionID string
	project   string
	kind      string
	parentID  string
	path      string
	modified  time.Time
	usage     grokUsageFile
	summary   grokSessionSummary
}

func (g *Grok) Scan(ctx context.Context, emit func(model.Turn)) error {
	roots := g.Roots()
	if len(roots) == 0 {
		return nil
	}

	paths, err := grokUsagePaths(ctx, roots[0])
	if err != nil {
		return err
	}
	var scanErr error
	ledgers := make([]grokLedger, 0, len(paths))
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		ledger, ok, readErr := readGrokLedger(path)
		if readErr != nil {
			scanErr = errors.Join(scanErr, readErr)
		}
		if !ok {
			continue
		}
		ledgers = append(ledgers, ledger)
	}

	bySession := grokSessionIndexes(ledgers)
	suppressedChildren := grokSuppressedChildren(ledgers, bySession)
	omittedParents := grokOmittedParentSessions(ledgers, bySession, suppressedChildren)
	incomplete := grokIncompleteTurnCount(ledgers, bySession)
	for i, ledger := range ledgers {
		// Atomic rewrites and interrupted restores can leave several copies of
		// one session ledger on disk. The newest durable copy is canonical.
		if bySession[ledger.sessionID] != i {
			continue
		}
		if omittedParents[ledger.sessionID] || suppressedChildren[ledger.sessionID] {
			continue
		}
		child := isGrokChildKind(ledger.kind)
		for _, row := range ledger.usage.Turns {
			if err := ctx.Err(); err != nil {
				return err
			}
			origin := grokTurnOrigin(ledger, row, ledgers, bySession, make(map[string]bool))
			owner := ledger
			if ownerIndex, ok := bySession[origin]; ok {
				owner = ledgers[ownerIndex]
			}
			for _, turn := range grokTurns(owner, row, child, origin) {
				emit(turn)
			}
		}
	}

	legacyErr := scanGrokLegacyFallbacks(ctx, roots[0], paths, emit)
	scanErr = errors.Join(scanErr, legacyErr)
	if incomplete > 0 && len(omittedParents) > 0 {
		scanErr = errors.Join(scanErr, fmt.Errorf("grok: %d persisted turn(s) report incomplete usage; omitted %d parent ledger(s) whose aggregates may overlap retained child usage", incomplete, len(omittedParents)))
	} else if incomplete > 0 {
		scanErr = errors.Join(scanErr, fmt.Errorf("grok: %d persisted turn(s) report incomplete usage", incomplete))
	} else if len(omittedParents) > 0 {
		scanErr = errors.Join(scanErr, fmt.Errorf("grok: omitted %d parent ledger(s) whose aggregates may overlap retained child usage", len(omittedParents)))
	}
	return scanErr
}

func grokUsagePaths(ctx context.Context, root string) ([]string, error) {
	var paths []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return nil
		}
		if d.IsDir() || d.Name() != "usage.json" || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err == nil && info.Mode().IsRegular() {
			paths = append(paths, path)
		}
		return nil
	})
	sort.Strings(paths)
	return paths, err
}

func readGrokLedger(path string) (grokLedger, bool, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return grokLedger{}, false, nil
	}
	usage, ok := decodeGrokJSON[grokUsageFile](path)
	if !ok {
		return grokLedger{}, false, fmt.Errorf("%s: decode authoritative usage.json", path)
	}
	if usage.SessionID == "" {
		return grokLedger{}, false, fmt.Errorf("%s: authoritative usage.json lacks sessionId", path)
	}
	summary, _ := decodeGrokJSON[grokSessionSummary](filepath.Join(filepath.Dir(path), "summary.json"))
	if summary.Info.ID != "" && summary.Info.ID != usage.SessionID {
		return grokLedger{}, false, fmt.Errorf("%s: usage.json sessionId %q does not match summary id %q", path, usage.SessionID, summary.Info.ID)
	}
	return grokLedger{
		sessionID: usage.SessionID,
		project:   summary.Info.CWD,
		kind:      summary.SessionKind,
		parentID:  summary.ParentSessionID,
		path:      path,
		modified:  info.ModTime(),
		usage:     usage,
		summary:   summary,
	}, true, nil
}

type grokJSONDocument interface {
	grokUsageFile | grokSessionSummary
}

func decodeGrokJSON[T grokJSONDocument](path string) (T, bool) {
	var value T
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxLine {
		return value, false
	}
	f, err := os.Open(path)
	if err != nil {
		return value, false
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, maxLine))
	if err := dec.Decode(&value); err != nil {
		return value, false
	}
	// Reject a second JSON value. Atomic rewrites should leave exactly one.
	if dec.Decode(&struct{}{}) != io.EOF {
		return value, false
	}
	return value, true
}

func grokIncompleteTurnCount(ledgers []grokLedger, indexes map[string]int) int {
	count := 0
	for _, index := range indexes {
		for _, row := range ledgers[index].usage.Turns {
			if grokUsageIncomplete(row) {
				count++
			}
		}
	}
	return count
}

func grokLedgerHasUsableTurns(ledger grokLedger) bool {
	for _, row := range ledger.usage.Turns {
		if len(grokTurns(ledger, row, false, ledger.sessionID)) > 0 {
			return true
		}
	}
	return false
}
