package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type Antigravity struct {
	roots      []string
	streamRoot string
}

const (
	antigravityDatabaseVersion  = 1
	antigravityMaxMetadataBytes = 64 << 20
	antigravityMaxProtoFields   = 8_192
	antigravityMaxModelBytes    = 256
	antigravityMaxIDBytes       = 1_024
)

func NewAntigravity() *Antigravity {
	if configured := os.Getenv("DAGDA_ANTIGRAVITY_DIR"); configured != "" {
		return &Antigravity{streamRoot: existingDir(configured)}
	}
	home := homeDir()
	if home == "" {
		return &Antigravity{}
	}

	var roots []string
	candidates := []string{
		filepath.Join(home, ".gemini", "antigravity"),
		filepath.Join(home, ".gemini", "antigravity-cli"),
		filepath.Join(home, ".gemini", "antigravity-ide"),
		filepath.Join(home, ".gemini", "antigravity-backup"),
		filepath.Join(home, ".config", "antigravity"),
	}
	for _, root := range candidates {
		if conversations := existingDir(filepath.Join(root, "conversations")); conversations != "" {
			roots = append(roots, conversations)
		} else if direct := existingDir(root); direct != "" {
			roots = append(roots, direct)
		}
	}
	// a T3 profile home also holds auth tokens and caches, so only its
	// conversations dir is a root
	for _, profile := range t3AntigravityProfiles(home) {
		if conversations := existingDir(filepath.Join(profile, "conversations")); conversations != "" {
			roots = append(roots, conversations)
		}
	}
	return &Antigravity{roots: roots}
}

func t3AntigravityProfiles(home string) []string {
	base := t3Base(home)
	profiles, err := os.ReadDir(filepath.Join(base, "userdata", "providers", "antigravity"))
	if err != nil {
		return nil
	}
	var roots []string
	for _, profile := range profiles {
		if profile.IsDir() {
			roots = append(roots, filepath.Join(base, "userdata", "providers", "antigravity", profile.Name(), "antigravity-acp"))
		}
	}
	return roots
}

func (a *Antigravity) Agent() model.Agent { return model.AgentAntigravity }

func (a *Antigravity) Roots() []string {
	if a.streamRoot != "" {
		return []string{a.streamRoot}
	}
	return append([]string(nil), a.roots...)
}

func (a *Antigravity) Scan(ctx context.Context, emit func(model.Turn)) error {
	if a.streamRoot != "" {
		return scanAntigravityStreams(ctx, a.streamRoot, emit)
	}
	var candidates []antigravityCandidate
	var scanErr error
	paths, err := antigravityDBPaths(ctx, a.roots)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		scanErr = errors.Join(scanErr, err)
	}
	for _, path := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		found, skipped, err := scanAntigravityDB(ctx, path)
		candidates = append(candidates, found...)
		if skipped > 0 {
			scanErr = errors.Join(scanErr, fmt.Errorf("%s: skipped %d Antigravity metadata blob(s) larger than %d MiB", path, skipped, antigravityMaxMetadataBytes>>20))
		}
		if err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("%s: %w", path, err))
		}
	}
	for _, turn := range mergeAntigravityCandidates(candidates) {
		emit(turn)
	}
	return scanErr
}

func antigravityDBPaths(ctx context.Context, roots []string) ([]string, error) {
	seen := make(map[string]bool)
	var paths []string
	var walkErr error
	for _, root := range roots {
		walkRoot := root
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			walkRoot = resolved
		}
		err := filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				return nil
			}
			if entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 || filepath.Ext(entry.Name()) != ".db" {
				return nil
			}
			path = filepath.Clean(path)
			if !seen[path] {
				seen[path] = true
				paths = append(paths, path)
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, err
			}
			walkErr = errors.Join(walkErr, fmt.Errorf("%s: %w", root, err))
		}
	}
	sort.Strings(paths)
	return paths, walkErr
}

type antigravityTable struct {
	name   string
	column string
}

var (
	antigravityGenerationTable = antigravityTable{name: "gen_metadata", column: "data"}
	antigravityStepTable       = antigravityTable{name: "steps", column: "metadata"}
)

