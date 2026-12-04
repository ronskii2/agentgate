package e2e

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const contentSite = `content:
  enabled: true
  docs_sync_interval: "1h"
  exclude_paths: ["/wp-admin/*"]`

func TestContentLayer(t *testing.T) {
	o := NewOrigin(t)
	g := Start(t, o.URL, contentSite)
	g.Sync()

	t.Run("llms.txt", func(t *testing.T) {
		resp, body := g.Get("/llms.txt", nil)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, body)
		}
		for _, want := range []string{"# Example Shop", "/docs/intro.md", "/docs/guide.md", "/blog/hello.md", "## Docs", "/llms-docs.txt"} {
			if !strings.Contains(body, want) {
				t.Errorf("llms.txt missing %q:\n%s", want, body)
			}
		}
		for _, bad := range []string{"/app/dashboard", "/wp-admin", "other.example"} {
			if strings.Contains(body, bad) {
				t.Errorf("llms.txt must not contain %q", bad)
			}
		}
		if !strings.Contains(resp.Header.Get("X-Estimated-Tokens"), `tokenizer="o200k_base"`) {
			t.Errorf("X-Estimated-Tokens: %q", resp.Header.Get("X-Estimated-Tokens"))
		}
	})

	t.Run("llms-full and sections", func(t *testing.T) {
		_, full := g.Get("/llms-full.txt", nil)
		if !strings.Contains(full, "zebrafish") || !strings.Contains(full, "launches") {
			t.Errorf("llms-full.txt incomplete")
		}
		_, docs := g.Get("/llms-docs.txt", nil)
		if !strings.Contains(docs, "zebrafish") || strings.Contains(docs, "launches") {
			t.Errorf("llms-docs.txt must hold only the docs section")
		}
		if resp, _ := g.Get("/llms-nope.txt", nil); resp.StatusCode != 404 {
			t.Errorf("unknown section: %d", resp.StatusCode)
		}
	})

	t.Run("md mirror", func(t *testing.T) {
		resp, body := g.Get("/docs/intro.md", nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "zebrafish") || !strings.HasPrefix(body, "# Introduction") {
			t.Fatalf("mirror: %d %q", resp.StatusCode, body)
		}
		if got := resp.Header.Get("X-Robots-Tag"); got != "noindex, nofollow" {
			t.Errorf("X-Robots-Tag = %q", got)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
			t.Errorf("content-type %q", ct)
		}
		etag := resp.Header.Get("ETag")
		resp2, _ := g.Get("/docs/intro.md", map[string]string{"If-None-Match": etag})
		if resp2.StatusCode != http.StatusNotModified {
			t.Errorf("conditional request: %d", resp2.StatusCode)
		}
		if resp, _ := g.Get("/docs/guide.md", nil); resp.StatusCode != 200 {
			t.Errorf("trailing-slash page mirror: %d", resp.StatusCode)
		}
		if resp, _ := g.Get("/index.md", nil); resp.StatusCode != 200 {
			t.Errorf("home page mirror: %d", resp.StatusCode)
		}
	})

	t.Run("format query", func(t *testing.T) {
		resp, body := g.Get("/docs/intro?_format=md", nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "zebrafish") || resp.Header.Get("X-Robots-Tag") != "noindex, nofollow" {
			t.Fatalf("_format=md: %d %v", resp.StatusCode, resp.Header)
		}
	})

	t.Run("accept negotiation is never cacheable", func(t *testing.T) {
		resp, body := g.Get("/docs/intro", map[string]string{"Accept": "text/markdown, text/html;q=0.9"})
		if resp.StatusCode != 200 || !strings.Contains(body, "zebrafish") || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") {
			t.Fatalf("negotiated: %d %q", resp.StatusCode, body)
		}
		if resp.Header.Get("Cache-Control") != "private, no-store" || resp.Header.Get("CDN-Cache-Control") != "no-store" {
			t.Errorf("cache headers: %v", resp.Header)
		}
		if !strings.Contains(resp.Header.Get("Vary"), "Accept") {
			t.Errorf("Vary: %q", resp.Header.Get("Vary"))
		}
		resp, body = g.Get("/docs/intro", map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"})
		if !strings.Contains(body, "<html") {
			t.Errorf("browsers must get HTML")
		}
	})

	t.Run("genuine upstream md passes through", func(t *testing.T) {
		resp, body := g.Get("/CHANGELOG.md", nil)
		if resp.StatusCode != 200 || body != "# Changelog from origin\n" {
			t.Fatalf("CHANGELOG.md must come from origin: %d %q", resp.StatusCode, body)
		}
		if resp.Header.Get("X-Robots-Tag") != "" {
			t.Errorf("origin file must not be decorated")
		}
		_, body = g.Get("/docs/native.md", nil)
		if body != "# Native markdown from origin\n" {
			t.Fatalf("native .md twin must not be shadowed: %q", body)
		}
		resp, _ = g.Get("/nope.md", nil)
		if resp.StatusCode != 404 {
			t.Errorf("unknown .md: %d", resp.StatusCode)
		}
	})

	t.Run("csr shell excluded", func(t *testing.T) {
		resp, _ := g.Get("/app/dashboard.md", nil)
		if resp.StatusCode != 404 {
			t.Errorf("CSR shell must not get a mirror: %d", resp.StatusCode)
		}
		var status string
		g.Site().DB.QueryRow(`SELECT render_status FROM resources WHERE path = '/app/dashboard'`).Scan(&status)
		if status != "csr_empty_shell" {
			t.Errorf("render_status = %q", status)
		}
	})

	t.Run("full text search", func(t *testing.T) {
		var path string
		err := g.Site().DB.QueryRow(`SELECT r.path FROM resources_fts JOIN resources r ON r.id = resources_fts.rowid WHERE resources_fts MATCH 'zebrafish'`).Scan(&path)
		if err != nil || path != "/docs/intro" {
			t.Errorf("fts: %v %q", err, path)
		}
	})

	t.Run("origin requests are tagged", func(t *testing.T) {
		g.Get("/blog/hello", nil)
		r := o.Last("/blog/hello")
		if r == nil || r.Header.Get("Via") == "" || !strings.Contains(r.Header.Get("Via"), "1.1 agentgate") || r.Header.Get("X-Agentgate-Hop") != "1" {
			t.Fatalf("origin must see Via and X-AgentGate-Hop=1: %v", r.Header)
		}
	})

	t.Run("client cannot inject internal headers", func(t *testing.T) {
		g.Get("/blog/hello", map[string]string{"X-AgentGate-Paid": "true", "X-AgentGate-Payer": "0xabc"})
		r := o.Last("/blog/hello")
		if r.Header.Get("X-Agentgate-Paid") != "" || r.Header.Get("X-Agentgate-Payer") != "" {
			t.Fatalf("spoofed internal headers reached the origin: %v", r.Header)
		}
	})
}

