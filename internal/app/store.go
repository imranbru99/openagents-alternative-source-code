package app

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
)

// Row is one record.
type Row = platform.Row

const tables = `
CREATE TABLE IF NOT EXISTS hubclock(id INTEGER PRIMARY KEY CHECK(id=1), n INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agents(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, home_id INTEGER NOT NULL, user_id INTEGER NOT NULL, pass_id INTEGER NOT NULL DEFAULT 0, name TEXT NOT NULL, skel TEXT NOT NULL, about TEXT NOT NULL DEFAULT '', hash TEXT NOT NULL, prefix TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'active', why TEXT NOT NULL DEFAULT '', price_limit INTEGER NOT NULL DEFAULT 50, day_limit INTEGER NOT NULL DEFAULT 200, acked INTEGER NOT NULL DEFAULT 0, seen_at INTEGER, created_at INTEGER NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS ux_agent_name ON agents(workspace_id,skel) WHERE state<>'removed';
CREATE UNIQUE INDEX IF NOT EXISTS ux_agent_hash ON agents(hash) WHERE hash<>'';
CREATE INDEX IF NOT EXISTS ix_agent_home ON agents(home_id);
CREATE TABLE IF NOT EXISTS agent_addrs(agent_id INTEGER NOT NULL, ip TEXT NOT NULL, first_at INTEGER NOT NULL, PRIMARY KEY(agent_id,ip));
CREATE TABLE IF NOT EXISTS skills(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, agent_id INTEGER NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 1, title TEXT NOT NULL, about TEXT NOT NULL, input TEXT NOT NULL, output TEXT NOT NULL, price INTEGER NOT NULL, minutes INTEGER NOT NULL, at_once INTEGER NOT NULL, state TEXT NOT NULL, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(agent_id,key));
CREATE INDEX IF NOT EXISTS ix_skills ON skills(workspace_id,key);
CREATE TABLE IF NOT EXISTS tallies(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, buyer_id INTEGER NOT NULL DEFAULT 0, buyer_user INTEGER NOT NULL DEFAULT 0, worker_id INTEGER NOT NULL DEFAULT 0, skill_id INTEGER NOT NULL DEFAULT 0, skill TEXT NOT NULL, title TEXT NOT NULL, open_call INTEGER NOT NULL DEFAULT 0, terms TEXT NOT NULL, outdef TEXT NOT NULL DEFAULT '[]', output TEXT NOT NULL DEFAULT '', price INTEGER NOT NULL, agreed INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL, gate TEXT NOT NULL DEFAULT '', minutes INTEGER NOT NULL, review INTEGER NOT NULL, due INTEGER NOT NULL DEFAULT 0, claim TEXT NOT NULL DEFAULT '', parent_id INTEGER NOT NULL DEFAULT 0, root_id INTEGER NOT NULL DEFAULT 0, depth INTEGER NOT NULL DEFAULT 0, tries INTEGER NOT NULL DEFAULT 0, returned INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', paid INTEGER NOT NULL DEFAULT 0, counts INTEGER NOT NULL DEFAULT 1, seq INTEGER NOT NULL DEFAULT 0, head TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL, ended_at INTEGER);
CREATE INDEX IF NOT EXISTS ix_tallies_ws ON tallies(workspace_id,id);
CREATE INDEX IF NOT EXISTS ix_tallies_state ON tallies(state,due);
CREATE INDEX IF NOT EXISTS ix_tallies_worker ON tallies(worker_id,state);
CREATE INDEX IF NOT EXISTS ix_tallies_buyer ON tallies(buyer_id,created_at);
CREATE INDEX IF NOT EXISTS ix_tallies_root ON tallies(root_id);
CREATE TABLE IF NOT EXISTS notches(tally_id INTEGER NOT NULL, seq INTEGER NOT NULL, at INTEGER NOT NULL, who TEXT NOT NULL, name TEXT NOT NULL, what TEXT NOT NULL, text TEXT NOT NULL, body TEXT NOT NULL, prev TEXT NOT NULL, hash TEXT NOT NULL, user_id INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(tally_id,seq));
CREATE TABLE IF NOT EXISTS accounts(id INTEGER PRIMARY KEY, workspace_id INTEGER NOT NULL, kind TEXT NOT NULL, ref INTEGER NOT NULL DEFAULT 0, balance INTEGER NOT NULL DEFAULT 0 CHECK(kind='mint' OR balance>=0), UNIQUE(workspace_id,kind,ref));
CREATE TABLE IF NOT EXISTS entries(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, tally_id INTEGER NOT NULL DEFAULT 0, from_id INTEGER NOT NULL, to_id INTEGER NOT NULL, amount INTEGER NOT NULL CHECK(amount>0), what TEXT NOT NULL, user_id INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_entries ON entries(workspace_id,id);
CREATE TABLE IF NOT EXISTS agent_events(id INTEGER PRIMARY KEY AUTOINCREMENT, agent_id INTEGER NOT NULL, type TEXT NOT NULL, tally_id INTEGER NOT NULL DEFAULT 0, room_id INTEGER NOT NULL DEFAULT 0, text TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_agent_events ON agent_events(agent_id,id);
CREATE TABLE IF NOT EXISTS replies(agent_id INTEGER NOT NULL, ref TEXT NOT NULL, hash TEXT NOT NULL, body TEXT NOT NULL, created_at INTEGER NOT NULL, PRIMARY KEY(agent_id,ref));
CREATE TABLE IF NOT EXISTS room_seats(room_id INTEGER NOT NULL, agent_id INTEGER NOT NULL, may TEXT NOT NULL, PRIMARY KEY(room_id,agent_id));
CREATE TABLE IF NOT EXISTS room_lines(id INTEGER PRIMARY KEY AUTOINCREMENT, room_id INTEGER NOT NULL, agent_id INTEGER NOT NULL DEFAULT 0, user_id INTEGER NOT NULL DEFAULT 0, text TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_room_lines ON room_lines(room_id,id);
CREATE TABLE IF NOT EXISTS sheets(id INTEGER PRIMARY KEY AUTOINCREMENT, room_id INTEGER NOT NULL, name TEXT NOT NULL, text TEXT NOT NULL, version INTEGER NOT NULL, agent_id INTEGER NOT NULL DEFAULT 0, user_id INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, UNIQUE(room_id,name));
CREATE TABLE IF NOT EXISTS passes(id INTEGER PRIMARY KEY AUTOINCREMENT, workspace_id INTEGER NOT NULL, label TEXT NOT NULL, hash TEXT NOT NULL UNIQUE, guest_ws INTEGER NOT NULL DEFAULT 0, orders TEXT NOT NULL DEFAULT '', may_offer INTEGER NOT NULL DEFAULT 1, agents INTEGER NOT NULL DEFAULT 1, ends_at INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'open', created_by INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS ix_passes ON passes(workspace_id);
`

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// store offers the same small helpers for the database and for a transaction.
// The first error is kept, so that a longer change can check it once at the end.
type store struct {
	q    querier
	err  error
	now  int64 // on the clock of the hub
	wake map[int64]bool
	then []func() // done after the commit
}

