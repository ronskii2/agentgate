package content

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ronskii2/agentgate/internal/store"
)

// /llms-full.txt never exceeds max_full_bytes; what does not fit is listed with links
// and the per-section files (SPEC §5.2).
func TestLLMSFullIsCapped(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "c.db"), "c")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	body := strings.Repeat("word ", 2000) // ~10 KB per page
	for i := 0; i < 40; i++ {
		sec := "docs"
		if i%2 == 0 {
			sec = "blog"
		}
		_, err := db.Exec(`INSERT INTO resources(path, canonical_url, title, summary, section, markdown_body, estimated_tokens, html_bytes, md_bytes, content_hash, etag, updated_at)
			VALUES(?, ?, ?, 's', ?, ?, 1, 1, 1, 'h', 'e', 0)`, fmt.Sprintf("/%s/p%d", sec, i), "https://x.test/p", fmt.Sprintf("Page %d", i), sec, body)
		if err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(db, 64*1024, "Site", "Desc")
	rec := httptest.NewRecorder()
	svc.ServeLLMS(rec, httptest.NewRequest("GET", "/llms-full.txt", nil), "https://x.test")
	if rec.Code != 200 || rec.Body.Len() > 64*1024 {
		t.Fatalf("status %d, %d bytes", rec.Code, rec.Body.Len())
	}
	out := rec.Body.String()
	if !strings.Contains(out, "## Not included") || !strings.Contains(out, "https://x.test/llms-docs.txt") || !strings.Contains(out, "https://x.test/llms-blog.txt") {
		t.Fatalf("overflow listing missing:\n%s", out[len(out)-600:])
	}
	rec = httptest.NewRecorder()
	svc.ServeLLMS(rec, httptest.NewRequest("GET", "/llms-docs.txt", nil), "https://x.test")
	if rec.Code != 200 || rec.Body.Len() > 64*1024 || strings.Contains(rec.Body.String(), "/blog/") {
		t.Fatalf("section file: %d %d", rec.Code, rec.Body.Len())
	}
}

func TestLLMSFullDeterministicSectionsAndValidUTF8Truncation(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "ja.db"), "ja")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jpBody := strings.Repeat("\u65e5\u672c\u8a9e\u30bb\u30ad\u30e5\u30ea\u30c6\u30a3\u30ac\u30a4\u30c9", 80)
	for _, sec := range []string{"zebra", "alpha", "middle"} {
		for i := 0; i < 6; i++ {
			_, err := db.Exec(`INSERT INTO resources(path, canonical_url, title, summary, section, markdown_body, estimated_tokens, html_bytes, md_bytes, content_hash, etag, updated_at)
				VALUES(?, ?, ?, ?, ?, ?, 10, 100, 100, 'h', 'e', 0)`,
				fmt.Sprintf("/%s/p%d", sec, i), "https://jp.test/p", "\u65e5\u672c\u8a9e\u30da\u30fc\u30b8"+fmt.Sprint(i), "\u8aac\u660e", sec, jpBody)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	// Tight cap that forces truncation right in multi-byte UTF-8 text and emits section list.
	svc := NewService(db, 1025, "\u65e5\u672c\u8a9e\u30b5\u30a4\u30c8", "\u65e5\u672c\u8a9e\u306e\u8aac\u660e\u6587")
	var first string
	for i := 0; i < 5; i++ {
		_ = svc.Reload(context.Background())
		rec := httptest.NewRecorder()
		svc.ServeLLMS(rec, httptest.NewRequest("GET", "/llms-full.txt", nil), "https://jp.test")
		if rec.Code != 200 || rec.Body.Len() > 1025 {
			t.Fatalf("status=%d len=%d", rec.Code, rec.Body.Len())
		}
		if !utf8.Valid(rec.Body.Bytes()) {
			t.Fatalf("llms-full.txt produced invalid UTF-8 after truncation")
		}
		out := rec.Body.String()
		if i == 0 {
			first = out
		} else if out != first {
			t.Fatalf("llms-full.txt output is non-deterministic across reloads")
		}
	}
	idxA := strings.Index(first, "llms-alpha.txt")
	idxM := strings.Index(first, "llms-middle.txt")
	idxZ := strings.Index(first, "llms-zebra.txt")
	if idxA < 0 || idxM < 0 || idxZ < 0 || !(idxA < idxM && idxM < idxZ) {
		t.Fatalf("sections not sorted deterministically:\n%s", first)
	}
}
