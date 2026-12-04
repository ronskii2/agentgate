package access

import (
	"net/http"
	"path"
	"strings"
)

// IsPublicWebResource reports whether a request targets the free public web that the
// allowlist of SPEC §5.1.4 applies to: GET/HEAD of HTML pages, /robots.txt,
// /sitemap*.xml, /favicon.ico and RSS/Atom feeds.
func IsPublicWebResource(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := strings.ToLower(r.URL.Path)
	switch {
	case p == "/robots.txt", p == "/favicon.ico":
		return true
	case strings.HasPrefix(p, "/sitemap") && (strings.HasSuffix(p, ".xml") || strings.HasSuffix(p, ".xml.gz")):
		return true
	case strings.HasSuffix(p, "/feed") || strings.HasSuffix(p, "/feed/") || strings.HasSuffix(p, ".rss") || strings.HasSuffix(p, "/rss") || strings.HasSuffix(p, "atom.xml"):
		return true
	}
	if strings.HasPrefix(p, "/wp-json/") || strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/_agentgate/") ||
		strings.HasPrefix(p, "/acp/") || strings.HasPrefix(p, "/ucp/") || strings.HasPrefix(p, "/.well-known/") {
		return false
	}
	switch path.Ext(p) {
	case "", ".html", ".htm", ".php":
		return true
	}
	return false
}
