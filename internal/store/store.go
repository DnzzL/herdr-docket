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
	"strings"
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
CREATE TABLE IF NOT EXISTS pilots (
	repo    TEXT PRIMARY KEY,
	data    TEXT NOT NULL              -- the pilot as JSON
);
CREATE TABLE IF NOT EXISTS settings (
	scope   TEXT NOT NULL,             -- "" everywhere, else a repo
	key     TEXT NOT NULL,
	value   TEXT NOT NULL,
	PRIMARY KEY (scope, key)
);
CREATE TABLE IF NOT EXISTS events (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	repo    TEXT NOT NULL,
	data    TEXT NOT NULL              -- the event as JSON
);
CREATE INDEX IF NOT EXISTS events_repo ON events(repo, id);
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
	return t.Upgrade(), nil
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
		out = append(out, t.Upgrade())
	}
	return out, rows.Err()
}

// PilotKey is the key of the pilot of repo in space: the repo itself when no
// space, else the repo and the space split by a NUL.
func PilotKey(repo, space string) string {
	if space == "" {
		return repo
	}
	return repo + "\x00" + space
}

// SplitPilotKey undoes PilotKey.
func SplitPilotKey(key string) (repo, space string) {
	repo, space, _ = strings.Cut(key, "\x00")
	return repo, space
}

// Pilot returns the autopilot under key (see PilotKey); one never set is off.
func (x *Tx) Pilot(repo string) (task.Pilot, error) {
	var data []byte
	err := x.tx.QueryRowContext(x.ctx, `SELECT data FROM pilots WHERE repo = ?`, repo).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return task.Pilot{}, nil
	}
	if err != nil {
		return task.Pilot{}, fmt.Errorf("store: pilot %s: %v", repo, err)
	}
	var p task.Pilot
	if err := json.Unmarshal(data, &p); err != nil {
		return task.Pilot{}, fmt.Errorf("store: decode pilot %s: %v", repo, err)
	}
	return p, nil
}

func (x *Tx) PutPilot(repo string, p task.Pilot) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = x.tx.ExecContext(x.ctx,
		`INSERT INTO pilots(repo, data) VALUES(?, ?) ON CONFLICT(repo) DO UPDATE SET data = excluded.data`, repo, data)
	if err != nil {
		return fmt.Errorf("store: put pilot %s: %v", repo, err)
	}
	return nil
}

// AllPilots returns every repo that has a pilot record: its captains, on or off.
func (x *Tx) AllPilots() (map[string]task.Pilot, error) {
	rows, err := x.tx.QueryContext(x.ctx, `SELECT repo, data FROM pilots`)
	if err != nil {
		return nil, fmt.Errorf("store: pilots: %v", err)
	}
	defer rows.Close()
	out := map[string]task.Pilot{}
	for rows.Next() {
		var repo string
		var data []byte
		if err := rows.Scan(&repo, &data); err != nil {
			return nil, err
		}
		var p task.Pilot
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("store: decode pilot %s: %v", repo, err)
		}
		out[repo] = p
	}
	return out, rows.Err()
}

// Pilots returns every repo whose autopilot is on.
func (x *Tx) Pilots() (map[string]task.Pilot, error) {
	all, err := x.AllPilots()
	for repo, p := range all {
		if !p.On {
			delete(all, repo)
		}
	}
	return all, err
}

// Now is the transaction's clock, in RFC 3339.
func (x *Tx) Now() string { return x.now }

// Settings returns every setting changed from docket settings, by scope.
func (x *Tx) Settings() (map[string]map[string]string, error) {
	rows, err := x.tx.QueryContext(x.ctx, `SELECT scope, key, value FROM settings`)
	if err != nil {
		return nil, fmt.Errorf("store: settings: %v", err)
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var scope, k, v string
		if err := rows.Scan(&scope, &k, &v); err != nil {
			return nil, err
		}
		if out[scope] == nil {
			out[scope] = map[string]string{}
		}
		out[scope][k] = v
	}
	return out, rows.Err()
}

func (x *Tx) SetSetting(scope, k, v string) error {
	_, err := x.tx.ExecContext(x.ctx,
		`INSERT INTO settings(scope, key, value) VALUES(?, ?, ?) ON CONFLICT(scope, key) DO UPDATE SET value = excluded.value`, scope, k, v)
	return err
}

func (x *Tx) UnsetSetting(scope, k string) error {
	_, err := x.tx.ExecContext(x.ctx, `DELETE FROM settings WHERE scope = ? AND key = ?`, scope, k)
	return err
}

// AddEvent appends a transition to its repo's stream.
func (x *Tx) AddEvent(e task.Event) error {
	e.At = x.now
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := x.tx.ExecContext(x.ctx, `INSERT INTO events(repo, data) VALUES(?, ?)`, e.Repo, data); err != nil {
		return fmt.Errorf("store: add event: %v", err)
	}
	// keep each repo's last EventsKept: a stream to follow, not a history
	_, err = x.tx.ExecContext(x.ctx, `DELETE FROM events WHERE repo = ? AND id NOT IN
		(SELECT id FROM events WHERE repo = ? ORDER BY id DESC LIMIT ?)`, e.Repo, e.Repo, EventsKept)
	return err
}

// EventsKept is how many events each repo's stream keeps.
const EventsKept = 500

// LastEvent is the id of repo's newest event, 0 when it has none.
func (x *Tx) LastEvent(repo string) (int, error) {
	var id int
	err := x.tx.QueryRowContext(x.ctx, `SELECT COALESCE(MAX(id), 0) FROM events WHERE repo = ?`, repo).Scan(&id)
	return id, err
}

// Events returns the events of repo ("" for every repo) after id, oldest first.
func (x *Tx) Events(repo string, after int) ([]task.Event, error) {
	rows, err := x.tx.QueryContext(x.ctx,
		`SELECT id, data FROM events WHERE id > ? AND (? = '' OR repo = ?) ORDER BY id`, after, repo, repo)
	if err != nil {
		return nil, fmt.Errorf("store: events: %v", err)
	}
	defer rows.Close()
	var out []task.Event
	for rows.Next() {
		var e task.Event
		var data []byte
		if err := rows.Scan(&e.ID, &data); err != nil {
			return nil, err
		}
		id := e.ID
		if err := json.Unmarshal(data, &e); err != nil {
			return nil, fmt.Errorf("store: decode event: %v", err)
		}
		e.ID = id
		out = append(out, e)
	}
	return out, rows.Err()
}
