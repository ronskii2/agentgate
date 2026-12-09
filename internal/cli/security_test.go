package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronskii2/agentgate/internal/config"
)

func TestRewriteCaddyArgsSupportsStop(t *testing.T) {
	got := RewriteCaddyArgs([]string{"agentgate", "stop", "--config", "agentgate.yaml"})
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "--adapter agentgate") {
		t.Fatalf("stop did not receive --adapter agentgate: %v", got)
	}
}

func TestInitPreservesBypassTokenWithoutForce(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	outDir := filepath.Join(dir, "out")
	var buf bytes.Buffer
	code := runInit([]string{"--domain", "shop.example.test", "--mode", "sidecar", "--server", "apache", "--data-dir", dataDir, "--out", outDir, "--paid-path", "/api/v1/forecast"}, &buf)
	if code != 0 {
		t.Fatalf("first init failed: %d\n%s", code, buf.String())
	}
	tokPath := filepath.Join(dataDir, "internal-bypass.token")
	tok1, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(outDir, "apache-agentgate.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "api/v1/forecast") {
		t.Fatalf("paid path missing from apache snippet:\n%s", string(conf))
	}
	// Re-run without --force: token MUST NOT be overwritten.
	buf.Reset()
	code = runInit([]string{"--domain", "shop.example.test", "--mode", "sidecar", "--server", "apache", "--data-dir", dataDir, "--out", outDir}, &buf)
	if code != 0 {
		t.Fatalf("second init failed: %d\n%s", code, buf.String())
	}
	tok2, _ := os.ReadFile(tokPath)
	if string(tok1) != string(tok2) {
		t.Fatal("second init without --force overwrote live internal-bypass.token")
	}
}

func TestAdminEndpointStripsCaddyPermSuffix(t *testing.T) {
	cfg := &config.Config{Global: config.Global{AdminSocket: "unix//run/agentgate/admin.sock|0600"}}
	_, base := adminEndpoint(cfg)
	if base != "http://localhost" {
		t.Fatalf("unexpected base %q", base)
	}
}

func TestAuditReadsGzipSitemapAndFixedOpenAPIHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte("User-agent: *\nSitemap: http://" + r.Host + "/sitemap.xml.gz\n"))
		case "/sitemap.xml.gz":
			var buf bytes.Buffer
			zw := gzip.NewWriter(&buf)
			_, _ = zw.Write([]byte(`<urlset><url><loc>http://` + r.Host + `/docs/a</loc></url></urlset>`))
			_ = zw.Close()
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(buf.Bytes())
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>ok</body></html>"))
		}
	}))
	defer srv.Close()

	rep, err := RunAudit(context.Background(), srv.URL, AuditOptions{Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	for _, chk := range rep.Checks {
		if chk.ID == "sitemap" && chk.Status != StatusPass {
			t.Errorf("gzipped sitemap not parsed: %+v", chk)
		}
		if chk.ID == "openapi" && strings.Contains(chk.Fix, "mcp.openapi_file") {
			t.Errorf("audit still hints nonexistent mcp.openapi_file: %s", chk.Fix)
		}
	}
}

func TestAuditCanonicalRedirectBOMAndHTMLOpenAPIRejection(t *testing.T) {
	// Canonical host (simulates www.example.com).
	canon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			_, _ = w.Write([]byte("User-agent: *\nSitemap: http://" + r.Host + "/sitemap.xml\n"))
		case "/sitemap.xml":
			_, _ = w.Write([]byte(`<urlset><url><loc>http://` + r.Host + `/docs/intro</loc></url></urlset>`))
		case "/llms.txt":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write(append([]byte{0xEF, 0xBB, 0xBF}, []byte("# Canonical Site\n")...))
		case "/openapi.json":
			// SPA fallback returning HTML 200 mentioning "openapi" must NOT pass OpenAPI check.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body>docs about "openapi" 3.1</body></html>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html><body>ok</body></html>"))
		}
	}))
	defer canon.Close()

	// Apex host redirecting "/" to canonical host (simulates example.com -> www.example.com).
	apex := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, canon.URL+r.URL.RequestURI(), http.StatusMovedPermanently)
	}))
	defer apex.Close()

	rep, err := RunAudit(context.Background(), apex.URL, AuditOptions{Client: apex.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rep.URL, canon.URL) {
		t.Fatalf("expected canonical URL %s, got %s", canon.URL, rep.URL)
	}
	byID := map[string]AuditCheck{}
	for _, c := range rep.Checks {
		byID[c.ID] = c
	}
	if byID["sitemap"].Status != StatusPass {
		t.Errorf("sitemap failed after canonical redirect: %+v", byID["sitemap"])
	}
	if byID["llms_txt"].Status != StatusPass {
		t.Errorf("UTF-8 BOM /llms.txt should pass: %+v", byID["llms_txt"])
	}
	if byID["openapi"].Status == StatusPass {
		t.Errorf("HTML SPA fallback falsely passed OpenAPI check: %+v", byID["openapi"])
	}
}
