package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

const (
	backupPrefix = "torrentlinker-"
	backupSuffix = ".db"
	backupLayout = "20060102-150405"
)

// ErrCorrupt is returned when SQLite's quick_check reports damage.
var ErrCorrupt = errors.New("base de données endommagée")

// QuickCheck runs PRAGMA quick_check and returns ErrCorrupt with SQLite's
// findings when the database is not sound.
func (s *Store) QuickCheck() error {
	msgs, err := s.quickCheck()
	if errors.Is(err, sqlite3.CORRUPT) || errors.Is(err, sqlite3.NOTADB) {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if err != nil {
		return err
	}
	if len(msgs) == 1 && msgs[0] == "ok" {
		return nil
	}
	if len(msgs) > 5 {
		msgs = append(msgs[:5], "…")
	}
	return fmt.Errorf("%w: %s", ErrCorrupt, strings.Join(msgs, "; "))
}

func (s *Store) quickCheck() ([]string, error) {
	rows, err := s.DB.Query(`PRAGMA quick_check`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

// Backup verifies the database, writes a consistent snapshot into dir with
// VACUUM INTO (safe while the app runs), then keeps only the newest keep
// snapshots. A database that fails the check is never backed up, so a damaged
// file cannot push good snapshots out of the rotation.
func (s *Store) Backup(dir string, keep int) (string, error) {
	if err := s.QuickCheck(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(dir, backupPrefix+time.Now().Format(backupLayout)+backupSuffix)
	tmp := name + ".tmp"
	// VACUUM INTO accepts an existing empty file: creating it first sets mode 0600.
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	f.Close()
	if _, err := s.DB.Exec(`VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("VACUUM INTO: %w", err)
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if keep > 0 {
		old, _ := Backups(dir)
		for i := keep; i < len(old); i++ {
			os.Remove(old[i])
		}
	}
	return name, nil
}

// Backups lists the snapshots in dir, newest first.
func Backups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, backupSuffix) {
			out = append(out, filepath.Join(dir, n))
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out))) // timestamped names sort chronologically
	return out, nil
}

// LastBackup returns the time of the newest snapshot in dir, or the zero time.
func LastBackup(dir string) time.Time {
	list, _ := Backups(dir)
	if len(list) == 0 {
		return time.Time{}
	}
	ts := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(list[0]), backupPrefix), backupSuffix)
	t, _ := time.ParseInLocation(backupLayout, ts, time.Local)
	return t
}
