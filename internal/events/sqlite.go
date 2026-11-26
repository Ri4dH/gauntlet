package events

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

const schema = `
CREATE TABLE IF NOT EXISTS events (
  seq        INTEGER PRIMARY KEY AUTOINCREMENT,
  id         TEXT NOT NULL UNIQUE,
  type       TEXT NOT NULL,
  ts         TEXT NOT NULL,
  season_id  TEXT NOT NULL,
  generation INT  NOT NULL,
  round      INT  NOT NULL,
  actor      TEXT NOT NULL,
  payload    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_season ON events(season_id, seq);
`

// SQLiteStore is the SQLite-backed Store. Exactly one writer goroutine
// serializes appends; reads use a separate connection pool.
type SQLiteStore struct {
	db      *sql.DB
	reqs    chan appendReq
	notify  *notifier
	closeMu sync.Mutex
	closed  bool
	done    chan struct{}
	now     func() time.Time
}

type appendReq struct {
	ctx  context.Context
	evs  []Event
	resp chan appendResp
}

type appendResp struct {
	evs []Event
	err error
}

// OpenSQLite opens (creating if needed) the event store at path.
func OpenSQLite(path string) (*SQLiteStore, error) {
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open event store %s: %w", path, err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("create event schema: %w", err)
	}
	s := &SQLiteStore{
		db:     db,
		reqs:   make(chan appendReq),
		notify: newNotifier(),
		done:   make(chan struct{}),
		now:    time.Now,
	}
	go s.writer()
	return s, nil
}

// writer is the single goroutine allowed to insert events.
func (s *SQLiteStore) writer() {
	defer close(s.done)
	for req := range s.reqs {
		evs, err := s.insert(req.ctx, req.evs)
		if err == nil {
			s.notify.Broadcast()
		}
		req.resp <- appendResp{evs: evs, err: err}
	}
}

func (s *SQLiteStore) insert(ctx context.Context, in []Event) ([]Event, error) {
	evs, err := prepare(in, s.now())
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin append: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO events
		(id, type, ts, season_id, generation, round, actor, payload) VALUES (?,?,?,?,?,?,?,?)`)
	if err != nil {
		return nil, fmt.Errorf("prepare append: %w", err)
	}
	defer stmt.Close()
	for i := range evs {
		e := &evs[i]
		res, err := stmt.ExecContext(ctx, e.ID, e.Type, e.TS.Format(time.RFC3339Nano),
			e.SeasonID, e.Generation, e.Round, e.Actor, string(e.Payload))
		if err != nil {
			return nil, fmt.Errorf("append %s: %w", e.Type, err)
		}
		if e.Seq, err = res.LastInsertId(); err != nil {
			return nil, fmt.Errorf("append %s: %w", e.Type, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit append: %w", err)
	}
	return evs, nil
}

// Append implements Store.
func (s *SQLiteStore) Append(ctx context.Context, evs ...Event) ([]Event, error) {
	if len(evs) == 0 {
		return nil, nil
	}
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil, ErrClosed
	}
	resp := make(chan appendResp, 1)
	// Sending while holding closeMu guarantees Close cannot close reqs under us.
	select {
	case s.reqs <- appendReq{ctx: ctx, evs: evs, resp: resp}:
	case <-ctx.Done():
		s.closeMu.Unlock()
		return nil, ctx.Err()
	}
	s.closeMu.Unlock()
	r := <-resp
	return r.evs, r.err
}

// ReadFrom implements Store.
func (s *SQLiteStore) ReadFrom(ctx context.Context, from int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 10000 {
		limit = 10000
	}
	rows, err := s.db.QueryContext(ctx, `SELECT seq, id, type, ts, season_id, generation, round, actor, payload
		FROM events WHERE seq >= ? ORDER BY seq LIMIT ?`, from, limit)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

func scanEvents(rows *sql.Rows) ([]Event, error) {
	var out []Event
	for rows.Next() {
		var e Event
		var ts, payload string
		if err := rows.Scan(&e.Seq, &e.ID, &e.Type, &ts, &e.SeasonID, &e.Generation, &e.Round, &e.Actor, &payload); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		t, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return nil, fmt.Errorf("event %d: bad timestamp: %w", e.Seq, err)
		}
		e.TS = t
		e.Payload = []byte(payload)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return out, nil
}

// Subscribe implements Store.
func (s *SQLiteStore) Subscribe(ctx context.Context, from int64) <-chan Event {
	return subscribe(ctx, from, s.notify, s.ReadFrom)
}

// Hash implements Store.
func (s *SQLiteStore) Hash(ctx context.Context, seasonID string) (string, error) {
	h := NewHasher()
	cursor := int64(1)
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT seq, id, type, ts, season_id, generation, round, actor, payload
			FROM events WHERE season_id = ? AND seq >= ? ORDER BY seq LIMIT 1000`, seasonID, cursor)
		if err != nil {
			return "", fmt.Errorf("hash events: %w", err)
		}
		evs, err := scanEvents(rows)
		rows.Close()
		if err != nil {
			return "", err
		}
		for _, e := range evs {
			if err := h.Add(e); err != nil {
				return "", err
			}
			cursor = e.Seq + 1
		}
		if len(evs) < 1000 {
			return h.Sum(), nil
		}
	}
}

// LastSeq implements Store.
func (s *SQLiteStore) LastSeq(ctx context.Context) (int64, error) {
	var seq sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM events`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("last seq: %w", err)
	}
	return seq.Int64, nil
}

// Close implements Store. It waits for the writer to drain.
func (s *SQLiteStore) Close() error {
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	close(s.reqs)
	s.closeMu.Unlock()
	<-s.done
	s.notify.Close()
	if err := s.db.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
		return fmt.Errorf("close event store: %w", err)
	}
	return nil
}