// SPEC §3.2 / §8.2: a request that already went through AgentGate twice is a loop.
func TestLoopDetected(t *testing.T) {
	o := NewOrigin(t)
	g := Start(t, o.URL, "content:\n  enabled: false")
	before := o.Hits.Load()
	resp, body := g.Get("/anything", map[string]string{"X-AgentGate-Hop": "2"})
	if resp.StatusCode != http.StatusLoopDetected {
		t.Fatalf("want 508, got %d %s", resp.StatusCode, body)
	}
	if o.Hits.Load() != before {
		t.Fatal("loop request must not reach the origin")
	}
	resp, _ = g.Get("/anything", map[string]string{"X-AgentGate-Hop": "1"})
	if resp.StatusCode != 200 {
		t.Fatalf("first re-entry is still served: %d", resp.StatusCode)
	}
	if got := o.Last("/anything").Header.Get("X-Agentgate-Hop"); got != "2" {
		t.Fatalf("hop must be incremented, origin saw %q", got)
	}
}

// A real loop: the origin forwards everything back to AgentGate.
func TestRealProxyLoopIsBroken(t *testing.T) {
	o := NewOrigin(t)
	var gw *Gateway
	o.Handlers["/loop"] = func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequest("GET", "http://"+gw.Addr+"/loop", nil)
		req.Host = gw.Host
		for k, v := range r.Header {
			req.Header[k] = v
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
	}
	gw = Start(t, o.URL, "content:\n  enabled: false")
	resp, _ := gw.Get("/loop", nil)
	if resp.StatusCode != http.StatusLoopDetected {
		t.Fatalf("the loop must end in 508, got %d", resp.StatusCode)
	}
}

