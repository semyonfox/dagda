package ingest

import (
	"github.com/zeebo/xxh3"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// OpenCode 1 gives copies new ids but keeps the original time, model and
// accounting. Only a reply older than its session can be a copy.
type legacyReplies struct {
	originals []uint64
	copies    map[uint64]model.Turn
}

func legacyReplyKey(t *model.Turn) uint64 {
	h := uint64(t.Timestamp.UnixMilli())
	u := &t.Usage
	for _, n := range [...]int64{u.Input, u.Output, u.CacheRead, u.CacheWrite, u.CacheWrite1h, u.Reasoning, u.ContextTokens, u.Unclassified, int64(xxh3.HashString(t.Model)), int64(xxh3.HashString(t.Provider))} {
		h = (h ^ uint64(n)) * 0x9e3779b97f4a7c15
		h ^= h >> 32
	}
	return h
}

func (r *legacyReplies) copied(row *messageRow, t model.Turn) bool {
	if row.started <= 0 || row.created <= 0 {
		return false
	}
	key := legacyReplyKey(&t)
	if row.created >= row.started {
		r.originals = append(r.originals, key)
		return false
	}
	if r.copies == nil {
		r.copies = make(map[uint64]model.Turn)
	}
	if previous, ok := r.copies[key]; !ok || t.Key < previous.Key {
		r.copies[key] = t
	}
	return true
}

func (r *legacyReplies) orphans(current map[string]*model.Turn, emit func(model.Turn)) {
	if len(r.copies) == 0 {
		return
	}
	for _, t := range current {
		if t != nil {
			delete(r.copies, legacyReplyKey(t))
		}
	}
	for _, k := range r.originals {
		delete(r.copies, k)
	}
	for _, t := range r.copies {
		t.Coverage = &model.Coverage{Copy: true}
		emit(t)
	}
}

// A v2 fork names the last message it copied (or the first one it did not).
// If the parent is gone, sibling forks can still agree on a pre-fork row
type messageFork struct {
	parent            string
	started, boundary int64
	through, missing  bool
}

type messageOrigin struct {
	session           string
	sequence, created int64
}

type messageForks struct {
	sessions  map[string]messageFork
	originals map[messageOrigin]*model.Turn
	copied    map[string]bool
}

func readMessageForks(db *sqlite.Conn, sessions string) (messageForks, error) {
	var f messageForks
	cols, err := messageNames(db, sessions)
	if err != nil || !cols["fork_session_id"] || !cols["fork_boundary"] || !cols["time_created"] {
		return f, err
	}
	cols, err = messageNames(db, "session_message")
	if err != nil || !cols["seq"] {
		return f, err
	}
	query := `SELECT f.id,f.fork_session_id,f.time_created,b.seq,json_extract(f.fork_boundary,'$.type')
        FROM ` + sessions + ` f LEFT JOIN session_message b
        ON b.session_id=f.fork_session_id
           AND b.id=json_extract(CASE WHEN json_valid(f.fork_boundary) THEN f.fork_boundary END,'$.messageID')
        WHERE f.fork_session_id IS NOT NULL AND json_valid(f.fork_boundary)
          AND json_type(f.fork_boundary,'$.messageID')='text'`
	err = sqlitex.ExecuteTransient(db, query, &sqlitex.ExecOptions{ResultFunc: func(s *sqlite.Stmt) error {
		kind := s.ColumnText(4)
		if kind != "before" && kind != "through" {
			return nil
		}
		if f.sessions == nil {
			f.sessions = map[string]messageFork{}
			f.originals = map[messageOrigin]*model.Turn{}
			f.copied = map[string]bool{}
		}
		child, parent := messageText(s, 0), messageText(s, 1)
		if _, ok := f.sessions[parent]; !ok {
			f.sessions[parent] = messageFork{}
		}
		f.sessions[child] = messageFork{parent, s.ColumnInt64(2), s.ColumnInt64(3), kind == "through", s.ColumnType(3) == sqlite.TypeNull}
		return nil
	}})
	return f, err
}

func (branch messageFork) copied(row *messageRow) bool {
	if branch.parent == "" || row.created <= 0 || row.created >= branch.started {
		return false
	}
	return branch.missing || row.seq < branch.boundary || row.seq == branch.boundary && branch.through
}

func (f *messageForks) record(row *messageRow, turn *model.Turn) {
	if !row.hasSeq {
		return
	}
	session := row.session
	branch, ok := f.sessions[session]
	if !ok {
		return
	}
	for depth := 0; branch.copied(row); depth++ {
		if depth >= len(f.sessions) {
			return
		}
		session = branch.parent
		branch = f.sessions[session]
	}
	if session != row.session {
		turn.Coverage = &model.Coverage{Copy: true}
	}
	origin := messageOrigin{session, row.seq, row.created}
	if prev := f.originals[origin]; prev != nil {
		if prev.Usage != turn.Usage || prev.Model != turn.Model || prev.Provider != turn.Provider || prev.Key == turn.Key {
			return
		}
		if session != row.session {
			f.copied[turn.Key] = true
			return
		}
		if prev.SessionID != session {
			f.copied[prev.Key] = true
		}
	}
	f.originals[origin] = turn
}
