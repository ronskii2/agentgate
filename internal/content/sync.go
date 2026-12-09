package content

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	stdpath "path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
	"github.com/ronskii2/agentgate/internal/tokenizer"
	"github.com/ronskii2/agentgate/internal/upstream"
)

// Limits for fetched documents.
const (
	maxSitemapBytes = 50 << 20
	maxPageBytes    = 10 << 20
	maxSitemapDepth = 3
)

// Policy decides the access policy of a path: "public", "x402" or "excluded".
type Policy func(path string) string

// Syncer indexes a site's pages into the resources table.
type Syncer struct {
	DB         *store.DB
	Upstream   *upstream.Client
	Domains    []string
	SitemapURL string
	MaxPages   int
	Policy     Policy
	Log        *zap.Logger
	Workers    int
}

// SyncResult summarizes a sync run.
type SyncResult struct {
	Seen, Updated, Unchanged, Removed, CSR, Errors int
}

type sitemapDoc struct {
	XMLName  xml.Name
	Sitemaps []struct {
		Loc string `xml:"loc"`
	} `xml:"sitemap"`
	URLs []struct {
		Loc      string `xml:"loc"`
		Priority string `xml:"priority"`
	} `xml:"url"`
}

type pageRef struct {
	path     string
	priority int
}

// Run performs one full sync.
func (s *Syncer) Run(ctx context.Context) (SyncResult, error) {
	var res SyncResult
	refs, err := s.collect(ctx)
	if err != nil {
		return res, err
	}
	res.Seen = len(refs)
	workers := s.Workers
	if workers <= 0 {
		workers = 4
	}
	var mu sync.Mutex
	ch := make(chan pageRef)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ref := range ch {
				outcome := s.syncPage(ctx, ref)
				mu.Lock()
				switch outcome {
				case "updated":
					res.Updated++
				case "unchanged":
					res.Unchanged++
				case "csr":
					res.CSR++
				default:
					res.Errors++
				}
				mu.Unlock()
			}
		}()
	}
	seen := make(map[string]bool, len(refs))
	for _, r := range refs {
		seen[r.path] = true
		select {
		case ch <- r:
		case <-ctx.Done():
		}
	}
	close(ch)
	wg.Wait()
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	// Remove pages that left the sitemap.
	rows, err := s.DB.QueryContext(ctx, "SELECT path FROM resources")
	if err != nil {
		return res, err
	}
	var stale []string
	for rows.Next() {
		var p string
		rows.Scan(&p)
		if !seen[p] {
			stale = append(stale, p)
		}
	}
	rows.Close()
	for _, p := range stale {
		if _, err := s.DB.ExecContext(ctx, "DELETE FROM resources WHERE path = ?", p); err == nil {
			res.Removed++
		}
	}
	return res, nil
}

func (s *Syncer) collect(ctx context.Context) ([]pageRef, error) {
	start := s.SitemapURL
	if u, err := url.Parse(start); err == nil && u.IsAbs() {
		if !s.ownHost(u.Hostname()) {
			return nil, fmt.Errorf("sitemap_url host %q is not one of the site domains", u.Hostname())
		}
		start = u.RequestURI()
	}
	var out []pageRef
	dedup := map[string]bool{}
	var visit func(path string, depth int) error
	visit = func(path string, depth int) error {
		if depth > maxSitemapDepth {
			return nil
		}
		body, err := s.fetchSitemap(ctx, path)
		if err != nil {
			return err
		}
		var doc sitemapDoc
		if err := xml.Unmarshal(body, &doc); err != nil {
			return fmt.Errorf("sitemap %s: %w", path, err)
		}
		for _, sm := range doc.Sitemaps {
			u, err := url.Parse(strings.TrimSpace(sm.Loc))
			if err != nil || (u.IsAbs() && !s.ownHost(u.Hostname())) {
				continue
			}
			if err := visit(u.RequestURI(), depth+1); err != nil && s.Log != nil {
				s.Log.Warn("child sitemap failed", zap.String("sitemap", u.Path), zap.Error(err))
			}
			if len(out) >= s.MaxPages {
				return nil
			}
		}
		for _, x := range doc.URLs {
			u, err := url.Parse(strings.TrimSpace(x.Loc))
			if err != nil || (u.IsAbs() && !s.ownHost(u.Hostname())) {
				continue
			}
			p := cleanSitemapPath(u.Path)
			if dedup[p] || strings.HasSuffix(strings.ToLower(p), ".md") {
				continue
			}
			if s.Policy != nil && s.Policy(p) == "excluded" {
				continue
			}
			dedup[p] = true
			pr, _ := strconv.ParseFloat(x.Priority, 64)
			out = append(out, pageRef{path: p, priority: int(pr * 10)})
			if len(out) >= s.MaxPages {
				return nil
			}
		}
		return nil
	}
	if err := visit(start, 0); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Syncer) ownHost(h string) bool {
	for _, d := range s.Domains {
		if strings.EqualFold(d, h) {
			return true
		}
	}
	return false
}

func (s *Syncer) fetchSitemap(ctx context.Context, path string) ([]byte, error) {
	resp, err := s.Upstream.Get(ctx, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sitemap %s: HTTP %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSitemapBytes))
	if err != nil {
		return nil, err
	}
	if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		body, err = io.ReadAll(io.LimitReader(zr, maxSitemapBytes))
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

var sectionRe = regexp.MustCompile(`[^a-z0-9-]+`)

