package content

import (
	"net/url"
	"strings"
	"testing"
)

func TestConvertArticle(t *testing.T) {
	html := `<html lang="en"><head><title>Guide | Site</title><meta name="description" content="How to use it">
<link rel="canonical" href="https://shop.example.test/guide"></head><body><nav>menu menu menu</nav>
<article><h1>Guide | Site</h1><p>` + strings.Repeat("Real server-rendered content about widgets. ", 20) + `</p>
<h2>Setup</h2><ul><li>one</li><li>two</li></ul><pre><code>go run .</code></pre></article></body></html>`
	u, _ := url.Parse("https://shop.example.test/guide")
	p := Convert([]byte(html), u)
	if p.Status != StatusOK {
		t.Fatalf("status %s", p.Status)
	}
	if !strings.HasPrefix(p.Markdown, "# Guide | Site\n") || !strings.Contains(p.Markdown, "## Setup") || !strings.Contains(p.Markdown, "- one") {
		t.Fatalf("markdown:\n%s", p.Markdown)
	}
	if p.Summary != "How to use it" || p.Canonical != "https://shop.example.test/guide" || p.Lang != "en" {
		t.Fatalf("meta: %+v", p)
	}
	// Deterministic output (SPEC §2.2).
	if again := Convert([]byte(html), u); again.Markdown != p.Markdown {
		t.Fatal("conversion is not deterministic")
	}
}

func TestCSRShellDetection(t *testing.T) {
	u, _ := url.Parse("https://x.test/app")
	for name, html := range map[string]string{
		"react root": `<html><head><script src="/main.js"></script></head><body><div id="root"></div></body></html>`,
		"next":       `<html><body><div id="__next"></div><script src="a.js"></script></body></html>`,
		"noscript":   `<html><body><noscript>You need to enable JavaScript to run this app.</noscript><div id="x"></div></body></html>`,
		"scripts":    `<html><head><script>a</script><script>b</script><script>c</script></head><body>Loading…</body></html>`,
	} {
		if p := Convert([]byte(html), u); p.Status != StatusCSRShell {
			t.Errorf("%s: status %s", name, p.Status)
		}
	}
}

func TestPrefersMarkdown(t *testing.T) {
	for accept, want := range map[string]bool{
		"text/markdown":                             true,
		"text/markdown, text/html;q=0.9":            true,
		"text/html, text/markdown;q=0.5":            false,
		"text/html,application/xhtml+xml,*/*;q=0.8": false,
		"*/*":               false,
		"text/markdown;q=0": false,
		"text/plain, text/markdown;q=0.9, */*;q=0.1": true,
	} {
		if got := PrefersMarkdown(accept); got != want {
			t.Errorf("%q: %v want %v", accept, got, want)
		}
	}
}

func TestPaths(t *testing.T) {
	for in, want := range map[string]string{"/": "/index.md", "/docs/a": "/docs/a.md", "/docs/a/": "/docs/a.md"} {
		if got := MirrorPath(in); got != want {
			t.Errorf("MirrorPath(%s) = %s", in, got)
		}
	}
	for in, want := range map[string]string{"/docs/a": "docs", "/about": "general", "/": "general", "/Blog Posts/x": "blog-posts", "/full/x": "general"} {
		if got := SectionOf(in); got != want {
			t.Errorf("SectionOf(%s) = %s want %s", in, got, want)
		}
	}
	for _, p := range []string{"/llms.txt", "/llms-full.txt", "/llms-docs.txt"} {
		if !IsLLMSPath(p) {
			t.Errorf("%s", p)
		}
	}
	if IsLLMSPath("/llms-../x.txt") || IsLLMSPath("/llms.txt.bak") {
		t.Error("bad llms path accepted")
	}
}

func TestConvertShiftJISDualMetaAndJapaneseCSR(t *testing.T) {
	u, _ := url.Parse("https://jp.example.test/guide")
	jpDesc := "\u4e8c\u91cd\u5c5e\u6027\u306e\u8aac\u660e"
	jpBody := "\u65e5\u672c\u8a9e\u306e\u672c\u6587\u30c6\u30ad\u30b9\u30c8\u3067\u3059\u3002"
	jpTitle := "\u30c6\u30b9\u30c8"
	// Dual name+property meta tag must preserve description.
	dualMeta := `<!doctype html><html lang="ja"><head><title>` + jpTitle + `</title><meta name="description" property="og:description" content="` + jpDesc + `"></head><body><article><h1>` + jpTitle + `</h1><p>` + strings.Repeat(jpBody, 20) + `</p></article></body></html>`
	p := Convert([]byte(dualMeta), u)
	if p.Status != StatusOK || p.Summary != jpDesc {
		t.Fatalf("dual meta failed: status=%s summary=%q", p.Status, p.Summary)
	}

	// Shift_JIS encoded Japanese HTML ("Nihongo Tesuto").
	jpWordUTF8 := "\u65e5\u672c\u8a9e\u30c6\u30b9\u30c8"
	sjisWord := []byte{0x93, 0xFA, 0x96, 0x7B, 0x8C, 0xEA, 0x83, 0x65, 0x83, 0x58, 0x83, 0x67}
	var sjisDoc []byte
	sjisDoc = append(sjisDoc, []byte(`<html><head><meta charset="Shift_JIS"><title>`)...)
	sjisDoc = append(sjisDoc, sjisWord...)
	sjisDoc = append(sjisDoc, []byte(`</title></head><body><article><h1>`)...)
	sjisDoc = append(sjisDoc, sjisWord...)
	sjisDoc = append(sjisDoc, []byte(`</h1><p>`)...)
	for i := 0; i < 30; i++ {
		sjisDoc = append(sjisDoc, sjisWord...)
		sjisDoc = append(sjisDoc, ' ')
	}
	sjisDoc = append(sjisDoc, []byte(`</p></article></body></html>`)...)
	ps := ConvertWithContentType(sjisDoc, "text/html; charset=Shift_JIS", u)
	if ps.Status != StatusOK || !strings.Contains(ps.Title, jpWordUTF8) || !strings.Contains(ps.Markdown, jpWordUTF8) {
		t.Fatalf("Shift_JIS decode failed: status=%s title=%q md=%q", ps.Status, ps.Title, ps.Markdown)
	}

	// Japanese noscript CSR shell ("JavaScript wo yuukou ni shite kudasai").
	jpCSR := `<html><body><noscript>JavaScript` + "\u3092\u6709\u52b9\u306b\u3057\u3066\u304f\u3060\u3055\u3044\u3002" + `</noscript><div id="mount"></div></body></html>`
	if pc := Convert([]byte(jpCSR), u); pc.Status != StatusCSRShell {
		t.Fatalf("Japanese CSR shell not detected: status=%s", pc.Status)
	}
}
