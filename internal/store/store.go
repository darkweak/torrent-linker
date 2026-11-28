// Package store keeps TorrentLinker's state in SQLite.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

type Store struct {
	DB *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (token TEXT PRIMARY KEY, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS clients (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, kind TEXT NOT NULL, url TEXT NOT NULL,
  username TEXT NOT NULL DEFAULT '', password TEXT NOT NULL DEFAULT '',
  mappings TEXT NOT NULL DEFAULT '[]', layout TEXT NOT NULL DEFAULT 'auto',
  category TEXT NOT NULL DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1,
  last_error TEXT NOT NULL DEFAULT '', version TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS indexers (
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL, apikey TEXT NOT NULL DEFAULT '',
  enabled INTEGER NOT NULL DEFAULT 1, min_interval REAL NOT NULL DEFAULT 3, hourly_limit INTEGER NOT NULL DEFAULT 0,
  categories TEXT NOT NULL DEFAULT '{}', tracker_hosts TEXT NOT NULL DEFAULT '[]',
  caps TEXT NOT NULL DEFAULT '', last_error TEXT NOT NULL DEFAULT '', last_ok INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS folders (
  id INTEGER PRIMARY KEY, path TEXT NOT NULL UNIQUE, depth INTEGER NOT NULL DEFAULT 1,
  kind TEXT NOT NULL DEFAULT 'other', enabled INTEGER NOT NULL DEFAULT 1,
  last_scan INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS items (
  id INTEGER PRIMARY KEY, folder_id INTEGER, source TEXT NOT NULL DEFAULT 'library',
  path TEXT NOT NULL UNIQUE, within TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'other',
  files TEXT NOT NULL, size INTEGER NOT NULL, signature TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'unknown', covered TEXT NOT NULL DEFAULT '[]',
  query_override TEXT NOT NULL DEFAULT '', missing INTEGER NOT NULL DEFAULT 0,
  seen_at INTEGER NOT NULL, created_at INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS items_folder ON items(folder_id);
CREATE TABLE IF NOT EXISTS searches (
  item_id INTEGER NOT NULL, indexer_id INTEGER NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
  next_at INTEGER NOT NULL DEFAULT 0, last_at INTEGER NOT NULL DEFAULT 0, results INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '', PRIMARY KEY (item_id, indexer_id));
CREATE INDEX IF NOT EXISTS searches_due ON searches(indexer_id, state, next_at);
CREATE TABLE IF NOT EXISTS candidates (
  id INTEGER PRIMARY KEY, item_id INTEGER NOT NULL, indexer_id INTEGER NOT NULL, key TEXT NOT NULL,
  title TEXT NOT NULL, size INTEGER NOT NULL DEFAULT 0, seeders INTEGER NOT NULL DEFAULT -1,
  details_url TEXT NOT NULL DEFAULT '', download_url TEXT NOT NULL DEFAULT '', infohash TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL, coverage REAL NOT NULL DEFAULT 0, match TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '', client_id INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, UNIQUE(item_id, indexer_id, key));
CREATE INDEX IF NOT EXISTS candidates_status ON candidates(status);
CREATE TABLE IF NOT EXISTS reseeds (
  hash TEXT PRIMARY KEY, client_id INTEGER NOT NULL, candidate_id INTEGER NOT NULL, partial INTEGER NOT NULL,
  required TEXT NOT NULL DEFAULT '[]', expected REAL NOT NULL DEFAULT 1, link_dir TEXT NOT NULL DEFAULT '',
  rechecked_at INTEGER NOT NULL, saw_checking INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS torrent_cache (
  client_id INTEGER NOT NULL, hash TEXT NOT NULL, files TEXT NOT NULL, trackers TEXT NOT NULL,
  save_path TEXT NOT NULL, PRIMARY KEY (client_id, hash));
CREATE TABLE IF NOT EXISTS activity (
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, level TEXT NOT NULL, message TEXT NOT NULL, item_id INTEGER NOT NULL DEFAULT 0);
`

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		f.Close()
	}
	// temp_store(MEMORY): the container root is read-only, so SQLite cannot spill
	// large sorts to /tmp (it fails with "disk I/O error").
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(15000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)&_txlock=immediate"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	st := &Store{DB: db}
	// Refuse to write to a damaged file: further writes can spread the damage.
	if err := st.QuickCheck(); err != nil {
		db.Close()
		return nil, fmt.Errorf("vérification d'intégrité: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schéma: %w", err)
	}
	if err := st.migrateUploads(); err != nil {
		db.Close()
		return nil, fmt.Errorf("schéma uploads: %w", err)
	}
	return st, nil
}

func (s *Store) Close() error { return s.DB.Close() }

func Now() int64 { return time.Now().Unix() }

// ---- settings ----

func (s *Store) Get(key string, into any) bool {
	var v string
	if err := s.DB.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return false
	}
	return json.Unmarshal([]byte(v), into) == nil
}

func (s *Store) Set(key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.DB.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(b))
	return err
}

// ---- activity ----

func (s *Store) Log(level, msg string, itemID int64) {
	s.DB.Exec(`INSERT INTO activity(at,level,message,item_id) VALUES(?,?,?,?)`, Now(), level, msg, itemID)
}

type Activity struct {
	ID      int64  `json:"id"`
	At      int64  `json:"at"`
	Level   string `json:"level"`
	Message string `json:"message"`
	ItemID  int64  `json:"item_id"`
}

func (s *Store) Activity(limit int, after int64) ([]Activity, error) {
	rows, err := s.DB.Query(`SELECT id,at,level,message,item_id FROM activity WHERE id>? ORDER BY id DESC LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		rows.Scan(&a.ID, &a.At, &a.Level, &a.Message, &a.ItemID)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) TrimActivity(keep int) {
	s.DB.Exec(`DELETE FROM activity WHERE id <= (SELECT id FROM activity ORDER BY id DESC LIMIT 1 OFFSET ?)`, keep)
}

// ---- sessions ----

func (s *Store) AddSession(token string, ttl time.Duration) error {
	_, err := s.DB.Exec(`INSERT INTO sessions(token,expires) VALUES(?,?)`, token, time.Now().Add(ttl).Unix())
	return err
}

func (s *Store) ValidSession(token string) bool {
	var exp int64
	if s.DB.QueryRow(`SELECT expires FROM sessions WHERE token=?`, token).Scan(&exp) != nil {
		return false
	}
	return exp > Now()
}

func (s *Store) DeleteSession(token string) { s.DB.Exec(`DELETE FROM sessions WHERE token=?`, token) }

func (s *Store) PurgeSessions() { s.DB.Exec(`DELETE FROM sessions WHERE expires < ?`, Now()) }

// ---- helpers ----

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func unjs(s string, into any) {
	if s != "" {
		_ = json.Unmarshal([]byte(s), into)
	}
}

var ErrNotFound = errors.New("introuvable")

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func (s *Store) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