func scanAntigravityDB(ctx context.Context, path string) ([]antigravityCandidate, int64, error) {
	db, err := openSQLite(path, untrustedSQLite...)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()

	valid, err := antigravityExpectedTable(ctx, db, antigravityGenerationTable, "idx", "data")
	if err != nil || !valid {
		return nil, 0, err
	}
	var version int64
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, 0, err
	}
	if version != antigravityDatabaseVersion {
		return nil, 0, fmt.Errorf("unsupported Antigravity conversation database version %d", version)
	}

	sessionID := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	sourceID := antigravitySourceID(path)
	generationEvents, skipped, err := scanAntigravityGenerations(ctx, db, sessionID, sourceID)
	if err != nil {
		return antigravityCandidates(generationEvents), skipped, err
	}
	stepTimestamps, stepSkipped, err := scanAntigravityStepTimestamps(ctx, db)
	skipped += stepSkipped
	if err != nil {
		return antigravityCandidates(generationEvents), skipped, err
	}
	dateAntigravityGenerationEvents(generationEvents, stepTimestamps)
	return antigravityCandidates(generationEvents), skipped, nil
}

func antigravitySourceID(path string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(path)))
	return fmt.Sprintf("%x", sum)
}

// only read ordinary SQLite tables so a log cannot substitute a view or virtual table
func antigravityExpectedTable(ctx context.Context, db *sql.DB, table antigravityTable, required ...string) (bool, error) {
	var exists int
	err := db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1", table.name).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	columns, err := sqliteColumns(ctx, db, table.name)
	if err != nil {
		return false, err
	}
	for _, name := range required {
		if !columns[name] {
			return false, fmt.Errorf("unrecognised Antigravity %s table layout", table.name)
		}
	}
	return true, nil
}

func scanAntigravityGenerations(ctx context.Context, db *sql.DB, sessionID, sourceID string) ([]antigravityUsageEvent, int64, error) {
	var events []antigravityUsageEvent
	skipped, err := scanAntigravityMetadataRows(ctx, db, antigravityGenerationTable, func(idx int64, data []byte) {
		explicitModel, explicitModelID, timestamp, executionID, usages, ok := parseAntigravityGeneration(data)
		if !ok {
			return
		}
		for ordinal, usage := range usages {
			events = append(events, antigravityUsageEvent{
				sessionID: sessionID, sourceID: sourceID, timestamp: timestamp, executionID: executionID, model: explicitModel, contextModelID: explicitModelID,
				sourceTable: antigravityGenerationTable.name, sourceIndex: idx, usageOrdinal: ordinal, usage: usage,
			})
		}
	})
	return events, skipped, err
}

type antigravityStepTimeMetadata struct {
	timestamp   time.Time
	responseID  string
	executionID string
}

type antigravityStepTimestamps struct {
	byResponse          map[string]time.Time
	ambiguousResponses  map[string]bool
	byExecution         map[string]time.Time
	ambiguousExecutions map[string]bool
}

func scanAntigravityStepTimestamps(ctx context.Context, db *sql.DB) (antigravityStepTimestamps, int64, error) {
	var timestamps antigravityStepTimestamps
	valid, err := antigravityExpectedTable(ctx, db, antigravityStepTable, "idx", "metadata")
	if err != nil || !valid {
		return timestamps, 0, err
	}

	skipped, err := scanAntigravityMetadataRows(ctx, db, antigravityStepTable, func(_ int64, data []byte) {
		timestamp, ok := parseAntigravityStepTimestamp(data)
		if !ok {
			return
		}
		timestamps.observe(timestamp)
	})
	return timestamps, skipped, err
}

func (t *antigravityStepTimestamps) observe(step antigravityStepTimeMetadata) {
	if t.byResponse == nil {
		t.byResponse = make(map[string]time.Time)
		t.ambiguousResponses = make(map[string]bool)
		t.byExecution = make(map[string]time.Time)
		t.ambiguousExecutions = make(map[string]bool)
	}
	if step.responseID != "" && !t.ambiguousResponses[step.responseID] {
		if existing, found := t.byResponse[step.responseID]; found && !existing.Equal(step.timestamp) {
			delete(t.byResponse, step.responseID)
			t.ambiguousResponses[step.responseID] = true
		} else {
			t.byResponse[step.responseID] = step.timestamp
		}
	}
	if step.executionID != "" && !t.ambiguousExecutions[step.executionID] {
		if existing, found := t.byExecution[step.executionID]; found && !existing.Equal(step.timestamp) {
			delete(t.byExecution, step.executionID)
			t.ambiguousExecutions[step.executionID] = true
		} else {
			t.byExecution[step.executionID] = step.timestamp
		}
	}
}

