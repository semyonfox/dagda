package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	json "github.com/goccy/go-json"
	"zombiezen.com/go/sqlite"

	"github.com/semyonfox/dagda/engine/internal/model"
)

type OpenCode struct {
	dbPath  string
	dbPaths []string
}

func NewOpenCode() *OpenCode {
	data := os.Getenv("OPENCODE_DATA_DIR")
	if data == "" {
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			base = filepath.Join(homeDir(), ".local", "share")
		}
		data = filepath.Join(base, "opencode")
	}
	if override := os.Getenv("OPENCODE_DB"); override != "" {
		if override == ":memory:" {
			return &OpenCode{}
		}
		if !filepath.IsAbs(override) {
			override = filepath.Join(data, override)
		}
		return &OpenCode{dbPaths: kiloExistingUniqueFiles([]string{override})}
	}
	paths, _ := filepath.Glob(filepath.Join(data, "opencode*.db"))
	if len(paths) > 0 {
		return &OpenCode{dbPaths: kiloExistingUniqueFiles(paths)}
	}
	if os.Getenv("OPENCODE_DATA_DIR") != "" {
		return &OpenCode{}
	}
	// XDG first, then the legacy location the older builds used.
	var candidates []string
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		candidates = append(candidates, filepath.Join(x, "opencode", "opencode.db"))
	}
	if home := homeDir(); home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "share", "opencode", "opencode.db"),
			filepath.Join(home, ".opencode", "opencode.db"))
	}
	for _, c := range candidates {
		if fileExists(c) {
			return &OpenCode{dbPath: c}
		}
	}
	return &OpenCode{}
}

func (o *OpenCode) Agent() model.Agent { return model.AgentOpenCode }

func (o *OpenCode) Roots() []string {
	if len(o.dbPaths) > 0 {
		return append([]string(nil), o.dbPaths...)
	}
	if o.dbPath == "" {
		return nil
	}
	return []string{o.dbPath}
}

type openCodeMessage struct {
	Role       string     `json:"role"`
	ModelID    string     `json:"modelID"`
	ProviderID string     `json:"providerID"`
	Tokens     kiloTokens `json:"tokens"`
	Time       struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
}

func (o *OpenCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	var errs []error
	for _, path := range o.Roots() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := scanOpenCodeDB(ctx, path, emit); err != nil {
			errs = append(errs, fmt.Errorf("opencode %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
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
	modern := map[string]*model.Turn{}
	if tables["session_message"] {
		modern, err = scanOpenCodeModern(db, tables, emit)
		if err != nil {
			return err
		}
	}
	if !tables["message"] {
		if !tables["session_message"] {
			return errors.New("unsupported schema: no message or session_message table")
		}
		return nil
	}

	legacy := messageQuery{messages: "message", sessions: "session", child: "0", skipBadRows: true}
	return readMessages(db, legacy, func(row *messageRow, data []byte) {
		if _, exists := modern[row.id]; exists {
			return
		}
		if !usageCandidate(data, 0) {
			return
		}
		var m openCodeMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return
		}
		if m.Role != "assistant" {
			return
		}
		if m.Time.Created != 0 {
			row.created = m.Time.Created
		}
		if turn, ok := row.turn(model.AgentOpenCode, "opencode|"+row.id, m.ModelID, m.ProviderID, m.Tokens); ok {
			emit(turn)
		}
	})
}

// probe the available join so new messages cannot use frozen metadata from an older store
func scanOpenCodeModern(db *sqlite.Conn, tables map[string]bool, emit func(model.Turn)) (map[string]*model.Turn, error) {
	sessionTable := "session"
	if tables["session_v2"] {
		sessionTable = "session_v2"
	}
	var ids []string
	turns := map[string]*model.Turn{}
	current := messageQuery{messages: "session_message", sessions: sessionTable, child: "CAST(COALESCE(s.parent_id,'') AS TEXT) <> ''"}
	err := readMessages(db, current, func(row *messageRow, buf []byte) {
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
		turn, ok := row.turn(model.AgentOpenCode, "opencode|"+row.id, message.Model.ID, message.Model.ProviderID, *message.Tokens)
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
		turns[row.id] = &turn
	})
	if err != nil {
		return nil, err
	}
	// message IDs often arrive sorted. Map iteration loses that order.
	slices.Sort(ids)
	for _, id := range ids {
		if turn := turns[id]; turn != nil {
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
