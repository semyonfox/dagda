package ingest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver: keeps CGO_ENABLED=0 cross-compiles working
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// openSQLite opens an agent's database without writing to it. mode=ro still
// reads a live WAL, and the timeout lets a write in progress finish first.
func openSQLite(path string, pragmas ...string) (*sql.DB, error) {
	uriPath := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	query := "mode=ro&_pragma=busy_timeout(3000)"
	for _, pragma := range pragmas {
		query += "&_pragma=" + pragma
	}
	return sql.Open("sqlite", (&url.URL{Scheme: "file", Path: uriPath, RawQuery: query}).String())
}

// untrustedSQLite stops a private schema that mixes accounting with
// conversation content from running its own functions or changing anything.
var untrustedSQLite = []string{"query_only(ON)", "trusted_schema(OFF)"}

// OpenCode and Kilo can return hundreds of megabytes of messages.
// ColumnBytes reads into reusable buffers without a Go string per row.
// Both bindings use modernc's SQLite engine.
func openMessageDB(ctx context.Context, path string) (*sqlite.Conn, error) {
	db, err := sqlite.OpenConn(path, sqlite.OpenReadOnly)
	if err != nil {
		return nil, err
	}
	db.SetBusyTimeout(3 * time.Second)
	db.SetInterrupt(ctx.Done())
	// a sequential scan needs few pages. Keep the sessions and messages
	// in the same read snapshot until this read-only connection closes
	for _, q := range []string{"PRAGMA cache_size=-128", "BEGIN"} {
		if err := sqlitex.ExecuteTransient(db, q, nil); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

// pass an empty table name to list tables, or a table to list its columns
func messageNames(db *sqlite.Conn, table string) (map[string]bool, error) {
	query := `SELECT name FROM sqlite_schema WHERE type='table'`
	if table != "" {
		query = `SELECT name FROM pragma_table_info(?)`
	}
	stmt, _, err := db.PrepareTransient(query)
	if err != nil {
		return nil, err
	}
	defer stmt.Finalize()
	if table != "" {
		stmt.BindText(1, table)
	}
	names := map[string]bool{}
	for {
		row, err := stmt.Step()
		if !row || err != nil {
			return names, err
		}
		names[strings.ToLower(stmt.ColumnText(0))] = true
	}
}

// a repeated message id must be reconciled in timestamp order. If the
// id is unique, sorting full messages in SQLite does no useful work
func uniqueMessageIDs(db *sqlite.Conn, table string) bool {
	const pk = `SELECT count(*)=1 AND max(name)='id' FROM pragma_table_info(?) WHERE pk>0`
	stmt, _, err := db.PrepareTransient(pk)
	if err != nil {
		return false
	}
	defer stmt.Finalize()
	stmt.BindText(1, table)
	row, err := stmt.Step()
	return row && err == nil && stmt.ColumnBool(0)
}

// all query fragments are constants from the readers
type messageQuery struct {
	sequence                  bool
	upgraded                  bool // sessions can come from before forks named their parent
	messages, sessions, child string
	skipBadRows               bool
}

type sessionInfo struct {
	started int64
	project string
	child   bool
}

// read each session once when both ids are plain text. Fall back to
// SQLite's join for other affinities, collations or repeated keys.
func (q messageQuery) indexSessions(db *sqlite.Conn, fields string) (map[string]sessionInfo, error) {
	const text = `SELECT count(*)=2 FROM sqlite_schema AS s WHERE s.type='table'
        AND name IN (?1,?2) AND sql NOT LIKE '%collate%'
        AND EXISTS(SELECT 1 FROM pragma_table_info(s.name) p
            WHERE p.name=CASE WHEN s.name=?1 THEN 'id' ELSE 'session_id' END AND upper(p.type)='TEXT')`
	schema, _, err := db.PrepareTransient(text)
	if err != nil {
		return nil, err
	}
	defer schema.Finalize()
	schema.BindText(1, q.sessions)
	schema.BindText(2, q.messages)
	ok, err := schema.Step()
	if err != nil || !ok || !schema.ColumnBool(0) {
		return nil, err
	}

	stmt, _, err := db.PrepareTransient("SELECT s.id," + fields + " FROM " + q.sessions + " s WHERE s.id IS NOT NULL")
	if err != nil {
		return nil, err
	}
	defer stmt.Finalize()
	idx := map[string]sessionInfo{}
	// bound the index even if most sessions have no usage
	remaining := 16 << 20
	for {
		row, err := stmt.Step()
		if !row || err != nil {
			return idx, err
		}
		if stmt.ColumnType(0) != sqlite.TypeText {
			return nil, nil
		}
		remaining -= stmt.ColumnLen(0) + stmt.ColumnLen(1)
		if remaining < 0 || len(idx) >= 65536 {
			return nil, nil
		}
		id := stmt.ColumnText(0)
		if _, found := idx[id]; found {
			return nil, nil
		}
		idx[id] = sessionInfo{stmt.ColumnInt64(3), messageText(stmt, 1), stmt.ColumnBool(2)}
	}
}

// preserve binary ids as bytes. SQLite can transcode a blob when
// converting it to text in a UTF-16 database, changing its length.
func messageText(stmt *sqlite.Stmt, col int) string {
	if stmt.ColumnType(col) == sqlite.TypeBlob {
		b := make([]byte, stmt.ColumnLen(col))
		n := stmt.ColumnBytes(col, b)
		return string(b[:n])
	}
	return stmt.ColumnText(col)
}

type messageRow struct {
	seq                  int64
	hasSeq               bool
	started              int64
	id, session, project string
	created              int64
	child                bool
	size                 int
}

type messageBatch struct {
	rows []messageRow
	data []byte
}

func (b *messageBatch) read(stmt *sqlite.Stmt, skipBadRows bool, sessions map[string]sessionInfo, seqCol int) (done bool, err error) {
	const batchRows, batchBytes = 128, 256 << 10
	b.data = b.data[:0]
	b.rows = b.rows[:0]
next:
	for len(b.data) < batchBytes && len(b.rows) < batchRows {
		more, err := stmt.Step()
		if !more || err != nil {
			return true, err
		}
		// preserve the old scanner's rejection of NULLs outside the left join
		for i, col := range [...]string{"id", "session_id", "time_created", "data"} {
			if stmt.ColumnType(i) == sqlite.TypeNull {
				if skipBadRows {
					continue next
				}
				return true, fmt.Errorf("message has NULL %s", col)
			}
		}
		blob := stmt.ColumnType(1) == sqlite.TypeBlob
		m := messageRow{
			id: messageText(stmt, 0), session: messageText(stmt, 1), created: stmt.ColumnInt64(2),
			size: stmt.ColumnLen(3),
		}
		if seqCol != 0 && stmt.ColumnType(seqCol) == sqlite.TypeInteger {
			m.seq, m.hasSeq = stmt.ColumnInt64(seqCol), true
		}
		if sessions == nil {
			m.project, m.child, m.started = messageText(stmt, 4), stmt.ColumnBool(5), stmt.ColumnInt64(6)
		} else if !blob {
			info := sessions[m.session]
			m.project, m.child, m.started = info.project, info.child, info.started
		}
		if b.rows == nil {
			b.rows = make([]messageRow, 0, batchRows)
			b.data = make([]byte, 0, max(batchBytes, m.size))
		}
		at := len(b.data)
		b.data = slices.Grow(b.data, m.size)[:at+m.size]
		if stmt.ColumnBytes(3, b.data[at:]) != m.size {
			return true, errors.New("truncated message")
		}
		b.rows = append(b.rows, m)
	}
	return false, nil
}

// keep one batch in flight while decoding the previous one. Only the
// reader touches SQLite. The visitor borrows the row and its bytes.
func readMessages(db *sqlite.Conn, q messageQuery, visit func(*messageRow, []byte)) error {
	messages, err := messageNames(db, q.messages)
	if err != nil {
		return err
	}
	sessions, err := messageNames(db, q.sessions)
	if err != nil {
		return err
	}
	// early databases keep creation time only in the JSON and may omit session metadata
	created := "0"
	if messages["time_created"] {
		created = "CAST(m.time_created AS INTEGER)"
	}
	columns := "SELECT m.id, m.session_id, " + created + ", m.data"
	dir := "''"
	if sessions["directory"] {
		dir = "COALESCE(s.directory,'')"
	}
	if !sessions["parent_id"] {
		q.child = "0"
	}
	start := "0"
	if sessions["time_created"] && q.messages == "message" {
		start = "s.time_created"
	} else if sessions["time_created"] && q.upgraded {
		start = "s.time_created"
		if sessions["fork_session_id"] {
			// a fork that names its parent is matched by position
			start = "CASE WHEN s.fork_session_id IS NULL THEN s.time_created ELSE 0 END"
		}
	}
	fields := dir + ", " + q.child + ", " + start
	from := " FROM " + q.messages + " m"
	var index map[string]sessionInfo
	if sessions["id"] {
		index, err = q.indexSessions(db, fields)
		if err != nil {
			return err
		}
	}
	query := columns
	if !sessions["id"] {
		query += ", '', 0, 0"
	} else if index == nil {
		query += ", " + fields
		from += " LEFT JOIN " + q.sessions + " s ON s.id=m.session_id"
	}
	if q.sequence {
		query += ", m.seq"
	}
	query += from
	if q.messages == "session_message" {
		query += " WHERE m.type IN ('assistant','compaction')"
	}
	// the legacy OpenCode reader resolves duplicates in encounter order
	if !q.skipBadRows && !uniqueMessageIDs(db, q.messages) {
		query += " ORDER BY 3,m.id"
	}
	stmt, _, err := db.PrepareTransient(query)
	if err != nil {
		return err
	}
	defer stmt.Finalize()
	seqCol := 0
	if q.sequence {
		seqCol = stmt.ColumnCount() - 1
	}
	free := make(chan *messageBatch, 2)
	for range cap(free) {
		free <- new(messageBatch)
	}
	ready := make(chan *messageBatch, cap(free))
	// also drain the reader on a panic so it finishes before Finalize
	defer func() {
		close(free)
		for range ready {
		}
	}()
	go func() {
		defer close(ready)
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("reading messages: %v", r)
			}
		}()
		for batch := range free {
			var done bool
			done, err = batch.read(stmt, q.skipBadRows, index, seqCol)
			ready <- batch
			if done {
				return
			}
		}
	}()
	for batch := range ready {
		at := 0
		for i := range batch.rows {
			row := &batch.rows[i]
			end := at + row.size
			visit(row, batch.data[at:end:end])
			at = end
		}
		clear(batch.rows)
		free <- batch
	}
	return err
}

