// Package content implements the content layer (SPEC §5.2): sitemap sync, HTML to
// Markdown conversion, CSR/SPA detection, /llms*.txt generation and safe serving of
// Markdown mirrors.
package content

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"

	readability "codeberg.org/readeck/go-readability/v2"
	htmltomd "github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"golang.org/x/net/html"
)

// Render statuses stored in resources.render_status.
const (
	StatusOK       = "ok"
	StatusCSRShell = "csr_empty_shell"
	StatusParseErr = "parse_error"
)

// Page is the result of converting one HTML document.
type Page struct {
	Title     string
	Summary   string
	Markdown  string
	Status    string
	Canonical string
	Lang      string
}

var (
	spaRootRe  = regexp.MustCompile(`(?i)<div[^>]+id=["'](root|app|__next|__nuxt|svelte|q-app|ember-application)["'][^>]*>\s*</div>`)
	noscriptRe = regexp.MustCompile(`(?is)<noscript[^>]*>.*?(enable|requires?)\s+javascript.*?</noscript>`)
	multiNL    = regexp.MustCompile(`\n{3,}`)
)

// minTextRunes is the visible-text threshold under which a page that looks like a
// client-side-rendered shell is classified as csr_empty_shell.
const minTextRunes = 200

// Convert turns an HTML document into a Page. It never touches the network: the
// readability parser runs on the already fetched bytes.
func Convert(body []byte, pageURL *url.URL) Page {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return Page{Status: StatusParseErr}
	}
	meta := extractMeta(doc)
	p := Page{Title: meta.title, Summary: meta.description, Canonical: meta.canonical, Lang: meta.lang}

	bodyText := visibleText(doc)
	if looksLikeCSRShell(body, bodyText) {
		p.Status = StatusCSRShell
		return p
	}

	art, err := readability.FromDocument(doc, pageURL)
	var md string
	if err == nil && art.Node != nil {
		var buf bytes.Buffer
		if err := art.RenderHTML(&buf); err == nil {
			md, err = htmltomd.ConvertString(buf.String(), converter.WithDomain(pageURL.Scheme+"://"+pageURL.Host))
			if err != nil {
				md = ""
			}
		}
		if p.Title == "" {
			p.Title = art.Title()
		}
		if p.Summary == "" {
			p.Summary = art.Excerpt()
		}
	}
	if strings.TrimSpace(md) == "" {
		// Readability found no article; fall back to converting <main> or <body>.
		if n := findFirst(doc, "main"); n != nil {
			md = nodeToMarkdown(n, pageURL)
		} else if n := findFirst(doc, "body"); n != nil {
			md = nodeToMarkdown(n, pageURL)
		}
	}
	md = strings.TrimSpace(multiNL.ReplaceAllString(md, "\n\n"))
	if md == "" {
		p.Status = StatusParseErr
		return p
	}
	if p.Title == "" {
		p.Title = pageURL.Path
	}
	p.Title = collapseSpace(p.Title)
	p.Summary = truncateRunes(collapseSpace(p.Summary), 300)
	p.Markdown = "# " + p.Title + "\n\n" + stripLeadingTitle(md, p.Title) + "\n"
	p.Status = StatusOK
	return p
}

func nodeToMarkdown(n *html.Node, pageURL *url.URL) string {
	var buf bytes.Buffer
	if err := html.Render(&buf, n); err != nil {
		return ""
	}
	md, err := htmltomd.ConvertString(buf.String(), converter.WithDomain(pageURL.Scheme+"://"+pageURL.Host))
	if err != nil {
		return ""
	}
	return md
}

func stripLeadingTitle(md, title string) string {
	first, rest, _ := strings.Cut(md, "\n")
	t := strings.TrimSpace(strings.TrimLeft(first, "# "))
	if strings.EqualFold(t, strings.TrimSpace(title)) {
		return strings.TrimSpace(rest)
	}
	return md
}

func looksLikeCSRShell(raw []byte, text string) bool {
	n := len([]rune(strings.TrimSpace(text)))
	if n >= minTextRunes {
		return false
	}
	if spaRootRe.Match(raw) || noscriptRe.Match(raw) {
		return true
	}
	// Many scripts and almost no text is the typical SPA bootstrap page.
	return bytes.Count(bytes.ToLower(raw), []byte("<script")) >= 3 && n < 50
}

type pageMeta struct {
	title, description, canonical, lang string
}

func extractMeta(doc *html.Node) pageMeta {
	var m pageMeta
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "html":
				m.lang = attr(n, "lang")
			case "title":
				if m.title == "" && n.FirstChild != nil {
					m.title = n.FirstChild.Data
				}
			case "meta":
				name := strings.ToLower(attr(n, "name") + attr(n, "property"))
				if (name == "description" || name == "og:description") && m.description == "" {
					m.description = attr(n, "content")
				}
			case "link":
				if strings.EqualFold(attr(n, "rel"), "canonical") {
					m.canonical = attr(n, "href")
				}
			case "body":
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return m
}

func visibleText(doc *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "noscript", "template", "head", "svg":
				return
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(strings.TrimSpace(n.Data))
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return b.String()
}

func findFirst(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findFirst(c, tag); f != nil {
			return f
		}
	}
	return nil
}

func attr(n *html.Node, k string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, k) {
			return a.Val
		}
	}
	return ""
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// Hash returns the hex sha256 of b.
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