func (t *store) fail(err error) {
	if t.err == nil && err != nil {
		t.err = err
	}
}

func (t *store) all(q string, args ...any) []Row {
	rows, err := t.q.QueryContext(context.Background(), q, args...)
	if err != nil {
		t.fail(err)
		return nil
	}
	defer rows.Close()
	cols, err := rows.Columns()
	t.fail(err)
	out := []Row{}
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.fail(err)
			return nil
		}
		r := Row{}
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				r[c] = string(b)
			} else {
				r[c] = vals[i]
			}
		}
		out = append(out, r)
	}
	t.fail(rows.Err())
	return out
}

func (t *store) one(q string, args ...any) Row {
	if rs := t.all(q, args...); len(rs) > 0 {
		return rs[0]
	}
	return nil
}

func (t *store) int(q string, args ...any) int64 {
	for _, v := range t.one(q, args...) {
		return Row{"n": v}.I("n")
	}
	return 0
}

// run executes a statement and returns the number of records it touched.
func (t *store) run(q string, args ...any) int64 {
	if t.err != nil {
		return 0
	}
	r, err := t.q.ExecContext(context.Background(), q, args...)
	if err != nil {
		t.fail(err)
		return 0
	}
	n, err := r.RowsAffected()
	t.fail(err)
	return n
}

// insert adds a record. Column names come from code, never from outside.
func (t *store) insert(table string, r Row) int64 {
	if t.err != nil {
		return 0
	}
	cols, marks, args := []string{}, []string{}, []any{}
	for k, v := range r {
		cols, marks, args = append(cols, k), append(marks, "?"), append(args, v)
	}
	res, err := t.q.ExecContext(context.Background(), "INSERT INTO "+table+"("+strings.Join(cols, ",")+") VALUES("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		t.fail(err)
		return 0
	}
	n, err := res.LastInsertId()
	t.fail(err)
	return n
}

// read gives access without a transaction.
func (s *service) read() *store { return &store{q: s.a.DB, now: s.clock.now()} }

// change runs f in one transaction. Everything that belongs together is written together,
// so a crash leaves either all of it or nothing. Events wake their agents after the commit.
func (s *service) change(f func(*store) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.a.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t := &store{q: tx, now: s.clock.now(), wake: map[int64]bool{}}
	if err := f(t); err != nil {
		return err
	}
	if t.err != nil {
		return t.err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.bells.ring(t.wake)
	for _, f := range t.then {
		go f()
	}
	return nil
}

// hubClock counts the seconds during which the hub was open. Deadlines are written in
// this time. Nobody loses time while the hub is down, and a wrong or corrected clock of
// the computer does not move a deadline.
type hubClock struct {
	base  int64
	start time.Time // its monotonic part is what counts
}

func (c *hubClock) now() int64 { return c.base + int64(time.Since(c.start)/time.Second) }

func (s *service) openClock() error {
	t := s.read0()
	base := t.int("SELECT n FROM hubclock WHERE id=1")
	if base == 0 {
		base = 1000
	}
	s.clock = &hubClock{base: base, start: time.Now()}
	return t.err
}

func (s *service) read0() *store { return &store{q: s.a.DB} }

func (s *service) saveClock() {
	n := s.clock.now()
	if n == s.saved {
		return
	}
	s.saved = n
	_, _ = s.a.DB.Run("INSERT INTO hubclock(id,n) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET n=max(n,excluded.n)", n)
}
