// Package store keeps docket's tasks in one SQLite database per machine.
// Many short-lived docket processes share it, so every change is one
// immediate transaction: the database is the lock.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/DnzzL/herdr-docket/internal/task"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when no task has the given id.
var ErrNotFound = errors.New("store: no such task")

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS tasks (
	id      TEXT PRIMARY KEY,
	repo    TEXT NOT NULL,
	seq     INTEGER NOT NULL,          -- creation order, across prefixes
	data    TEXT NOT NULL              -- the task as JSON
);
CREATE INDEX IF NOT EXISTS tasks_repo ON tasks(repo, seq);
CREATE TABLE IF NOT EXISTS counters (
	prefix  TEXT PRIMARY KEY,
	n       INTEGER NOT NULL
);`

// Open opens (and creates if needed) the database at path.
func Open(ctx context.Context, path string) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %v", path, err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %v", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Tx is one transaction's view of the tasks.
type Tx struct {
	tx  *sql.Tx
	ctx context.Context
	now string
}

// Do runs fn in one immediate transaction and commits when fn returns nil.
func (s *Store) Do(ctx context.Context, fn func(*Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %v", err)
	}
	defer tx.Rollback()
	if err := fn(&Tx{tx: tx, ctx: ctx, now: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %v", err)
	}
	return nil
}

// Add gives t the next id for prefix and saves it.
func (x *Tx) Add(prefix string, t task.Task) (task.Task, error) {
	var n int
	err := x.tx.QueryRowContext(x.ctx,
		`INSERT INTO counters(prefix, n) VALUES(?, 1)
		 ON CONFLICT(prefix) DO UPDATE SET n = n + 1 RETURNING n`, prefix).Scan(&n)
	if err != nil {
		return t, fmt.Errorf("store: next id: %v", err)
	}
	var seq int
	if err := x.tx.QueryRowContext(x.ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM tasks`).Scan(&seq); err != nil {
		return t, fmt.Errorf("store: seq: %v", err)
	}
	t.ID = fmt.Sprintf("%s-%d", prefix, n)
	t.Created, t.Updated = x.now, x.now
	data, err := json.Marshal(t)
	if err != nil {
		return t, err
	}
	if _, err := x.tx.ExecContext(x.ctx, `INSERT INTO tasks(id, repo, seq, data) VALUES(?, ?, ?, ?)`,
		t.ID, t.Repo, seq, data); err != nil {
		return t, fmt.Errorf("store: insert: %v", err)
	}
	return t, nil
}

// Get returns the task with id, or ErrNotFound.
func (x *Tx) Get(id string) (task.Task, error) {
	var data []byte
	err := x.tx.QueryRowContext(x.ctx, `SELECT data FROM tasks WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return task.Task{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return task.Task{}, fmt.Errorf("store: get %s: %v", id, err)
	}
	var t task.Task
	if err := json.Unmarshal(data, &t); err != nil {
		return task.Task{}, fmt.Errorf("store: decode %s: %v", id, err)
	}
	return t, nil
}

// Put saves t over the task with its id.
func (x *Tx) Put(t task.Task) error {
	t.Updated = x.now
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	res, err := x.tx.ExecContext(x.ctx, `UPDATE tasks SET data = ? WHERE id = ?`, data, t.ID)
	if err != nil {
		return fmt.Errorf("store: put %s: %v", t.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, t.ID)
	}
	return nil
}

// List returns the tasks of repo ("" for every repo) in creation order.
func (x *Tx) List(repo string) ([]task.Task, error) {
	rows, err := x.tx.QueryContext(x.ctx,
		`SELECT data FROM tasks WHERE ? = '' OR repo = ? ORDER BY seq`, repo, repo)
	if err != nil {
		return nil, fmt.Errorf("store: list: %v", err)
	}
	defer rows.Close()
	var out []task.Task
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("store: list: %v", err)
		}
		var t task.Task
		if err := json.Unmarshal(data, &t); err != nil {
			return nil, fmt.Errorf("store: decode: %v", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
