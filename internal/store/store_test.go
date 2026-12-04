package store

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

func openTest(t *testing.T) *DB {
	t.Helper()
	db, err := Open(context.Background(), filepath.Join(t.TempDir(), "t.db"), "t")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestPragmasOnEveryConnection(t *testing.T) {
	db := openTest(t)
	ctx := context.Background()
	// Force several distinct connections.
	var conns []any
	for i := 0; i < 4; i++ {
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var sd, fk, bt int
		var jm string
		c.QueryRowContext(ctx, "PRAGMA secure_delete").Scan(&sd)
		c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk)
		c.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&bt)
		c.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&jm)
		if sd != 1 || fk != 1 || bt != 5000 || jm != "wal" {
			t.Fatalf("conn %d: secure_delete=%d foreign_keys=%d busy_timeout=%d journal_mode=%s", i, sd, fk, bt, jm)
		}
	}
	_ = conns
}

func insertResource(t *testing.T, db *DB, path, title, body, status string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO resources(path, canonical_url, title, summary, markdown_body, estimated_tokens, html_bytes, md_bytes, content_hash, etag, render_status, updated_at)
		VALUES(?, ?, ?, '', ?, 1, 1, 1, 'h', 'e', ?, 0)`, path, "https://x"+path, title, body, status)
	if err != nil {
		t.Fatal(err)
	}
}

func search(t *testing.T, db *DB, q string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT r.path FROM resources_fts f JOIN resources r ON r.id = f.rowid WHERE resources_fts MATCH ? ORDER BY r.path`, q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		rows.Scan(&p)
		out = append(out, p)
	}
	return out
}

// SPEC §8.2: FTS5 search must survive a forced VACUUM on a populated database.
func TestFTSSurvivesVacuum(t *testing.T) {
	db := openTest(t)
	for i := 0; i < 300; i++ {
		insertResource(t, db, fmt.Sprintf("/p/%03d", i), fmt.Sprintf("page %d", i), fmt.Sprintf("body token%d common", i), "ok")
	}
	// Create holes so that VACUUM would renumber implicit rowids.
	if _, err := db.Exec(`DELETE FROM resources WHERE id % 3 = 0`); err != nil {
		t.Fatal(err)
	}
	before := search(t, db, "token250")
	if _, err := db.Exec("VACUUM"); err != nil {
		t.Fatal(err)
	}
	after := search(t, db, "token250")
	if len(before) != 1 || len(after) != 1 || before[0] != after[0] || after[0] != "/p/250" {
		t.Fatalf("before=%v after=%v", before, after)
	}
	if n := len(search(t, db, "common")); n != 200 {
		t.Fatalf("expected 200 hits after VACUUM, got %d", n)
	}
	if _, err := db.Exec(`INSERT INTO resources_fts(resources_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("fts integrity-check after VACUUM: %v", err)
	}
}

// Non-ok pages are never indexed, and updating them must not corrupt the index
// (deviation D1 from SPEC §4).
func TestFTSNonOKRowsAndUpdates(t *testing.T) {
	db := openTest(t)
	insertResource(t, db, "/spa", "shell", "spaword", "csr_empty_shell")
	insertResource(t, db, "/doc", "doc", "docword", "ok")
	if got := search(t, db, "spaword"); len(got) != 0 {
		t.Fatalf("csr shell indexed: %v", got)
	}
	db.Exec(`UPDATE resources SET markdown_body = 'spaword2' WHERE path = '/spa'`)
	// Re-render with the very token the shell had: with the verbatim SPEC trigger the
	// phantom 'delete' issued above cancels this insert and the page is never found.
	db.Exec(`UPDATE resources SET render_status = 'ok', markdown_body = 'nowrendered spaword' WHERE path = '/spa'`)
	db.Exec(`UPDATE resources SET render_status = 'parse_error' WHERE path = '/doc'`)
	if got := search(t, db, "spaword"); len(got) != 1 {
		t.Fatalf("re-rendered page not found by its original token: %v", got)
	}
	if got := search(t, db, "nowrendered"); len(got) != 1 {
		t.Fatalf("re-rendered page not indexed: %v", got)
	}
	if got := search(t, db, "docword"); len(got) != 0 {
		t.Fatalf("page with parse_error still indexed: %v", got)
	}
	if _, err := db.Exec(`INSERT INTO resources_fts(resources_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("fts integrity-check: %v", err)
	}
	db.Exec(`DELETE FROM resources`)
	if _, err := db.Exec(`INSERT INTO resources_fts(resources_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("fts integrity-check after delete: %v", err)
	}
}

func TestOffersFTSAndVacuum(t *testing.T) {
	db := openTest(t)
	for i := 0; i < 50; i++ {
		_, err := db.Exec(`INSERT INTO offers(offer_id, sku, title, description, price_minor, currency, availability, source_url, updated_at)
			VALUES(?, ?, ?, 'desc', 100, 'USD', 'in_stock', 'https://x', 0)`, fmt.Sprintf("sku_%d", i), fmt.Sprintf("SKU-%d", i), fmt.Sprintf("Widget %d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	db.Exec(`DELETE FROM offers WHERE id % 2 = 0`)
	db.Exec("VACUUM")
	var n int
	db.QueryRow(`SELECT count(*) FROM offers_fts WHERE offers_fts MATCH 'widget'`).Scan(&n)
	if n != 25 {
		t.Fatalf("offers fts after vacuum: %d", n)
	}
	// Empty SKUs are allowed many times; non-empty SKUs are unique.
	if _, err := db.Exec(`INSERT INTO offers(offer_id, sku, title, description, price_minor, currency, availability, source_url, updated_at) VALUES('a','', 't','d',1,'USD','in_stock','u',0),('b','', 't','d',1,'USD','in_stock','u',0)`); err != nil {
		t.Fatalf("empty skus: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO offers(offer_id, sku, title, description, price_minor, currency, availability, source_url, updated_at) VALUES('c','SKU-0','t','d',1,'USD','in_stock','u',0)`); err == nil {
		t.Fatal("duplicate non-empty sku accepted")
	}
}

func TestMigrationIdempotent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.db")
	for i := 0; i < 2; i++ {
		db, err := Open(context.Background(), p, "m")
		if err != nil {
			t.Fatal(err)
		}
		var v int
		db.QueryRow("PRAGMA user_version").Scan(&v)
		if v != len(migrations) {
			t.Fatalf("user_version=%d", v)
		}
		db.Close()
	}
}
