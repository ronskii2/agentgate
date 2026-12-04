package content

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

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
