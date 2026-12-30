package ingest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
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

	var candidates, roots []string
	if base := homeSubdir(".gemini"); base != "" {
		for _, name := range []string{"antigravity", "antigravity-cli", "antigravity-ide", "antigravity-backup"} {
			candidates = append(candidates, filepath.Join(base, name))
		}
	}
	candidates = append(candidates, filepath.Join(home, ".config", "antigravity"))
	for _, root := range candidates {
		if existingDir(root) != "" {
			roots = append(roots, cmp.Or(existingDir(filepath.Join(root, "conversations")), root))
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
	names := make(antigravityNames)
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
		found, skipped, err := scanAntigravityDB(ctx, path, names)
		if candidates == nil {
			candidates = found
		} else {
			candidates = append(candidates, found...)
		}
		if skipped > 0 {
			scanErr = errors.Join(scanErr, fmt.Errorf("%s: skipped %d Antigravity metadata blob(s) larger than %d MiB", path, skipped, antigravityMaxMetadataBytes>>20))
		}
		if err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("%s: %w", path, err))
		}
	}
	for _, turn := range mergeAntigravityCandidates(candidates, names) {
		emit(turn)
	}
	return scanErr
}

func antigravityDBPaths(ctx context.Context, roots []string) ([]string, error) {
	paths, walkErr := logPaths(ctx, roots, func(name string) bool { return filepath.Ext(name) == ".db" })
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

func scanAntigravityDB(ctx context.Context, path string, names antigravityNames) ([]antigravityCandidate, int64, error) {
	db, err := openSQLite(path, untrustedSQLite...)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()

	generations, genErr := antigravityExpectedTable(ctx, db, antigravityGenerationTable, "idx", "data")
	steps, stepErr := antigravityExpectedTable(ctx, db, antigravityStepTable, "idx", "metadata")
	scanErr := errors.Join(genErr, stepErr)
	if !generations && !steps {
		return nil, 0, scanErr
	}
	var version int64
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, 0, err
	}
	var warning error
	if version != antigravityDatabaseVersion {
		warning = fmt.Errorf("unverified Antigravity database version %d, using known metadata fields", version)
	}
	conversation := antigravityConversation{
		sessionID: strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
		sourceID:  antigravitySourceID(path),
		names:     names,
	}
	var skipped int64
	if generations {
		n, err := scanAntigravityMetadataRows(ctx, db, antigravityGenerationTable, conversation.generation)
		skipped += n
		scanErr = errors.Join(scanErr, err)
	}
	if steps {
		conversation.indexGenerations()
		n, err := scanAntigravityMetadataRows(ctx, db, antigravityStepTable, conversation.step)
		skipped += n
		scanErr = errors.Join(scanErr, err)
		dateAntigravityGenerationEvents(conversation.events, conversation.timestamps)
	}
	return antigravityCandidates(conversation.events), skipped, errors.Join(scanErr, warning)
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

type antigravityConversation struct {
	sessionID, sourceID string
	names               antigravityNames
	events              []antigravityUsageEvent
	generations         int
	next                int
	responses           map[string]int
	keyless             map[model.Usage][]int
	needsDates          bool
	timestamps          antigravityStepTimestamps
}

func (c *antigravityConversation) generation(idx int64, data []byte) {
	m, ok := parseAntigravityGeneration(data)
	if !ok {
		return
	}
	// keep the generation model even if only the corresponding step has usage
	c.add(idx, antigravityGenerationTable.name, m)
}

func (c *antigravityConversation) indexGenerations() {
	c.generations = len(c.events)
	c.responses = make(map[string]int, c.generations)
	for i := range c.events {
		event := &c.events[i]
		if event.usage.usage.IsZero() {
			continue
		}
		c.needsDates = c.needsDates || event.timestamp.IsZero()
		if event.usage.responseID != "" {
			c.responses[event.usage.responseID] = i
		} else if event.usage.messageID == "" && event.usage.providerID == "" {
			if c.keyless == nil {
				c.keyless = make(map[model.Usage][]int)
			}
			u := event.usage.usage
			c.keyless[u] = append(c.keyless[u], i)
		}
	}
}

func (c *antigravityConversation) step(idx int64, data []byte) {
	m, ok := parseAntigravityStep(data)
	if !ok {
		return
	}
	if c.needsDates && !m.timestamp.IsZero() {
		c.timestamps.observe(antigravityStepTimeMetadata{m.timestamp, m.primary.responseID, m.executionID})
	}
	// both tables are read in idx order, but their indices need not be contiguous
	for c.next < c.generations && c.events[c.next].sourceIndex < idx {
		c.next++
	}
	if c.next < c.generations && m.model.id == "" {
		gen := &c.events[c.next]
		if gen.sourceIndex == idx && (m.modelID == 0 || gen.contextModelID == m.modelID) {
			m.model = gen.model
			m.modelID = gen.contextModelID
		}
	}
	c.add(idx, antigravityStepTable.name, m)
}

func (c *antigravityConversation) add(idx int64, table string, m antigravityMetadata) {
	c.names.observe(m.modelID, m.model)
	for ordinal := 0; ordinal <= len(m.retries); ordinal++ {
		usage := m.primary
		name := m.model
		if ordinal != 0 {
			usage = m.retries[ordinal-1]
			if usage.modelID != 0 && usage.modelID != m.modelID {
				name = antigravityModel{}
			}
		}
		if table == antigravityStepTable.name && (usage.usage.IsZero() || c.mirrored(usage, &m)) {
			continue
		}
		if len(c.events) == cap(c.events) && len(c.events) >= minTurnSpace {
			c.events = growLog(c.events)
		}
		c.events = append(c.events, antigravityUsageEvent{
			sessionID: c.sessionID, sourceID: c.sourceID, timestamp: m.timestamp, executionID: m.executionID,
			model: name, contextModelID: m.modelID, sourceTable: table, sourceIndex: idx, usageOrdinal: ordinal, usage: usage,
		})
	}
}

// match one step to one generation. Equal calls in the same table stay distinct
func (c *antigravityConversation) mirrored(u antigravityUsage, m *antigravityMetadata) bool {
	if u.responseID != "" {
		if i, found := c.responses[u.responseID]; found {
			e := &c.events[i]
			if e.usage == u && e.model.rank >= m.model.rank && !e.timestamp.IsZero() {
				return true
			}
		}
		return false
	}
	if c.keyless == nil || u.messageID != "" || u.providerID != "" {
		return false
	}
	indices := c.keyless[u.usage]
	for j, i := range indices {
		e := &c.events[i]
		if e.executionID != "" && m.executionID != "" && e.executionID != m.executionID {
			continue
		}
		a, b := cmp.Or(e.usage.modelID, e.contextModelID), cmp.Or(u.modelID, m.modelID)
		if a != 0 && b != 0 && a != b {
			continue
		}
		if e.model.id != "" && m.model.id != "" && e.model.id != m.model.id {
			continue
		}
		if e.timestamp.IsZero() {
			e.timestamp = m.timestamp
		}
		if e.model.id == "" {
			e.model = m.model
		}
		if e.contextModelID == 0 {
			e.contextModelID = b
		}
		indices[j] = indices[0]
		c.keyless[u.usage] = indices[1:]
		return true
	}
	return false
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
		var data sql.RawBytes
		if err := rows.Scan(&idx, &data); err != nil {
			return 0, err
		}
		handle(idx, data)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var skipped, invalid int64
	countQuery := "SELECT count(*) FILTER(WHERE length(" + table.column + ")>? AND typeof(" + table.column + ")='blob'),count(*) FILTER(WHERE typeof(" + table.column + ")<>'blob') FROM " + table.name
	if err := db.QueryRowContext(ctx, countQuery, antigravityMaxMetadataBytes).Scan(&skipped, &invalid); err != nil {
		return 0, err
	}
	if invalid > 0 {
		return skipped, fmt.Errorf("%d non-blob Antigravity %s rows skipped", invalid, table.name)
	}
	return skipped, nil
}

type antigravityUsage struct {
	usage                 model.Usage
	modelID               uint64
	responseID            string
	messageID, providerID string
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
	turn                  model.Turn
	modelRank             uint8
	messageID, providerID string
	response              bool
	modelID               uint64
}

func antigravityCandidates(events []antigravityUsageEvent) []antigravityCandidate {
	candidates := make([]antigravityCandidate, 0, len(events))
	for _, event := range events {
		if event.usage.usage.IsZero() {
			continue
		}
		modelName := event.model
		id := cmp.Or(event.usage.modelID, event.contextModelID)
		if event.contextModelID != 0 && event.contextModelID != id {
			modelName = antigravityModel{}
		}
		if modelName.id == "" && id == 0 {
			modelName.id = "antigravity-unknown"
		}
		var key string
		if event.usage.responseID != "" {
			key = identityKey("antigravity-response", event.usage.responseID)
		} else {
			key = identityKey("antigravity-row", event.sourceID, event.sourceTable, strconv.FormatInt(event.sourceIndex, 10), strconv.Itoa(event.usageOrdinal))
		}
		candidates = append(candidates, antigravityCandidate{
			turn: model.Turn{
				Key: key, SessionID: event.sessionID, Agent: model.AgentAntigravity,
				Timestamp: event.timestamp, Model: modelName.id, Provider: modelName.provider, Usage: event.usage.usage,
			},
			modelID: id, modelRank: modelName.rank, messageID: event.usage.messageID, providerID: event.usage.providerID, response: event.usage.responseID != "",
		})
	}
	return candidates
}

// message ids can be reused. Accept a bridge only for identical accounting
// and never let it join different response ids
func antigravityAliases(candidates []antigravityCandidate) {
	type alias struct {
		kind  int
		id    string
		usage model.Usage
	}
	var byID map[alias]string
	for i := range candidates {
		c := &candidates[i]
		if c.providerID == "" && c.messageID == "" {
			continue
		}
		if byID == nil {
			byID = make(map[alias]string)
		}
		if !c.response {
			continue
		}
		for kind, id := range [...]string{c.providerID, c.messageID} {
			if id == "" {
				continue
			}
			a := alias{kind, id, c.turn.Usage}
			if prev, seen := byID[a]; seen && prev != c.turn.Key {
				byID[a] = ""
			} else {
				byID[a] = c.turn.Key
			}
		}
	}
	if byID == nil {
		return
	}
	for i := range candidates {
		c := &candidates[i]
		if c.response {
			continue
		}
		for kind, id := range [...]string{c.providerID, c.messageID} {
			if id == "" {
				continue
			}
			a := alias{kind, id, c.turn.Usage}
			if key, found := byID[a]; found && key != "" {
				c.turn.Key = key
				break
			}
		}
		for kind, id := range [...]string{c.providerID, c.messageID} {
			if id != "" {
				a := alias{kind, id, c.turn.Usage}
				if _, seen := byID[a]; !seen {
					byID[a] = c.turn.Key
				}
			}
		}
	}
}

func mergeAntigravityCandidates(candidates []antigravityCandidate, names antigravityNames) []model.Turn {
	antigravityAliases(candidates)
	byKey := make(map[string]*antigravityCandidate, len(candidates))
	var merged []*antigravityCandidate
	for i := range candidates {
		candidate := &candidates[i]
		if candidate.turn.Model == "" {
			name := names.resolve(candidate.modelID)
			candidate.turn.Model, candidate.turn.Provider, candidate.modelRank = name.id, name.provider, name.rank
		}
		target := byKey[candidate.turn.Key]
		if target == nil {
			byKey[candidate.turn.Key] = candidate
			merged = append(merged, candidate)
			continue
		}
		mergeAntigravityTurn(target, *candidate)
	}

	turns := make([]model.Turn, 0, len(merged))
	for _, candidate := range merged {
		if candidate.turn.Timestamp.IsZero() {
			candidate.turn.UnpricedReason = "Antigravity has no unambiguous call timestamp"
		}
		turns = append(turns, candidate.turn)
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
