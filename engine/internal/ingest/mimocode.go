package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// MiMoCode is an OpenCode fork with the same message tables.
type MiMoCode struct{ dbPaths []string }

func NewMiMoCode() *MiMoCode {
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		base = filepath.Join(homeDir(), ".local", "share")
	}
	paths, _ := filepath.Glob(filepath.Join(base, "mimocode", "mimocode*.db"))
	return &MiMoCode{dbPaths: kiloExistingUniqueFiles(paths)}
}

func (m *MiMoCode) Agent() model.Agent { return model.Agent("mimo-code") }
func (m *MiMoCode) Roots() []string    { return append([]string(nil), m.dbPaths...) }

func (m *MiMoCode) Scan(ctx context.Context, emit func(model.Turn)) error {
	var errs []error
	for _, path := range m.dbPaths {
		imported, err := mimoImports(ctx, path)
		if err == nil {
			err = scanOpenCodeDB(ctx, path, func(t model.Turn) {
				id := strings.TrimPrefix(t.Key, "opencode|")
				t.Key, t.Agent = "mimo-code|"+id, m.Agent()
				if from, ok := imported[id]; ok {
					t.RuntimeAgent, t.RuntimeSessionID = from.agent, from.session
				}
				emit(t)
			})
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("mimo-code %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

type mimoSource struct {
	agent   model.Agent
	session string
}

var mimoSources = map[string]model.Agent{"cc": model.AgentClaude, "codex": model.AgentCodex, "opencode": model.AgentOpenCode}

// mimoImports maps each message MiMo Code copied from another agent to the
// session it came from.
func mimoImports(ctx context.Context, path string) (map[string]mimoSource, error) {
	db, err := openSQLite(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tables, err := sqliteTables(ctx, db)
	if err != nil || !tables["external_import"] {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT i.source,i.source_key,j.value FROM external_import i, json_each(i.message_ids) j WHERE json_valid(i.message_ids)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	imported := map[string]mimoSource{}
	for rows.Next() {
		var source, session, message string
		if err := rows.Scan(&source, &session, &message); err != nil {
			return nil, err
		}
		if agent := mimoSources[source]; agent != "" {
			imported[message] = mimoSource{agent, session}
		}
	}
	return imported, rows.Err()
}
