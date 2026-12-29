package ingest

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// firstAgentLogs is before any supported agent existed. A log dated earlier was
// given that date by a copy or an archive, so it says nothing.
var firstAgentLogs = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// logsSince leaves out logs last written before since, as nothing in them can
// be newer. A log stays if another in its group does, because calls copied
// from one to the other are only spotted when both are read. Keep
// the file info for the cache check and the scan order
func logsSince(ctx context.Context, paths []string, since time.Time, group func(string) string, cache *logCache) ([]string, []fs.FileInfo) {
	infos := make([]fs.FileInfo, len(paths))
	if since.IsZero() {
		return paths, infos
	}
	eachFile(ctx, len(paths), func(i int) {
		infos[i], _ = os.Stat(paths[i])
	})
	live := make(map[string]bool)
	for i, info := range infos {
		if info == nil || !info.ModTime().Before(since) || !info.ModTime().After(firstAgentLogs) {
			live[group(paths[i])] = true
		}
	}
	kept := paths[:0]
	stats := infos[:0]
	for i, path := range paths {
		if live[group(path)] {
			kept = append(kept, path)
			stats = append(stats, infos[i])
		} else if cache != nil {
			cache.keep(path)
		}
	}
	return kept, stats
}

// claudeSession names the main transcript a log belongs to. Subagents and side
// questions are kept in a folder named after it.
func claudeSession(path string) string {
	path = filepath.ToSlash(path)
	if main, _, ok := strings.Cut(path, "/subagents/"); ok {
		return main
	}
	return strings.TrimSuffix(path, ".jsonl")
}

// codexThread names the thread a rollout belongs to. A fork needs no more than
// that, since its reader opens the parent itself to find what was copied.
func codexThread(path string) string {
	name, _, _ := codexRolloutName(filepath.Base(path))
	return name[min(codexStampLen, len(name)):]
}

// needsOlderLogs reports a call that may be another agent's, in a session that
// wasn't found. It could be in a log that was left out.
func needsOlderLogs(turns []*model.Record, since time.Time) bool {
	return anyTurn(turns, func(t *model.Record) bool {
		return t.ExcludedReason == "" && !t.Timestamp.Before(since) &&
			(t.RuntimeSessionID != "" || strings.HasPrefix(t.Key, ompCopyPrefix))
	})
}