// Apache/LiteSpeed-style sidecar: the web server proxies every agent path to
// AgentGate unless the request carries the internal bypass token. AgentGate's own
// origin requests must carry it, so content sync and pass-through never loop.
func TestApacheStyleBypassToken(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	o := NewOrigin(t)
	var gw *Gateway
	forwarded := 0
	inner := o.Server.Config.Handler
	o.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AgentGate-Internal-Bypass") == token {
			inner.ServeHTTP(w, r)
			return
		}
		// Emulates: RewriteRule ... http://127.0.0.1:8787%{REQUEST_URI} [P]
		forwarded++
		req, _ := http.NewRequest(r.Method, "http://"+gw.Addr+r.URL.RequestURI(), nil)
		req.Host = gw.Host
		for k, v := range r.Header {
			req.Header[k] = v
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
	gw = StartWith(t, o.URL, contentSite, func(dir string) {
		os.WriteFile(filepath.Join(dir, "internal-bypass.token"), []byte(token+"\n"), 0o600)
	})
	gw.Sync()
	if forwarded != 0 {
		t.Fatalf("AgentGate's sync requests were routed back to AgentGate %d times", forwarded)
	}
	resp, body := gw.Get("/docs/intro.md", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "zebrafish") {
		t.Fatalf("mirror through sidecar: %d", resp.StatusCode)
	}
	// A pass-through request (real file) reaches the origin with the token.
	resp, body = gw.Get("/CHANGELOG.md", nil)
	if resp.StatusCode != 200 || body != "# Changelog from origin\n" || forwarded != 0 {
		t.Fatalf("pass-through: %d %q forwarded=%d", resp.StatusCode, body, forwarded)
	}
	if got := o.Last("/CHANGELOG.md").Header.Get("X-Agentgate-Internal-Bypass"); got != token {
		t.Fatalf("origin request must carry the bypass token, got %q", got)
	}
}

// front_proxy: indexed HTML pages advertise their Markdown alternative (SPEC §3.1),
// and bot traffic on HTML pages is recorded as html_pass telemetry.
func TestLinkHeaderAndTelemetry(t *testing.T) {
	o := NewOrigin(t)
	g := Start(t, o.URL, contentSite)
	g.Sync()
	g.Site().Global.Mode = "front_proxy" // the Link header is only emitted in front_proxy mode
	defer func() { g.Site().Global.Mode = "sidecar" }()
	resp, _ := g.Get("/docs/intro", map[string]string{"User-Agent": "Mozilla/5.0 (compatible; ClaudeBot/1.0)"})
	if got := resp.Header.Get("Link"); got != `</docs/intro.md>; rel="alternate"; type="text/markdown"` {
		t.Fatalf("Link header = %q", got)
	}
	resp, _ = g.Get("/blog/unknown-page", nil)
	if resp.Header.Get("Link") != "" {
		t.Fatal("non-indexed pages must not advertise a mirror")
	}
	g.Get("/docs/intro.md", map[string]string{"User-Agent": "GPTBot/1.2"})
	g.Get("/docs/intro", map[string]string{"User-Agent": "Mozilla/5.0 (Macintosh) Chrome/150"})
	g.Site().Telemetry.Flush()
	waitFor(t, func() bool {
		g.Site().Telemetry.Flush()
		var n int
		g.Site().DB.QueryRow(`SELECT count(*) FROM agent_events`).Scan(&n)
		return n >= 2
	})
	var proto, agent string
	var saved int
	g.Site().DB.QueryRow(`SELECT protocol, agent_id, html_bytes_saved FROM agent_events WHERE agent_id = 'GPTBot'`).Scan(&proto, &agent, &saved)
	if proto != "markdown" || saved <= 0 {
		t.Errorf("markdown event: %s %s %d", proto, agent, saved)
	}
	g.Site().DB.QueryRow(`SELECT protocol FROM agent_events WHERE agent_id = 'ClaudeBot'`).Scan(&proto)
	if proto != "html_pass" {
		t.Errorf("html_pass event: %q", proto)
	}
	var humans int
	g.Site().DB.QueryRow(`SELECT count(*) FROM agent_events WHERE agent_id = 'unknown' AND protocol = 'html_pass'`).Scan(&humans)
	if humans != 0 {
		t.Errorf("human page views must not be recorded: %d", humans)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met")
}
