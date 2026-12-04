package content

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ronskii2/agentgate/internal/memory"
	"github.com/ronskii2/agentgate/internal/store"
	"github.com/ronskii2/agentgate/internal/tokenizer"
)

// Resource is one indexed page.
type Resource struct {
	ID           int64
	Path         string
	CanonicalURL string
	IsNativeMD   bool
	Title        string
	Summary      string
	Section      string
	Priority     int
	Markdown     string
	Tokens       int
	HTMLBytes    int
	MDBytes      int
	ETag         string
	Status       string
	Policy       string
	UpdatedAt    int64
}

// Service serves the content layer for one site.
type Service struct {
	DB           *store.DB
	MaxFullBytes int
	Title        string
	Description  string
	// Policy, when set, classifies a page path against the site's live exclude
	// and x402 rules so newly added rules take effect before the next sync.
	Policy func(path string) string

	mu      sync.RWMutex
	indexed map[string]bool // paths with render_status ok, not native, not excluded
	llms    map[string]cached
	version int64
}

type cached struct {
	body    []byte
	tokens  int
	version int64
}

// NewService creates a content service and loads the path index.
func NewService(db *store.DB, maxFullBytes int, title, description string) *Service {
	s := &Service{DB: db, MaxFullBytes: maxFullBytes, Title: title, Description: description}
	s.Reload(context.Background())
	return s
}

// Reload refreshes the in-memory index of servable paths after a sync.
func (s *Service) Reload(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT path FROM resources WHERE render_status = 'ok' AND is_native_md = 0 AND access_policy != 'excluded'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	idx := map[string]bool{}
	for rows.Next() {
		var p string
		rows.Scan(&p)
		if s.Policy != nil && s.Policy(p) == "excluded" {
			continue
		}
		idx[p] = true
	}
	s.mu.Lock()
	s.indexed = idx
	s.llms = map[string]cached{}
	s.version = time.Now().UnixNano()
	s.mu.Unlock()
	return rows.Err()
}

// Indexed reports whether path has a servable Markdown rendition.
func (s *Service) Indexed(path string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.indexed[path]
}

// ResolveMirror maps a "*.md" request path to the indexed page path, or "" when the
// request must go to the origin untouched (SPEC §5.2).
func (s *Service) ResolveMirror(mdPath string) string {
	if !strings.HasSuffix(mdPath, ".md") {
		return ""
	}
	if mdPath == "/index.md" && s.Indexed("/") {
		return "/"
	}
	base := strings.TrimSuffix(mdPath, ".md")
	if base == "" {
		return ""
	}
	if s.Indexed(base) {
		return base
	}
	if s.Indexed(base + "/") {
		return base + "/"
	}
	return ""
}

// Get loads a resource by page path.
func (s *Service) Get(ctx context.Context, path string) (*Resource, error) {
	r := &Resource{}
	var native int
	err := s.DB.QueryRowContext(ctx, `SELECT id, path, canonical_url, is_native_md, title, summary, section, priority, markdown_body,
		estimated_tokens, html_bytes, md_bytes, etag, render_status, access_policy, updated_at FROM resources WHERE path = ?`, path).
		Scan(&r.ID, &r.Path, &r.CanonicalURL, &native, &r.Title, &r.Summary, &r.Section, &r.Priority, &r.Markdown,
			&r.Tokens, &r.HTMLBytes, &r.MDBytes, &r.ETag, &r.Status, &r.Policy, &r.UpdatedAt)
	r.IsNativeMD = native == 1
	return r, err
}

// Variant describes how a Markdown response was selected; it decides cache headers.
type Variant int

const (
	// VariantMirror is a generated "*.md" URL or "?_format=md".
	VariantMirror Variant = iota
	// VariantNegotiated is a regular URL answered with Markdown because of
	// "Accept: text/markdown".
	VariantNegotiated
)

