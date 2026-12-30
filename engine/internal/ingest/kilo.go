package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	json "github.com/goccy/go-json"
	"zombiezen.com/go/sqlite"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// prefer SQLite over legacy JSON when both stores contain the same message
type Kilo struct {
	dbPaths []string
}

func NewKilo() *Kilo {
	dataDir := kiloDataDir()
	if override := os.Getenv("KILO_DB"); override != "" {
		if override == ":memory:" {
			return &Kilo{}
		}
		if !filepath.IsAbs(override) {
			override = filepath.Join(dataDir, override)
		}
		if fileExists(override) {
			return &Kilo{dbPaths: []string{override}}
		}
		return &Kilo{}
	}

	if dataDir == "" {
		return &Kilo{}
	}
	paths := []string{filepath.Join(dataDir, "kilo.db")}
	for _, pattern := range []string{"kilo-*.db", "opencode-*.db"} {
		matches, _ := filepath.Glob(filepath.Join(dataDir, pattern))
		paths = append(paths, matches...)
	}
	return &Kilo{dbPaths: kiloExistingUniqueFiles(paths)}
}

func (k *Kilo) Agent() model.Agent { return model.Agent("kilo-code") }

func (k *Kilo) Roots() []string {
	return append([]string(nil), k.dbPaths...)
}

func kiloDataDir() string {
	if data := os.Getenv("XDG_DATA_HOME"); data != "" {
		return filepath.Join(data, "kilo")
	}
	home := homeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".local", "share", "kilo")
}

