package ingest

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	json "github.com/goccy/go-json"
	"github.com/zeebo/xxh3"
	"zombiezen.com/go/sqlite"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type OpenCode struct {
	dbPath   string
	dbPaths  []string
	jsonDirs []string
}

func NewOpenCode() *OpenCode { return new(discovery).openCode() }

func openCodeDirs(home, data, xdg string) []string {
	var dirs []string
	for _, root := range strings.Split(data, ",") {
		if root = strings.TrimSpace(root); root != "" {
			dirs = append(dirs, expandHome(root, home))
		}
	}
	if len(dirs) == 0 {
		if !filepath.IsAbs(xdg) {
			xdg = filepath.Join(home, ".local", "share")
		}
		dirs = append(dirs, filepath.Join(xdg, "opencode"))
	}
	return dirs
}

func (d *discovery) openCode() *OpenCode {
	home, data := homeDir(), os.Getenv("OPENCODE_DATA_DIR")
	dirs := openCodeDirs(home, data, os.Getenv("XDG_DATA_HOME"))
	if override := os.Getenv("OPENCODE_DB"); override != "" {
		if override == ":memory:" {
			return &OpenCode{}
		}
		if !filepath.IsAbs(override) {
			override = filepath.Join(dirs[0], override)
		}
		return &OpenCode{dbPaths: kiloExistingUniqueFiles([]string{override})}
	}
	o := &OpenCode{}
	own := len(dirs)
	if data == "" {
		dirs = append(dirs, d.t3Homes(home, "opencode")...)
	}
	for i, dir := range dirs {
		paths, _ := filepath.Glob(filepath.Join(dir, "opencode*.db"))
		o.dbPaths = append(o.dbPaths, paths...)
		if root := existingDir(filepath.Join(dir, "storage", "message")); root != "" && !slices.Contains(o.jsonDirs, root) {
			o.jsonDirs = append(o.jsonDirs, root)
		}
		// an install without the usual database can still have an old one
		if i == own-1 && data == "" && len(kiloExistingUniqueFiles(o.dbPaths)) == 0 && home != "" {
			for _, dir := range []string{".local/share/opencode", ".opencode"} {
				path := filepath.Join(home, dir, "opencode.db")
				if fileExists(path) {
					o.dbPaths = append(o.dbPaths, path)
					break
				}
			}
		}
	}
	o.dbPaths = kiloExistingUniqueFiles(o.dbPaths)
	return o
}

func (o *OpenCode) Agent() model.Agent { return model.AgentOpenCode }

func (o *OpenCode) Roots() []string { return append(o.databases(), o.jsonDirs...) }

func (o *OpenCode) databases() []string {
	if len(o.dbPaths) > 0 {
		return append([]string(nil), o.dbPaths...)
	}
	if o.dbPath == "" {
		return nil
	}
	return []string{o.dbPath}
}

type openCodeMessage struct {
	Cost       float64       `json:"cost"`
	ID         string        `json:"id"`
	SessionID  string        `json:"sessionID"`
	Model      openCodeModel `json:"model"`
	Role       string        `json:"role"`
	ModelID    string        `json:"modelID"`
	ProviderID string        `json:"providerID"`
	Tokens     kiloTokens    `json:"tokens"`
	Time       struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
}

