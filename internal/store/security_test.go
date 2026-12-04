package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestDBFilesHave0600PermissionsAndTxRollsBackOnPanic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sec.db")
	db, err := Open(context.Background(), p, "sec")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetKV(context.Background(), "k", "v"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p, p + "-wal", p + "-shm"} {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s permissions = %04o, want 0600", filepath.Base(f), perm)
		}
	}

	// Panic inside DB.Tx must roll back instead of leaving BEGIN IMMEDIATE locked.
	func() {
		defer func() { _ = recover() }()
		_ = db.Tx(context.Background(), func(tx *sql.Tx) error {
			_, _ = tx.Exec(`INSERT INTO kv(k, v, updated_at) VALUES('p', '1', 1)`)
			panic("boom")
		})
	}()
	// Subsequent write must succeed without SQLITE_BUSY and 'p' must not be committed.
	if err := db.SetKV(context.Background(), "after", "ok"); err != nil {
		t.Fatalf("write after recovered tx panic failed: %v", err)
	}
	if _, ok, _ := db.GetKV(context.Background(), "p"); ok {
		t.Fatal("panicked transaction was not rolled back")
	}
}
