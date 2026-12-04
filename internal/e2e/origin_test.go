package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Origin is a mock website/API.
type Origin struct {
	*httptest.Server
	mu       sync.Mutex
	Requests []*http.Request
	Hits     atomic.Int64
	Handlers map[string]http.HandlerFunc
}

const longText = `AgentGate places agent-facing interfaces in front of existing websites. This paragraph exists to make the
article long enough for the readability extractor, which ignores very short pages. It talks about Markdown mirrors,
llms.txt indexes, MCP tools and x402 payments so that full-text search has something to find.`

func page(title, body string) string {
	return fmt.Sprintf(`<!doctype html><html lang="en"><head><title>%s</title>
<meta name="description" content="About %s"></head><body><header><nav><a href="/">Home</a></nav></header>
<main><article><h1>%s</h1><p>%s</p><p>%s</p><p>%s</p></article></main><footer>Footer</footer></body></html>`,
		title, title, title, body, longText, longText)
}

// NewOrigin starts a mock origin with a docs site, a CSR shell, a native Markdown
// file and a paid API endpoint.
func NewOrigin(t *testing.T) *Origin {
	o := &Origin{Handlers: map[string]http.HandlerFunc{}}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		o.Hits.Add(1)
		o.mu.Lock()
		o.Requests = append(o.Requests, r.Clone(r.Context()))
		h := o.Handlers[r.Method+" "+r.URL.Path]
		if h == nil {
			h = o.Handlers[r.URL.Path]
		}
		o.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		switch r.URL.Path {
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<?xml version="1.0"?><sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<sitemap><loc>https://shop.example.test/sitemap-docs.xml</loc></sitemap></sitemapindex>`)
		case "/sitemap-docs.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<url><loc>https://shop.example.test/</loc><priority>1.0</priority></url>
<url><loc>https://shop.example.test/docs/intro</loc><priority>0.8</priority></url>
<url><loc>https://shop.example.test/docs/guide/</loc></url>
<url><loc>https://shop.example.test/blog/hello</loc></url>
<url><loc>https://shop.example.test/app/dashboard</loc></url>
<url><loc>https://shop.example.test/docs/native</loc></url>
<url><loc>https://shop.example.test/wp-admin/secret</loc></url>
<url><loc>https://other.example/evil</loc></url>
</urlset>`)
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, page("Example Shop", "Welcome to the example shop home page."))
		case "/docs/intro":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("ETag", `"intro-v1"`)
			fmt.Fprint(w, page("Introduction", "The quickstart explains zebrafish configuration."))
		case "/docs/guide/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, page("Guide", "The guide covers advanced topics."))
		case "/blog/hello":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, page("Hello blog", "A blog post about launches."))
		case "/docs/native":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, page("Native", "This page has a native markdown twin."))
		case "/docs/native.md":
			w.Header().Set("Content-Type", "text/markdown")
			fmt.Fprint(w, "# Native markdown from origin\n")
		case "/app/dashboard":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html><html><head><title>App</title><script src="/a.js"></script><script src="/b.js"></script><script>boot()</script></head><body><div id="root"></div></body></html>`)
		case "/CHANGELOG.md":
			w.Header().Set("Content-Type", "text/markdown")
			fmt.Fprint(w, "# Changelog from origin\n")
		case "/api/v1/market-report":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"report":"paid data"}`)
		default:
			if strings.HasSuffix(r.URL.Path, ".md") {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, page("Generic", "generic page "+r.URL.Path))
		}
	}))
	t.Cleanup(o.Close)
	return o
}

// Last returns the last request the origin received for path.
func (o *Origin) Last(path string) *http.Request {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := len(o.Requests) - 1; i >= 0; i-- {
		if o.Requests[i].URL.Path == path {
			return o.Requests[i]
		}
	}
	return nil
}
