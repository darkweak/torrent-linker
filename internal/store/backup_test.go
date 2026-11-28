package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupRotationAndRestore(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	bdir := filepath.Join(dir, "backups")
	// pre-existing older snapshots, to exercise pruning
	for _, ts := range []string{"20200101-000000", "20200102-000000", "20200103-000000"} {
		os.MkdirAll(bdir, 0o700)
		os.WriteFile(filepath.Join(bdir, backupPrefix+ts+backupSuffix), nil, 0o600)
	}
	name, err := st.Backup(bdir, 2)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := Backups(bdir)
	if len(list) != 2 || list[0] != name || filepath.Base(list[1]) != backupPrefix+"20200103-000000"+backupSuffix {
		t.Fatalf("rotation: %v", list)
	}
	if fi, _ := os.Stat(name); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	if d := time.Since(LastBackup(bdir)); d < 0 || d > time.Minute {
		t.Fatalf("LastBackup off by %v", d)
	}
	restored, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var v string
	if !restored.Get("k", &v) || v != "v" {
		t.Fatalf("restored value %q", v)
	}
}

func TestOpenRefusesCorruptDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		st.Log("info", "padding padding padding padding padding padding", 0)
	}
	st.Close() // checkpoints the WAL into the main file

	b, err := os.ReadFile(path)
	if err != nil || len(b) < 3*4096 {
		t.Fatalf("db too small to corrupt: %d %v", len(b), err)
	}
	for i := len(b) - 2*4096; i < len(b); i++ { // trash the last pages (activity rows), keep the schema
		b[i] = 0xA5
	}
	os.WriteFile(path, b, 0o600)

	if st, err := Open(path); err == nil {
		st.Close()
		t.Fatal("corrupt database opened without error")
	} else if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("expected quick_check to report corruption, got %v", err)
	}
}
