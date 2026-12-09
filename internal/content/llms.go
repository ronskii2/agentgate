package content

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

var errNoSection = errors.New("no such section")

type entry struct {
	path, title, summary, section, canonical, policy string
	priority                                         int
}

// entries lists the indexed pages without their Markdown bodies: a site with
// 10,000 pages would otherwise load every document to render a link list
// (SPEC §8.1 memory budget). Bodies are read one at a time by body().
func (s *Service) entries(ctx context.Context) ([]entry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT path, title, summary, section, canonical_url, access_policy, priority
		FROM resources WHERE render_status = 'ok' AND access_policy != 'excluded'
		ORDER BY section, priority DESC, path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.path, &e.title, &e.summary, &e.section, &e.canonical, &e.policy, &e.priority); err != nil {
			return nil, err
		}
		if s.Policy != nil {
			e.policy = s.Policy(e.path)
			if e.policy == "excluded" {
				continue
			}
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// body returns the Markdown body of an indexed page.
func (s *Service) body(ctx context.Context, path string) (string, error) {
	var md string
	err := s.DB.QueryRowContext(ctx, `SELECT markdown_body FROM resources WHERE path = ?`, path).Scan(&md)
	return md, err
}

// bodySize returns the length of a page's Markdown body without reading it.
func (s *Service) bodySize(ctx context.Context, path string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT length(CAST(markdown_body AS BLOB)) FROM resources WHERE path = ?`, path).Scan(&n)
	return n, err
}

func (s *Service) header(ctx context.Context, b *bytes.Buffer) {
	title, desc := s.Title, s.Description
	if title == "" {
		title, _, _ = s.DB.GetKV(ctx, "site_title")
	}
	if desc == "" {
		desc, _, _ = s.DB.GetKV(ctx, "site_description")
	}
	if title == "" {
		title = "Site index"
	}
	fmt.Fprintf(b, "# %s\n\n", oneLine(title))
	if desc != "" {
		fmt.Fprintf(b, "> %s\n\n", oneLine(desc))
	}
}

// buildIndex renders /llms.txt in the llmstxt.org format: H1 title, blockquote
// summary, then one H2 per section with links to the Markdown mirrors.
func (s *Service) buildIndex(ctx context.Context, baseURL string) ([]byte, error) {
	es, err := s.entries(ctx)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	s.header(ctx, &b)
	b.WriteString("Markdown versions of the pages below are available at the linked `.md` URLs. ")
	fmt.Fprintf(&b, "Complete text: [%s/llms-full.txt](%s/llms-full.txt).\n", baseURL, baseURL)
	section := ""
	for _, e := range es {
		if e.section != section {
			section = e.section
			fmt.Fprintf(&b, "\n## %s\n\n", sectionTitle(section))
			fmt.Fprintf(&b, "- [Full section text](%s/llms-%s.txt)\n", baseURL, section)
		}
		link := baseURL + MirrorPath(e.path)
		line := fmt.Sprintf("- [%s](%s)", oneLine(e.title), link)
		if e.summary != "" {
			line += ": " + oneLine(e.summary)
		}
		if e.policy == "x402" {
			line += " (paid via x402)"
		}
		b.WriteString(line + "\n")
	}
	return b.Bytes(), nil
}

// buildFull renders /llms-full.txt (section == "") or /llms-{section}.txt. The output
// never exceeds MaxFullBytes; documents that do not fit are listed as links instead.
func (s *Service) buildFull(ctx context.Context, baseURL, section string) ([]byte, error) {
	es, err := s.entries(ctx)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	s.header(ctx, &b)
	found := false
	var skipped []entry
	sections := map[string]bool{}
	for _, e := range es {
		sections[e.section] = true
		if section != "" && e.section != section {
			continue
		}
		found = true
		if e.policy == "x402" {
			skipped = append(skipped, e)
			continue
		}
		// Reserve room for the footer that lists omitted documents. The size check
		// comes first so that bodies that cannot fit are never loaded.
		limit := s.MaxFullBytes - 4096
		n, err := s.bodySize(ctx, e.path)
		if err != nil {
			return nil, err
		}
		if b.Len()+n+len(e.canonical)+20 > limit {
			skipped = append(skipped, e)
			continue
		}
		md, err := s.body(ctx, e.path)
		if err != nil {
			return nil, err
		}
		doc := fmt.Sprintf("\n---\n\nSource: %s\n\n%s\n", e.canonical, strings.TrimSpace(md))
		if b.Len()+len(doc) > limit {
			skipped = append(skipped, e)
			continue
		}
		b.WriteString(doc)
	}
	if section != "" && !found {
		return nil, errNoSection
	}
	if len(skipped) > 0 {
		b.WriteString("\n---\n\n## Not included\n\n")
		if section == "" {
			b.WriteString("This file is capped in size. Per-section files:\n\n")
			secs := make([]string, 0, len(sections))
			for sec := range sections {
				secs = append(secs, sec)
			}
			sort.Strings(secs)
			for _, sec := range secs {
				fmt.Fprintf(&b, "- %s/llms-%s.txt\n", baseURL, sec)
			}
			b.WriteString("\n")
		}
		for _, e := range skipped {
			line := fmt.Sprintf("- [%s](%s%s)", oneLine(e.title), baseURL, MirrorPath(e.path))
			if e.policy == "x402" {
				line += " (paid via x402)"
			}
			if b.Len()+len(line)+1 > s.MaxFullBytes {
				break
			}
			b.WriteString(line + "\n")
		}
	}
	out := b.Bytes()
	if len(out) > s.MaxFullBytes {
		out = truncateUTF8Bytes(out, s.MaxFullBytes)
	}
	return out, nil
}

// truncateUTF8Bytes caps b to at most max bytes without splitting a multi-byte UTF-8 rune.
func truncateUTF8Bytes(b []byte, max int) []byte {
	if len(b) <= max {
		return b
	}
	n := max
	for n > 0 && !utf8.RuneStart(b[n]) {
		n--
	}
	return b[:n]
}

func sectionTitle(s string) string {
	if s == "" {
		return "General"
	}
	return strings.ToUpper(s[:1]) + strings.ReplaceAll(s[1:], "-", " ")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