func (o *OpenCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	if len(o.jsonDirs) > 0 {
		batch := o.scanStores(ctx, "")
		for _, log := range batch.logs {
			for i := range log {
				emit(log[i].Turn())
			}
		}
		return batch.err
	}
	var errs []error
	for _, path := range o.databases() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := scanOpenCodeDB(ctx, path, emit); err != nil {
			errs = append(errs, fmt.Errorf("opencode %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

// keep the old one-message files in the per-log cache. A WAL write
// need not reopen thousands of JSON files and vice versa
func (o *OpenCode) scanStores(ctx context.Context, cacheDir string) scanBatch {
	db := *o
	db.jsonDirs = nil
	var batch scanBatch
	files := openCodeFiles{OpenCode: o, migrated: map[string]bool{}}
	if len(db.databases()) > 0 {
		batch = scanScanner(ctx, &db, cacheDir, time.Time{}, nil)
		for _, turns := range batch.logs {
			for i := range turns {
				files.migrated[turns[i].Key] = true
			}
		}
	}
	old := scanLogFiles(ctx, &files, cacheDir, time.Time{}, nil)
	batch.snapshot, batch.raw = 0, nil
	looked := batch.stamp != 0 || len(db.databases()) == 0
	stamp := binary.LittleEndian.AppendUint32(nil, batch.stamp)
	for _, t := range old.tags {
		looked = looked && t.stamp != 0
		stamp = binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(stamp, t.source), t.stamp)
	}
	batch.source, batch.stamp = 0, 0
	batch.logs = append(dropFileCopies(batch.logs, old.logs), old.logs...)
	batch.err = errors.Join(batch.err, old.err)
	if batch.err == nil {
		batch.source = sourceTag(scannerCachePath("", "stores", o, o.Roots()))
		if looked {
			batch.stamp = uint32(xxh3.Hash(stamp))
		}
	}
	batch.save = old.save
	batch.miss = batch.miss || old.miss
	batch.hit = !batch.miss && (batch.hit || old.hit)
	return batch
}

// a fork in the database can hold copies of replies that are only left in the
// older files
func dropFileCopies(db, files [][]model.Record) [][]model.Record {
	copied := func(t model.Record) bool { return t.Coverage != nil && t.Coverage.Copy }
	if !slices.ContainsFunc(db, func(log []model.Record) bool { return slices.ContainsFunc(log, copied) }) {
		return db
	}
	saved := make([]savedBlock, len(db))
	for i, log := range db {
		saved[i].turns = slices.Clone(log)
	}
	distinctCalls(eachRecord(files), turnCount(files), saved, true)
	out := make([][]model.Record, len(db))
	for i := range saved {
		out[i] = slices.DeleteFunc(saved[i].turns, covered)
	}
	return out
}

type openCodeFiles struct {
	*OpenCode
	migrated map[string]bool
}

func (o *openCodeFiles) Roots() []string { return slices.Clone(o.jsonDirs) }

func (o *openCodeFiles) scanLogs(ctx context.Context, _ time.Time) ([][]model.Record, error) {
	paths, walkErr := logPaths(ctx, o.jsonDirs, func(name string) bool {
		return strings.HasSuffix(name, ".json") && !o.migrated["opencode|"+strings.TrimSuffix(name, ".json")]
	})
	logs, err := readLogs(ctx, paths, time.Time{}, logParser{name: "opencode-json-v1", parse: readOpenCodeFile, tagged: true})
	left := map[string]int{}
	for i, log := range logs {
		if len(log) > 0 {
			if o.migrated[log[0].Key] {
				logs[i] = nil
			} else {
				left[strings.TrimPrefix(log[0].Key, "opencode|")] = i
			}
		}
	}
	// a database can also hold a reply without counting it, such as the copy
	// in a fork
	for _, path := range o.databases() {
		if len(left) == 0 {
			break
		}
		for _, id := range openCodeHolds(ctx, path, left) {
			logs[left[id]] = nil
			delete(left, id)
		}
	}
	return logs, errors.Join(walkErr, err)
}

func openCodeHolds(ctx context.Context, path string, ids map[string]int) (held []string) {
	db, err := openMessageDB(ctx, path)
	if err != nil {
		return nil // the database scan has reported it
	}
	defer db.Close()
	tables, err := messageNames(db, "")
	if err != nil {
		return nil
	}
	found := map[string]bool{}
	for _, table := range []string{"message", "session_message"} {
		if !tables[table] {
			continue
		}
		stmt, _, err := db.PrepareTransient("SELECT 1 FROM " + table + " WHERE id=?")
		if err != nil {
			continue
		}
		for id := range ids {
			stmt.BindText(1, id)
			if ok, err := stmt.Step(); ok && err == nil {
				found[id] = true
			}
			_ = stmt.Reset()
		}
		_ = stmt.Finalize()
	}
	for id := range found {
		held = append(held, id)
	}
	return held
}

func readOpenCodeFile(path string, r io.Reader) ([]model.Record, string, error) {
	buf, err := io.ReadAll(r)
	if err != nil {
		return nil, "", err
	}
	var m openCodeMessage
	if json.Unmarshal(buf, &m) != nil {
		return nil, "", fmt.Errorf("opencode %s: invalid message", path)
	}
	id := strings.TrimSuffix(filepath.Base(path), ".json")
	row := messageRow{id: cmp.Or(m.ID, id), session: cmp.Or(m.SessionID, filepath.Base(filepath.Dir(path)))}
	if t, ok := m.turn(&row); ok {
		return model.AppendRecord(nil, t), "", nil
	}
	return nil, "", nil
}

func (m *openCodeMessage) turn(row *messageRow) (model.Turn, bool) {
	if m.Role != "" && m.Role != "assistant" {
		return model.Turn{}, false
	}
	if m.Time.Created > 0 {
		row.created = m.Time.Created
	}
	return row.turn(model.AgentOpenCode, "opencode|"+row.id, cmp.Or(m.Model.ID, m.Model.ModelID, m.ModelID), cmp.Or(m.Model.ProviderID, m.ProviderID), m.Tokens)
}

func scanOpenCodeDB(ctx context.Context, path string, emit func(model.Turn)) error {
	db, err := openMessageDB(ctx, path)
	if err != nil {
		return err
	}
	defer db.Close()
	tables, err := messageNames(db, "")
	if err != nil {
		return err
	}
	var replies legacyReplies
	modern := map[string]*model.Turn{}
	if tables["session_message"] {
		modern, err = scanOpenCodeModern(db, tables, &replies, emit)
		if err != nil {
			return err
		}
	}
	if !tables["message"] {
		if !tables["session_message"] {
			return errors.New("unsupported schema: no message or session_message table")
		}
		replies.orphans(modern, emit)
		return nil
	}

	legacy := messageQuery{messages: "message", sessions: "session", child: "0", skipBadRows: true}
	var m openCodeMessage
	err = readMessages(db, legacy, func(row *messageRow, data []byte) {
		if _, exists := modern[row.id]; exists {
			return
		}
		if !usageCandidate(data, 0) {
			return
		}
		m = openCodeMessage{}
		if err := json.Unmarshal(data, &m); err != nil {
			return
		}
		if turn, ok := m.turn(row); ok && !replies.copied(row, turn) {
			emit(turn)
		}
	})
	replies.orphans(modern, emit)
	return err
}

// probe the available join so new messages cannot use frozen metadata from an older store
func scanOpenCodeModern(db *sqlite.Conn, tables map[string]bool, replies *legacyReplies, emit func(model.Turn)) (map[string]*model.Turn, error) {
	sessionTable := "session"
	if tables["session_v2"] {
		sessionTable = "session_v2"
	}
	forks, err := readMessageForks(db, sessionTable)
	if err != nil {
		return nil, err
	}
	var ids []string
	turns := map[string]*model.Turn{}
	current := messageQuery{upgraded: true, sequence: forks.sessions != nil, messages: "session_message", sessions: sessionTable, child: "CAST(COALESCE(s.parent_id,'') AS TEXT) <> ''"}
	err = readMessages(db, current, func(row *messageRow, buf []byte) {
		if _, seen := turns[row.id]; !seen {
			if len(ids) == cap(ids) && len(ids) >= minTurnSpace {
				ids = growLog(ids)
			}
			ids = append(ids, row.id)
		}
		// even unusable current rows mask frozen history
		turns[row.id] = nil
		var message kiloCurrentMessage
		if json.Unmarshal(buf, &message) != nil || message.Tokens == nil {
			return
		}
		if message.Time.Created > 0 && (row.created <= 0 || row.started > 0) {
			row.created = message.Time.Created
		}
		turn, ok := row.turn(model.AgentOpenCode, "opencode|"+row.id, cmp.Or(message.Model.ID, message.Model.ModelID, message.ModelID), cmp.Or(message.Model.ProviderID, message.ProviderID), *message.Tokens)
		if !ok {
			return
		}
		// this provider runs Claude Code, which logs the same turn itself
		if message.Model.ProviderID == "claude-agent" {
			for _, part := range message.Content {
				if part.Native.SessionID != "" {
					turn.RuntimeAgent, turn.RuntimeSessionID = model.AgentClaude, part.Native.SessionID
					break
				}
			}
		}
		if row.started > 0 && row.created > 0 && row.created < row.started {
			// upgraded from version 1, where forks left no other mark
			replies.copied(row, turn)
			return
		}
		forks.record(row, &turn)
		turns[row.id] = &turn
	})
	if err != nil {
		return nil, err
	}
	// message IDs often arrive sorted. Map iteration loses that order.
	slices.Sort(ids)
	for _, id := range ids {
		if turn := turns[id]; turn != nil && !forks.copied[turn.Key] {
			emit(*turn)
		}
	}
	return turns, nil
}

func unixMillis(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}