func dateAntigravityGenerationEvents(events []antigravityUsageEvent, timestamps antigravityStepTimestamps) {
	for index := range events {
		event := &events[index]
		if !event.timestamp.IsZero() {
			continue
		}
		if event.usage.responseID != "" && !timestamps.ambiguousResponses[event.usage.responseID] {
			if timestamp, found := timestamps.byResponse[event.usage.responseID]; found {
				event.timestamp = timestamp
			}
		}
		if event.timestamp.IsZero() && event.executionID != "" && !timestamps.ambiguousExecutions[event.executionID] {
			if timestamp, found := timestamps.byExecution[event.executionID]; found {
				event.timestamp = timestamp
			}
		}
	}
}

func scanAntigravityMetadataRows(ctx context.Context, db *sql.DB, table antigravityTable, handle func(int64, []byte)) (int64, error) {
	query := "SELECT idx, " + table.column + " FROM " + table.name + " WHERE typeof(" + table.column + ") = 'blob' AND length(" + table.column + ") BETWEEN 1 AND ? ORDER BY idx"
	rows, err := db.QueryContext(ctx, query, antigravityMaxMetadataBytes)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var idx int64
		var data []byte
		if err := rows.Scan(&idx, &data); err != nil {
			return 0, err
		}
		handle(idx, data)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var skipped int64
	countQuery := "SELECT count(*) FROM " + table.name + " WHERE typeof(" + table.column + ") = 'blob' AND length(" + table.column + ") > ?"
	if err := db.QueryRowContext(ctx, countQuery, antigravityMaxMetadataBytes).Scan(&skipped); err != nil {
		return 0, err
	}
	return skipped, nil
}

type antigravityUsage struct {
	usage      model.Usage
	modelID    uint64
	responseID string
}

type antigravityUsageEvent struct {
	sessionID      string
	sourceID       string
	timestamp      time.Time
	executionID    string
	model          antigravityModel
	contextModelID uint64
	sourceTable    string
	sourceIndex    int64
	usageOrdinal   int
	usage          antigravityUsage
}

type antigravityCandidate struct {
	turn      model.Turn
	modelRank uint8
}

func antigravityCandidates(events []antigravityUsageEvent) []antigravityCandidate {
	var candidates []antigravityCandidate
	for _, event := range events {
		modelName := antigravityEventModel(event)
		if modelName.id == "" {
			continue
		}
		key := identityKey("antigravity-row", event.sourceID, event.sourceTable, strconv.FormatInt(event.sourceIndex, 10), strconv.Itoa(event.usageOrdinal))
		if event.usage.responseID != "" {
			key = identityKey("antigravity-response", event.usage.responseID)
		}
		candidates = append(candidates, antigravityCandidate{
			turn: model.Turn{
				Key: key, SessionID: event.sessionID, Agent: model.AgentAntigravity,
				Timestamp: event.timestamp, Model: modelName.id, Provider: modelName.provider, Usage: event.usage.usage,
			},
			modelRank: modelName.rank,
		})
	}
	return candidates
}

func antigravityEventModel(event antigravityUsageEvent) antigravityModel {
	if event.model.id != "" && (event.usage.modelID == 0 || event.contextModelID == 0 || event.usage.modelID == event.contextModelID) {
		return event.model
	}
	if event.usage.modelID != 0 {
		return antigravityNumericModel(event.usage.modelID)
	}
	if event.contextModelID != 0 {
		return antigravityNumericModel(event.contextModelID)
	}
	return antigravityModel{}
}

func mergeAntigravityCandidates(candidates []antigravityCandidate) []model.Turn {
	byKey := make(map[string]*antigravityCandidate, len(candidates))
	var merged []*antigravityCandidate
	for _, candidate := range candidates {
		target := byKey[candidate.turn.Key]
		if target == nil {
			byKey[candidate.turn.Key] = &candidate
			merged = append(merged, &candidate)
			continue
		}
		mergeAntigravityTurn(target, candidate)
	}

	turns := make([]model.Turn, 0, len(merged))
	for _, candidate := range merged {
		if !candidate.turn.Timestamp.IsZero() {
			turns = append(turns, candidate.turn)
		}
	}
	return turns
}

func mergeAntigravityTurn(target *antigravityCandidate, candidate antigravityCandidate) {
	if moreCompleteUsage(candidate.turn.Usage, target.turn.Usage) {
		target.turn.Usage = candidate.turn.Usage
	}
	if candidate.modelRank > target.modelRank {
		target.turn.Model = candidate.turn.Model
		target.turn.Provider = candidate.turn.Provider
		target.modelRank = candidate.modelRank
	}
	if !candidate.turn.Timestamp.IsZero() && (target.turn.Timestamp.IsZero() || candidate.turn.Timestamp.Before(target.turn.Timestamp)) {
		target.turn.Timestamp = candidate.turn.Timestamp
	}
}