// SectionOf derives the llms section of a path from its first segment.
func SectionOf(path string) string {
	seg := strings.Trim(path, "/")
	if i := strings.IndexByte(seg, '/'); i >= 0 {
		seg = seg[:i]
	} else {
		// A single-segment page belongs to the general section.
		seg = ""
	}
	seg = strings.Trim(sectionRe.ReplaceAllString(strings.ToLower(seg), "-"), "-")
	if seg == "" || seg == "full" {
		return "general"
	}
	if len(seg) > 40 {
		seg = seg[:40]
	}
	return seg
}

// MirrorPath maps a page path to its Markdown mirror path: "/docs/a" -> "/docs/a.md",
// "/docs/a/" -> "/docs/a.md", "/" -> "/index.md".
func MirrorPath(p string) string {
	t := strings.TrimSuffix(p, "/")
	if t == "" {
		return "/index.md"
	}
	return t + ".md"
}

func cleanSitemapPath(p string) string {
	if p == "" {
		return "/"
	}
	hadSlash := strings.HasSuffix(p, "/")
	c := stdpath.Clean("/" + p)
	if hadSlash && c != "/" {
		return c + "/"
	}
	return c
}

func (s *Syncer) syncPage(ctx context.Context, ref pageRef) string {
	log := s.Log
	var oldHash, oldPolicy, upstreamETag string
	errRow := s.DB.QueryRowContext(ctx, "SELECT content_hash, access_policy FROM resources WHERE path = ?", ref.path).Scan(&oldHash, &oldPolicy)
	policy := "public"
	if s.Policy != nil {
		policy = s.Policy(ref.path)
	}
	// Always sync access_policy even if the origin returns 304, unchanged HTML, or fails,
	// so newly-protected x402 pages never remain stale as public.
	if errRow == nil && oldPolicy != policy {
		_, _ = s.DB.ExecContext(ctx, "UPDATE resources SET access_policy = ?, updated_at = ? WHERE path = ?", policy, time.Now().Unix(), ref.path)
	}
	upstreamETag, _, _ = s.DB.GetKV(ctx, "upstream_etag:"+ref.path)

	hdr := http.Header{"Accept": {"text/html"}}
	if upstreamETag != "" && oldHash != "" {
		hdr.Set("If-None-Match", upstreamETag)
	}
	reqPath := (&url.URL{Path: ref.path}).EscapedPath()
	resp, err := s.Upstream.Get(ctx, reqPath, hdr)
	if err != nil {
		if log != nil {
			log.Debug("page fetch failed", zap.String("path", ref.path), zap.Error(err))
		}
		return "error"
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return "unchanged"
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") {
		return "error"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes))
	if err != nil {
		return "error"
	}
	hash := Hash(body)
	if hash == oldHash {
		s.saveETag(ctx, ref.path, resp.Header.Get("ETag"))
		return "unchanged"
	}
	pageURL := s.Upstream.Base.ResolveReference(&url.URL{Path: ref.path})
	pageURL.Host = s.Domains[0]
	pageURL.Scheme = "https"
	page := ConvertWithContentType(body, resp.Header.Get("Content-Type"), pageURL)

	native := s.isNativeMD(ctx, ref.path)
	canonical := pageURL.String()
	if page.Canonical != "" {
		if cu, err := url.Parse(page.Canonical); err == nil && cu.IsAbs() && s.ownHost(cu.Hostname()) {
			canonical = cu.String()
		}
	}
	tokens := tokenizer.Count(page.Markdown)
	etag := `"md-` + Hash([]byte(page.Markdown))[:16] + `"`
	now := time.Now().Unix()
	_, err = s.DB.ExecContext(ctx, `INSERT INTO resources(path, canonical_url, is_native_md, title, summary, section, priority, markdown_body,
			estimated_tokens, html_bytes, md_bytes, content_hash, etag, render_status, access_policy, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(path) DO UPDATE SET canonical_url=excluded.canonical_url, is_native_md=excluded.is_native_md,
			title=excluded.title, summary=excluded.summary, section=excluded.section, priority=excluded.priority,
			markdown_body=excluded.markdown_body, estimated_tokens=excluded.estimated_tokens, html_bytes=excluded.html_bytes,
			md_bytes=excluded.md_bytes, content_hash=excluded.content_hash, etag=excluded.etag,
			render_status=excluded.render_status, access_policy=excluded.access_policy, updated_at=excluded.updated_at`,
		ref.path, canonical, boolInt(native), page.Title, page.Summary, SectionOf(ref.path), ref.priority, page.Markdown,
		tokens, len(body), len(page.Markdown), hash, etag, page.Status, policy, now)
	if err != nil {
		if log != nil {
			log.Warn("resource upsert failed", zap.String("path", ref.path), zap.Error(err))
		}
		return "error"
	}
	s.saveETag(ctx, ref.path, resp.Header.Get("ETag"))
	if ref.path == "/" {
		s.DB.SetKV(ctx, "site_title", page.Title)
		s.DB.SetKV(ctx, "site_description", page.Summary)
	}
	if page.Status == StatusCSRShell {
		return "csr"
	}
	return "updated"
}

func (s *Syncer) saveETag(ctx context.Context, path, etag string) {
	if etag != "" {
		s.DB.SetKV(ctx, "upstream_etag:"+path, etag)
	}
}

// isNativeMD reports whether the origin itself serves the Markdown mirror path, in
// which case AgentGate must never shadow it (SPEC §5.2).
func (s *Syncer) isNativeMD(ctx context.Context, path string) bool {
	req, err := s.Upstream.NewRequest(ctx, http.MethodHead, MirrorPath(path), nil)
	if err != nil {
		return false
	}
	resp, err := s.Upstream.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	// A catch-all router answering 200 text/html for every path is not a native file.
	return !strings.Contains(ct, "html")
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ErrNotFound is returned by lookups when nothing matches.
var ErrNotFound = sql.ErrNoRows