func kiloExistingUniqueFiles(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	var out []string
	for _, path := range paths {
		path = filepath.Clean(path)
		if seen[path] || !fileExists(path) {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

type kiloTokens struct {
	Total     *int64 `json:"total"`
	Input     int64  `json:"input"`
	Output    int64  `json:"output"`
	Reasoning int64  `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

func (t kiloTokens) usage() model.Usage {
	output := t.Output
	inside := t.Total != nil && *t.Total == t.Input+t.Output+t.Cache.Read+t.Cache.Write
	if t.Reasoning > 0 && !inside {
		output += t.Reasoning
	}
	return model.Usage{
		Input:      t.Input,
		Output:     output,
		Reasoning:  t.Reasoning,
		CacheRead:  t.Cache.Read,
		CacheWrite: t.Cache.Write,
	}
}

type openCodeModel struct {
	ModelID    string `json:"modelID"`
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
}
type kiloCurrentMessage struct {
	Model      openCodeModel `json:"model"`
	ModelID    string        `json:"modelID"`
	ProviderID string        `json:"providerID"`
	Tokens     *kiloTokens   `json:"tokens"`
	Time       struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Content []struct {
		Native struct {
			SessionID string `json:"sessionID"`
		} `json:"native"`
	} `json:"content"`
}

type kiloLegacyMessage struct {
	Cost       float64     `json:"cost"`
	Role       string      `json:"role"`
	ModelID    string      `json:"modelID"`
	ProviderID string      `json:"providerID"`
	Tokens     *kiloTokens `json:"tokens"`
	Time       struct {
		Created int64 `json:"created"`
	} `json:"time"`
}

type kiloCandidate struct {
	// key remains set when a current row has no usable usage. That row must
	// still mask a stale legacy copy with the same message ID.
	key     string
	turn    *model.Turn
	current bool
}

func (k *Kilo) Scan(ctx context.Context, emit func(model.Turn)) error {
	var byID map[string]int
	var ordered []kiloCandidate
	var scanErr error
	for _, path := range k.Roots() {
		if err := ctx.Err(); err != nil {
			return err
		}
		candidates, err := scanKiloDB(ctx, path)
		if err != nil {
			scanErr = errors.Join(scanErr, fmt.Errorf("kilo database %q: %w", path, err))
		}
		if byID == nil {
			byID = make(map[string]int, len(candidates))
			// merging only writes to slots we have already read
			ordered = candidates[:0]
		}
		for _, candidate := range candidates {
			if index, exists := byID[candidate.key]; !exists {
				byID[candidate.key] = len(ordered)
				ordered = append(ordered, candidate)
			} else if preferKiloCandidate(candidate, ordered[index]) {
				ordered[index] = candidate
			}
		}
	}
	turns := make([]*model.Turn, 0, len(ordered))
	for _, candidate := range ordered {
		if candidate.turn != nil {
			turns = append(turns, candidate.turn)
		}
	}
	slices.SortFunc(turns, func(a, b *model.Turn) int {
		if diff := a.Timestamp.Compare(b.Timestamp); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Key, b.Key)
	})
	for _, turn := range turns {
		emit(*turn)
	}
	return scanErr
}

func preferKiloCandidate(next, previous kiloCandidate) bool {
	if next.current != previous.current {
		return next.current
	}
	if (next.turn != nil) != (previous.turn != nil) {
		return next.turn != nil
	}
	return next.turn != nil && moreCompleteUsage(next.turn.Usage, previous.turn.Usage)
}

func scanKiloDB(ctx context.Context, path string) ([]kiloCandidate, error) {
	db, err := openMessageDB(ctx, path)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	tables, err := messageNames(db, "")
	if err != nil {
		return nil, err
	}
	if !tables["session_message"] && !tables["message"] {
		return nil, errors.New("unsupported schema: neither session_message nor message table exists")
	}
	if !tables["session"] && !tables["session_v2"] {
		return nil, errors.New("unsupported schema: session table is missing")
	}
	sessionTable := "session"
	if tables["session_v2"] {
		sessionTable = "session_v2"
	}
	if err := requireKiloColumns(db, sessionTable, "id", "directory", "parent_id"); err != nil {
		return nil, err
	}

	var candidates []kiloCandidate
	var formatErr error
	if tables["session_message"] {
		if err := requireKiloColumns(db, "session_message", "id", "session_id", "type", "seq", "time_created", "data"); err != nil {
			formatErr = errors.Join(formatErr, err)
		} else {
			rows, err := scanKiloCurrent(db, sessionTable)
			if err != nil {
				formatErr = errors.Join(formatErr, err)
			} else {
				candidates = rows
			}
		}
	}
	if tables["message"] {
		if err := requireKiloColumns(db, "message", "id", "session_id", "time_created", "data"); err != nil {
			formatErr = errors.Join(formatErr, err)
		} else {
			rows, err := scanKiloLegacy(db)
			if err != nil {
				formatErr = errors.Join(formatErr, err)
			} else {
				candidates = append(candidates, rows...)
			}
		}
	}
	return candidates, formatErr
}

func requireKiloColumns(db *sqlite.Conn, table string, required ...string) error {
	columns, err := messageNames(db, table)
	if err != nil {
		return err
	}
	for _, name := range required {
		if !columns[name] {
			return fmt.Errorf("unsupported schema: %s.%s is missing", table, name)
		}
	}
	return nil
}

const kiloChild = "CASE WHEN s.parent_id IS NOT NULL AND s.parent_id <> '' THEN 1 ELSE 0 END"

func scanKiloCurrent(db *sqlite.Conn, sessions string) ([]kiloCandidate, error) {
	var out []kiloCandidate
	forks, err := readMessageForks(db, sessions)
	if err != nil {
		return nil, err
	}
	q := messageQuery{messages: "session_message", sessions: sessions, child: kiloChild, sequence: forks.sessions != nil}
	err = readMessages(db, q, func(row *messageRow, buf []byte) {
		key := identityKey("kilo-message", row.id)
		candidate := kiloCandidate{key: key, current: true}
		var m kiloCurrentMessage
		if json.Unmarshal(buf, &m) == nil && m.Tokens != nil {
			if row.created <= 0 {
				row.created = m.Time.Created
			}
			if turn, ok := row.turn("kilo-code", key, cmp.Or(m.Model.ID, m.Model.ModelID, m.ModelID), cmp.Or(m.Model.ProviderID, m.ProviderID), *m.Tokens); ok {
				forks.record(row, &turn)
				candidate.turn = &turn
			}
		}
		if cap(out) == len(out) && len(out) >= minTurnSpace {
			out = growLog(out)
		}
		out = append(out, candidate)
	})
	if len(forks.copied) > 0 {
		for i := range out {
			if forks.copied[out[i].key] {
				out[i].turn = nil
			}
		}
	}
	return out, err
}

func scanKiloLegacy(db *sqlite.Conn) ([]kiloCandidate, error) {
	var out []kiloCandidate
	var replies legacyReplies
	add := func(turn model.Turn) {
		if cap(out) == len(out) && len(out) >= minTurnSpace {
			out = growLog(out)
		}
		out = append(out, kiloCandidate{key: turn.Key, turn: &turn})
	}
	q := messageQuery{messages: "message", sessions: "session", child: kiloChild}
	err := readMessages(db, q, func(row *messageRow, buf []byte) {
		if !usageCandidate(buf, 0) {
			return
		}
		var message kiloLegacyMessage
		if json.Unmarshal(buf, &message) != nil || message.Role != "assistant" || message.Tokens == nil {
			return
		}
		if message.Time.Created > 0 {
			row.created = message.Time.Created
		}
		key := identityKey("kilo-message", row.id)
		turn, ok := row.turn("kilo-code", key, message.ModelID, message.ProviderID, *message.Tokens)
		if ok && !replies.copied(row, turn) {
			add(turn)
		}
	})
	replies.orphans(nil, add)
	return out, err
}

func (row *messageRow) turn(agent model.Agent, key, modelID, providerID string, tokens kiloTokens) (model.Turn, bool) {
	if modelID == "" {
		modelID = "unknown"
	}
	usage, ok := tokens.usage().Sanitize()
	if !ok || usage.IsZero() {
		return model.Turn{}, false
	}
	return model.Turn{
		Key:       key,
		SessionID: row.session,
		Agent:     agent,
		Timestamp: unixMillis(row.created),
		Model:     modelID,
		Provider:  providerID,
		Project:   row.project,
		Usage:     usage,
		Subagent:  row.child,
	}, true
}