func sqliteTables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_schema WHERE type = 'table'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables[strings.ToLower(name)] = true
	}
	return tables, rows.Err()
}

// table goes into the query as is, so it must be a name from the code and
// never from a log.
func sqliteColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &def, &pk); err != nil {
			return nil, err
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

func requireLocalColumns(ctx context.Context, db *sql.DB, table string, required ...string) error {
	cols, err := sqliteColumns(ctx, db, table)
	if err != nil {
		return err
	}
	if len(cols) == 0 {
		return fmt.Errorf("unsupported schema: %s table is missing", table)
	}
	var missing []string
	for _, col := range required {
		if !cols[col] {
			missing = append(missing, col)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("unsupported schema: %s is missing columns %s", table, strings.Join(missing, ", "))
	}
	return nil
}

func localTimestamp(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
		if t, err := time.ParseInLocation(layout, s, time.UTC); err == nil {
			return t
		}
	}
	return time.Time{}
}

func collectLocalDBs(ctx context.Context, paths []string, scan func(context.Context, string) ([]model.Turn, error), emit func(model.Turn)) error {
	var allErr error
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		turns, err := scan(ctx, path)
		if err != nil {
			allErr = errors.Join(allErr, fmt.Errorf("%q: %w", path, err))
		}
		for _, turn := range turns {
			emit(turn)
		}
	}
	return allErr
}