// WriteMarkdown writes a resource as Markdown with the headers required by SPEC §5.2.
func (s *Service) WriteMarkdown(w http.ResponseWriter, r *http.Request, res *Resource, v Variant) {
	h := w.Header()
	h.Set("Content-Type", "text/markdown; charset=utf-8")
	h.Set("X-Estimated-Tokens", tokenizer.Header(res.Tokens))
	h.Set("ETag", res.ETag)
	h.Set("Last-Modified", time.Unix(res.UpdatedAt, 0).UTC().Format(http.TimeFormat))
	h.Add("Link", fmt.Sprintf("<%s>; rel=\"canonical\"", res.CanonicalURL))
	switch v {
	case VariantMirror:
		h.Set("X-Robots-Tag", "noindex, nofollow")
		if res.Policy == "x402" {
			h.Set("Cache-Control", "private, no-store")
			h.Set("CDN-Cache-Control", "no-store")
		} else {
			h.Set("Cache-Control", "public, max-age=300")
		}
	case VariantNegotiated:
		h.Set("Cache-Control", "private, no-store")
		h.Set("CDN-Cache-Control", "no-store")
		h.Add("Vary", "Accept")
		// The negotiated variant is a duplicate of the HTML page for crawlers too.
		h.Set("X-Robots-Tag", "noindex, nofollow")
	}
	if match := r.Header.Get("If-None-Match"); match != "" && etagMatch(match, res.ETag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(res.Markdown)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write([]byte(res.Markdown))
	}
}

func etagMatch(header, etag string) bool {
	for _, p := range strings.Split(header, ",") {
		p = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(p), "W/"))
		if p == "*" || p == etag {
			return true
		}
	}
	return false
}

// PrefersMarkdown reports whether the Accept header explicitly asks for
// text/markdown with a quality at least as high as text/html.
func PrefersMarkdown(accept string) bool {
	if !strings.Contains(strings.ToLower(accept), "text/markdown") {
		return false
	}
	md, html := -1.0, -1.0
	for _, part := range strings.Split(accept, ",") {
		fields := strings.Split(part, ";")
		mt := strings.ToLower(strings.TrimSpace(fields[0]))
		q := 1.0
		for _, f := range fields[1:] {
			k, v, ok := strings.Cut(strings.TrimSpace(f), "=")
			if ok && strings.EqualFold(k, "q") {
				if x, err := strconv.ParseFloat(v, 64); err == nil {
					q = x
				}
			}
		}
		switch mt {
		case "text/markdown":
			md = q
		case "text/html":
			html = q
		}
	}
	return md > 0 && md >= html
}

var llmsRe = regexp.MustCompile(`^/llms(?:-([a-z0-9-]{1,40}))?\.txt$`)

// IsLLMSPath reports whether path is /llms.txt, /llms-full.txt or /llms-{section}.txt.
func IsLLMSPath(path string) bool { return llmsRe.MatchString(path) }

// maxLLMSCacheEntries bounds the per-site llms*.txt cache so varying Host headers
// cannot exhaust memory.
const maxLLMSCacheEntries = 32

func normalizeBaseURL(u string) string {
	u = strings.ToLower(strings.TrimRight(strings.TrimSpace(u), "/"))
	if strings.HasPrefix(u, "https://") {
		u = strings.TrimSuffix(u, ":443")
	} else if strings.HasPrefix(u, "http://") {
		u = strings.TrimSuffix(u, ":80")
	}
	return u
}

// ServeLLMS serves /llms.txt, /llms-full.txt and /llms-{section}.txt.
func (s *Service) ServeLLMS(w http.ResponseWriter, r *http.Request, baseURL string) {
	m := llmsRe.FindStringSubmatch(r.URL.Path)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	baseURL = normalizeBaseURL(baseURL)
	name := m[1]
	key := name + "|" + baseURL
	s.mu.RLock()
	c, ok := s.llms[key]
	ver := s.version
	s.mu.RUnlock()
	if !ok || c.version != ver {
		var body []byte
		var err error
		switch name {
		case "":
			body, err = s.buildIndex(r.Context(), baseURL)
		case "full":
			body, err = s.buildFull(r.Context(), baseURL, "")
		default:
			body, err = s.buildFull(r.Context(), baseURL, name)
		}
		if err == errNoSection {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "content index unavailable", http.StatusServiceUnavailable)
			return
		}
		c = cached{body: body, tokens: tokenizer.Count(string(body)), version: ver}
		s.mu.Lock()
		if len(s.llms) >= maxLLMSCacheEntries {
			s.llms = map[string]cached{}
		}
		shouldRelease := len(s.llms) < 4 && len(body) > 64<<10
		s.llms[key] = c
		s.mu.Unlock()
		if shouldRelease {
			memory.Release()
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Estimated-Tokens", tokenizer.Header(c.tokens))
	h.Set("Cache-Control", "public, max-age=300")
	h.Set("Content-Length", strconv.Itoa(len(c.body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(c.body)
	}
}
