// Package store manages the per-site SQLite databases (SPEC §4).
//
// Every site gets its own database file <data_dir>/<site_id>.db. Databases are opened
// lazily on first use. Every connection runs with WAL, synchronous=NORMAL,
// foreign_keys=ON, busy_timeout=5000 and secure_delete=ON (SPEC §2.5).
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver with FTS5 (no CGO)
)

//go:embed schema_v1.sql
var schemaV1 string

//go:embed schema_ext_v1.sql
var schemaExtV1 string

//go:embed schema_ext_v2.sql
var schemaExtV2 string

//go:embed schema_ext_v3.sql
var schemaExtV3 string

//go:embed schema_ext_v4.sql
var schemaExtV4 string

// migrations are applied in order; PRAGMA user_version records the last one applied.
var migrations = []string{schemaV1, schemaExtV1, schemaExtV2, schemaExtV3, schemaExtV4}

// Pragmas applied to every connection (SPEC §4, §2.5).
var Pragmas = []string{
	"journal_mode(WAL)",
	"synchronous(NORMAL)",
	"foreign_keys(ON)",
	"busy_timeout(5000)",
	"secure_delete(ON)",
}

// DB wraps a site database.
type DB struct {
	*sql.DB
	Path   string
	SiteID string
}

// DSN builds the modernc.org/sqlite DSN that applies Pragmas on every new connection
// and opens write transactions with BEGIN IMMEDIATE to avoid lock upgrade deadlocks.
func DSN(path string) string {
	q := url.Values{}
	for _, p := range Pragmas {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	return "file:" + path + "?" + q.Encode()
}

// Open opens (creating if needed) a database file and migrates it to the latest schema.
func Open(ctx context.Context, path, siteID string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	// Pre-create with 0600 before SQLite opens it so that SQLite's -wal and -shm
	// sidecar files inherit 0600 instead of the process umask (e.g. 0644).
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		_ = f.Close()
	}
	_ = os.Chmod(path, 0o600)
	sdb, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		return nil, err
	}
	// A small pool per site: WAL allows concurrent readers, writers serialize on the
	// database lock with busy_timeout.
	sdb.SetMaxOpenConns(8)
	sdb.SetMaxIdleConns(2)
	sdb.SetConnMaxIdleTime(5 * time.Minute)
	db := &DB{DB: sdb, Path: path, SiteID: siteID}
	if err := db.migrate(ctx); err != nil {
		sdb.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	chmodDBFiles(path)
	return db, nil
}

func chmodDBFiles(path string) {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
}

func (db *DB) migrate(ctx context.Context) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	for i := v; i < len(migrations); i++ {
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Tx is a write transaction.
type Tx = sql.Tx

// Tx runs fn in a write transaction (BEGIN IMMEDIATE).
func (db *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// CheckpointTruncate runs PRAGMA wal_checkpoint(TRUNCATE) so that overwritten pages
// (for example scrubbed PII) do not linger in the -wal file.
func (db *DB) CheckpointTruncate(ctx context.Context) error {
	_, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	chmodDBFiles(db.Path)
	return err
}

// GetKV reads a kv entry; ok is false when missing.
func (db *DB) GetKV(ctx context.Context, k string) (v string, ok bool, err error) {
	err = db.QueryRowContext(ctx, "SELECT v FROM kv WHERE k = ?", k).Scan(&v)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return v, err == nil, err
}

// SetKV upserts a kv entry.
func (db *DB) SetKV(ctx context.Context, k, v string) error {
	_, err := db.ExecContext(ctx,
		"INSERT INTO kv(k, v, updated_at) VALUES(?, ?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v, updated_at = excluded.updated_at",
		k, v, time.Now().Unix())
	return err
}

// Manager lazily opens one database per site and shares them process-wide.
type Manager struct {
	dir string
	mu  sync.Mutex
	dbs map[string]*DB
}

// NewManager creates a manager rooted at dataDir.
func NewManager(dataDir string) *Manager {
	return &Manager{dir: dataDir, dbs: map[string]*DB{}}
}

// PathFor returns the database path of a site.
func (m *Manager) PathFor(siteID string) string {
	return filepath.Join(m.dir, siteID+".db")
}

// Get returns the database of a site, opening it on first use.
func (m *Manager) Get(ctx context.Context, siteID string) (*DB, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if db, ok := m.dbs[siteID]; ok {
		return db, nil
	}
	db, err := Open(ctx, m.PathFor(siteID), siteID)
	if err != nil {
		return nil, err
	}
	m.dbs[siteID] = db
	return db, nil
}

// Close closes all open databases.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var first error
	for id, db := range m.dbs {
		if err := db.Close(); err != nil && first == nil {
			first = err
		}
		delete(m.dbs, id)
	}
	return first
}

// Now returns the current Unix time; replaced in tests.
var Now = func() int64 { return time.Now().Unix() }
