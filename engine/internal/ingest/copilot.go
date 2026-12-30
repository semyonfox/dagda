package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// ADR-0002
type Copilot struct {
	root        string
	extra       []string
	vscodeRoots []string
	otelPath    string
}

func NewCopilot() *Copilot { return new(discovery).copilot() }

func (d *discovery) copilot() *Copilot {
	c := &Copilot{
		root:        envDir("COPILOT_HOME", ".copilot"),
		vscodeRoots: d.vscodeUserDirs(false),
		otelPath:    copilotOTelExporterPath(),
	}
	if os.Getenv("COPILOT_HOME") == "" {
		for _, dir := range d.t3Homes(homeDir(), "githubCopilot") {
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() || slices.ContainsFunc(append([]string{c.root}, c.extra...), func(kept string) bool {
				other, err := os.Stat(kept)
				return err == nil && os.SameFile(info, other)
			}) {
				continue
			}
			c.extra = append(c.extra, dir)
		}
	}
	return c
}

func newCopilotAt(root string) *Copilot { return &Copilot{root: root} }

func newCopilotWithVSCode(root string, vscodeRoots []string) *Copilot {
	return &Copilot{root: root, vscodeRoots: vscodeRoots}
}

func (c *Copilot) Agent() model.Agent { return model.AgentCopilot }

func (c *Copilot) Roots() []string {
	seen := make(map[string]bool)
	var roots []string
	add := func(root string) {
		root = filepath.Clean(root)
		if root != "." && !seen[root] {
			seen[root] = true
			roots = append(roots, root)
		}
	}
	for _, dir := range c.cliRoots() {
		if fileExists(filepath.Join(dir, "session-store.db")) || existingDir(filepath.Join(dir, "session-state")) != "" {
			add(dir)
		}
	}
	for _, root := range c.vscodeRoots {
		if existingDir(filepath.Join(root, "workspaceStorage")) != "" ||
			existingDir(filepath.Join(root, "globalStorage", "emptyWindowChatSessions")) != "" ||
			existingDir(filepath.Join(root, "globalStorage", "transferredChatSessions")) != "" {
			add(root)
		}
	}
	if c.otelPath != "" && fileExists(c.otelPath) {
		add(c.otelPath)
	}
	return roots
}

func (c *Copilot) cliRoots() []string {
	roots := oneRoot(c.root)
	for _, dir := range c.extra {
		if len(roots) == 0 || roots[len(roots)-1] != dir {
			roots = append(roots, dir)
		}
	}
	return roots
}

type copilotLedger struct {
	turns        []model.Turn
	exact        map[string]bool
	settled      map[string]bool // requests already taken out of a shutdown total
	invalid      map[string]copilotInvalidPair
	invalidOrder []string
}

type copilotInvalidPair struct {
	session string
	model   string
	reason  string
}

func (c *Copilot) Scan(ctx context.Context, emit func(model.Turn)) error {
	var scanErr error
	nativeSessions := make(map[string]bool)
	emitNative := func(turn model.Turn) {
		nativeSessions[turn.SessionID] = true
		emit(turn)
	}
	for _, root := range c.cliRoots() {
		ledger, ledgerErr := scanCopilotSessionStore(ctx, filepath.Join(root, "session-store.db"))
		shutdown, shutdownErr := scanCopilotJournals(ctx, filepath.Join(root, "session-state"), &ledger)
		turns, reconcileErr := reconcileCopilotUsage(ledger, shutdown)
		for _, turn := range turns {
			emitNative(turn)
		}
		if ledgerErr != nil {
			scanErr = errors.Join(scanErr, ledgerErr)
		}
		if shutdownErr != nil {
			scanErr = errors.Join(scanErr, shutdownErr)
		}
		if reconcileErr != nil {
			scanErr = errors.Join(scanErr, reconcileErr)
		}
	}
	if len(c.vscodeRoots) > 0 {
		_, err := scanCopilotVSCode(ctx, c.vscodeRoots, emitNative)
		if err != nil {
			scanErr = errors.Join(scanErr, err)
		}
	}
	if c.otelPath != "" {
		exported, err := scanCopilotOTel(ctx, c.otelPath)
		if err != nil {
			scanErr = errors.Join(scanErr, err)
		}
		for _, turn := range exported {
			if !nativeSessions[turn.SessionID] {
				emit(turn)
			}
		}
	}
	return scanErr
}

// normalizeCopilotUsage turns Copilot's cache-inclusive input count into
// disjoint buckets. The native records call reasoning a subset of output.
func normalizeCopilotUsage(grossInput, output, cacheRead, cacheWrite, reasoning int64) (model.Usage, bool, bool) {
	for _, value := range []*int64{&grossInput, &output, &cacheRead, &cacheWrite, &reasoning} {
		if *value < 0 {
			*value = 0
		}
	}
	if cacheRead > grossInput || cacheWrite > grossInput-cacheRead || reasoning > output {
		return model.Usage{}, false, false
	}
	usage, ok := (model.Usage{
		Input:         grossInput - cacheRead - cacheWrite,
		Output:        output,
		CacheRead:     cacheRead,
		CacheWrite:    cacheWrite,
		Reasoning:     reasoning,
		ContextTokens: grossInput,
	}).Sanitize()
	if !ok {
		return model.Usage{}, false, false
	}
	// compaction can omit cache-write counts. keep the observed total and report the incomplete split
	return usage, cacheWrite == 0 && grossInput > cacheRead, true
}

func parseCopilotStoreTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if timestamp := parseTime(raw); !timestamp.IsZero() {
		return timestamp
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02T15:04:05.999999999",
	} {
		if timestamp, err := time.ParseInLocation(layout, raw, time.UTC); err == nil {
			return timestamp
		}
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}
	}
	return copilotEpoch(value)
}

func copilotEpoch(value int64) time.Time {
	if value <= 0 {
		return time.Time{}
	}
	var seconds, nanos int64
	switch {
	case value >= 1_000_000_000_000_000_000:
		seconds, nanos = value/1_000_000_000, value%1_000_000_000
	case value >= 1_000_000_000_000_000:
		seconds, nanos = value/1_000_000, (value%1_000_000)*1_000
	case value >= 1_000_000_000_000:
		seconds, nanos = value/1_000, (value%1_000)*1_000_000
	default:
		seconds = value
	}
	if seconds > 253_402_300_799 {
		return time.Time{}
	}
	return time.Unix(seconds, nanos).UTC()
}
