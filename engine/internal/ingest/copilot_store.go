package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func scanCopilotSessionStore(ctx context.Context, dbPath string) (copilotLedger, error) {
	empty := copilotLedger{exact: make(map[string]bool), invalid: make(map[string]copilotInvalidPair)}
	if !fileExists(dbPath) {
		return empty, nil
	}
	db, err := openSQLite(dbPath, untrustedSQLite...)
	if err != nil {
		return empty, fmt.Errorf("open Copilot session store: %w", err)
	}
	defer db.Close()

	columns, exists, err := copilotUsageColumns(ctx, db)
	if err != nil || !exists {
		return empty, err
	}
	for _, column := range []string{
		"id", "session_id", "model", "input_tokens", "output_tokens",
		"cache_read_tokens", "cache_write_tokens", "created_at",
	} {
		if !columns[column] {
			return empty, fmt.Errorf("unrecognised Copilot assistant_usage_events layout: missing %s", column)
		}
	}

	initiator := "''"
	if columns["initiator"] {
		initiator = "COALESCE(initiator, '')"
	}
	// older native ledgers lack reasoning_tokens but still account for complete request usage
	reasoning := "0"
	if columns["reasoning_tokens"] {
		reasoning = "CAST(COALESCE(reasoning_tokens, 0) AS INTEGER)"
	}
	query := `SELECT
		id,
		COALESCE(session_id, ''),
		COALESCE(model, ''),
		CAST(COALESCE(input_tokens, 0) AS INTEGER),
		CAST(COALESCE(output_tokens, 0) AS INTEGER),
		CAST(COALESCE(cache_read_tokens, 0) AS INTEGER),
		CAST(COALESCE(cache_write_tokens, 0) AS INTEGER),
		` + reasoning + `,
		COALESCE(CAST(created_at AS TEXT), ''), ` + initiator + `
		FROM assistant_usage_events
		ORDER BY id`
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return empty, fmt.Errorf("query Copilot usage events: %w", err)
	}
	defer rows.Close()

	sourceID := copilotSourceID(dbPath)
	groups := make(map[string][]model.Turn)
	groupOrder := make([]string, 0)
	invalid := make(map[string]copilotInvalidPair)
	invalidOrder := make([]string, 0)
	compactionWarning := 0
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		var row copilotUsageRow
		if err := rows.Scan(
			&row.id, &row.sessionID, &row.model,
			&row.input, &row.output, &row.cacheRead, &row.cacheWrite,
			&row.reasoning, &row.createdAt, &row.initiator,
		); err != nil {
			return empty, fmt.Errorf("read Copilot usage event: %w", err)
		}
		if row.id <= 0 || row.sessionID == "" || strings.TrimSpace(row.model) == "" {
			continue
		}
		row.model = strings.TrimSpace(row.model)
		pair := copilotSessionModelKey(row.sessionID, row.model)
		if _, exists := groups[pair]; !exists {
			groupOrder = append(groupOrder, pair)
			groups[pair] = nil
		}
		timestamp := parseCopilotStoreTime(row.createdAt)
		if timestamp.IsZero() {
			if _, exists := invalid[pair]; !exists {
				invalidOrder = append(invalidOrder, pair)
			}
			invalid[pair] = copilotInvalidPair{session: row.sessionID, model: row.model, reason: "request timestamp is missing or invalid"}
			continue
		}
		usage, suspectCacheSplit, ok := normalizeCopilotUsage(row.input, row.output, row.cacheRead, row.cacheWrite, row.reasoning)
		if !ok {
			if _, exists := invalid[pair]; !exists {
				invalidOrder = append(invalidOrder, pair)
			}
			invalid[pair] = copilotInvalidPair{session: row.sessionID, model: row.model, reason: "token buckets do not reconcile"}
			continue
		}
		if usage.IsZero() {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(row.initiator), "compaction") && suspectCacheSplit {
			compactionWarning++
		}
		groups[pair] = append(groups[pair], model.Turn{
			Key:       copilotUsageKey(sourceID, row),
			SessionID: row.sessionID,
			Agent:     model.AgentCopilot,
			Timestamp: timestamp,
			Model:     strings.TrimSpace(row.model),
			Provider:  "github-copilot",
			Usage:     usage,
		})
	}
	if err := rows.Err(); err != nil {
		return empty, fmt.Errorf("iterate Copilot usage events: %w", err)
	}
	ledger := copilotLedger{exact: make(map[string]bool), invalid: invalid, invalidOrder: invalidOrder}
	for _, pair := range groupOrder {
		if _, bad := invalid[pair]; bad {
			continue
		}
		ledger.exact[pair] = true
		ledger.turns = append(ledger.turns, groups[pair]...)
	}
	if compactionWarning > 0 {
		return ledger, fmt.Errorf("Copilot session store: %d compaction row(s) have no cache-write breakdown; their total tokens are retained but the fresh/cache split may be incomplete", compactionWarning)
	}
	return ledger, nil
}

type copilotUsageRow struct {
	id                                     int64
	sessionID, model, createdAt, initiator string
	input, output, cacheRead, cacheWrite   int64
	reasoning                              int64
}

func copilotUsageColumns(ctx context.Context, db *sql.DB) (map[string]bool, bool, error) {
	var present int
	err := db.QueryRowContext(ctx, "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'assistant_usage_events' LIMIT 1").Scan(&present)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	columns, err := sqliteColumns(ctx, db, "assistant_usage_events")
	if err != nil {
		return nil, false, err
	}
	return columns, true, nil
}

func copilotUsageKey(sourceID string, row copilotUsageRow) string {
	material := strings.Join([]string{
		row.sessionID, row.model, row.createdAt,
		strconv.FormatInt(row.input, 10), strconv.FormatInt(row.output, 10),
		strconv.FormatInt(row.cacheRead, 10), strconv.FormatInt(row.cacheWrite, 10),
		strconv.FormatInt(row.reasoning, 10),
	}, "\x00")
	sum := sha256.Sum256([]byte(material))
	return identityKey("copilot-store", sourceID, strconv.FormatInt(row.id, 10), fmt.Sprintf("%x", sum[:]))
}

func copilotSourceID(dbPath string) string {
	sum := sha256.Sum256([]byte(portablePath(dbPath)))
	return fmt.Sprintf("%x", sum[:])
}
