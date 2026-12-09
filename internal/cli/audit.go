package cli

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/netguard"
)

func init() {
	register(&Command{
		Name:  "audit",
		Short: "Check how ready a site is for AI agents (profiles: api, store, docs, wordpress)",
		Usage: "URL [--profile auto|api|store|docs|wordpress] [--mcp-path /mcp] [--paid-path /api/...] [--json] [--allow-private]",
		Run:   runAudit,
	})
}

// Audit profiles (SPEC §1.1 segments; WordPress/WooCommerce is the common
// non-Shopify store stack and gets its own profile).
const (
	ProfileAPI       = "api"
	ProfileStore     = "store"
	ProfileDocs      = "docs"
	ProfileWordPress = "wordpress"
)

// AuditProfiles lists the profiles in display order.
var AuditProfiles = []string{ProfileAPI, ProfileStore, ProfileDocs, ProfileWordPress}

// Check results.
const (
	StatusPass = "pass"
	StatusWarn = "warn"
	StatusFail = "fail"
	StatusInfo = "info" // reported, never scored
	StatusSkip = "skip" // not checked (missing input)
)

// AuditCheck is one finding.
type AuditCheck struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Detail   string   `json:"detail"`
	Profiles []string `json:"profiles"` // profiles where this check is scored
	Weight   int      `json:"weight"`
	Fix      string   `json:"fix,omitempty"`
}

// AuditReport is the result of an audit.
type AuditReport struct {
	URL        string         `json:"url"`
	Profile    string         `json:"profile"`
	Detected   string         `json:"detected_profile"`
	Checks     []AuditCheck   `json:"checks"`
	Scores     map[string]int `json:"scores"` // 0-100 per profile
	Boundaries []string       `json:"honest_boundaries"`
	Duration   float64        `json:"seconds"`
}

// HonestBoundaries is SPEC §1.2, printed by every audit.
var HonestBoundaries = []string{
	"Protocol readiness is not a buy button: serving /.well-known/ucp, /acp/* and a product feed covers the technical protocol requirements, " +
		"but a native checkout inside ChatGPT or Google also requires merchant registration (a partner application and feed submission to OpenAI/Stripe for ACP; " +
		"linking Google Merchant Center for UCP).",
	"x402 enforces payment on every configured API endpoint, MCP tool, data export and paid resource regardless of User-Agent. " +
		"Public HTML pages left open to humans cannot be protected with 402 from a scraper that fully imitates Chrome without also showing a paywall to real visitors.",
}

// AuditOptions configures an audit.
type AuditOptions struct {
	Profile  string // "auto" or one of AuditProfiles
	MCPPath  string
	PaidPath string
	Client   *http.Client
	MaxPages int // sitemap pages sampled for JSON-LD
}

var aiBots = []string{"GPTBot", "OAI-SearchBot", "ChatGPT-User", "ClaudeBot", "Claude-User", "PerplexityBot", "Google-Extended", "Applebot-Extended", "CCBot"}

type fetched struct {
	status   int
	header   http.Header
	body     []byte
	finalURL *url.URL
	err      error
}

type auditor struct {
	ctx    context.Context
	base   *url.URL
	client *http.Client
	cache  map[string]*fetched
}

const auditUA = "AgentGate-Audit/1.0 (+https://github.com/ronskii2/agentgate)"

func (a *auditor) get(path string, hdr map[string]string) *fetched {
	key := path + "|" + fmt.Sprint(hdr)
	if f, ok := a.cache[key]; ok {
		return f
	}
	u := a.base.ResolveReference(&url.URL{Path: path})
	if p, q, ok := strings.Cut(path, "?"); ok {
		u = a.base.ResolveReference(&url.URL{Path: p, RawQuery: q})
	}
	f := &fetched{}
	req, err := http.NewRequestWithContext(a.ctx, http.MethodGet, u.String(), nil)
	if err == nil {
		req.Header.Set("User-Agent", auditUA)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		var resp *http.Response
		if resp, err = a.client.Do(req); err == nil {
			f.status, f.header, f.finalURL = resp.StatusCode, resp.Header, resp.Request.URL
			f.body, _ = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			resp.Body.Close()
		}
	}
	f.err = err
	a.cache[key] = f
	return f
}

func (a *auditor) post(path string, hdr map[string]string, body []byte) *fetched {
	u := a.base.ResolveReference(&url.URL{Path: path})
	f := &fetched{}
	req, err := http.NewRequestWithContext(a.ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err == nil {
		req.Header.Set("User-Agent", auditUA)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		var resp *http.Response
		if resp, err = a.client.Do(req); err == nil {
			f.status, f.header = resp.StatusCode, resp.Header
			f.body, _ = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
		}
	}
	f.err = err
	return f
}

func (f *fetched) ok() bool { return f.err == nil && f.status == http.StatusOK }

func (f *fetched) ctype() string {
	if f.header == nil {
		return ""
	}
	return strings.ToLower(f.header.Get("Content-Type"))
}

func (f *fetched) describe() string {
	if f.err != nil {
		return "request failed: " + f.err.Error()
	}
	return fmt.Sprintf("HTTP %d", f.status)
}

// RunAudit audits a site.
func RunAudit(ctx context.Context, rawURL string, o AuditOptions) (*AuditReport, error) {
	start := time.Now()
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("URL must be http(s)://host[/]")
	}
	u.Path, u.RawQuery, u.Fragment = "/", "", ""
	a := &auditor{ctx: ctx, base: u, client: o.Client, cache: map[string]*fetched{}}
	if o.MaxPages <= 0 {
		o.MaxPages = 15
	}
	if o.MCPPath == "" {
		o.MCPPath = "/mcp"
	}
	all := AuditProfiles
	docsish := []string{ProfileDocs, ProfileStore, ProfileWordPress, ProfileAPI}
	storeish := []string{ProfileStore, ProfileWordPress}
	r := &AuditReport{URL: u.String(), Boundaries: HonestBoundaries}
	add := func(c AuditCheck) { r.Checks = append(r.Checks, c) }

	home := a.get("/", nil)
	if home.err != nil {
		return nil, fmt.Errorf("cannot fetch %s: %w", u, home.err)
	}
	if home.finalURL != nil && (home.finalURL.Scheme == "https" || home.finalURL.Scheme == "http") && home.finalURL.Host != "" {
		if !strings.EqualFold(home.finalURL.Host, a.base.Host) || home.finalURL.Scheme != a.base.Scheme {
			a.base = &url.URL{Scheme: home.finalURL.Scheme, Host: home.finalURL.Host, Path: "/"}
			u = a.base
			r.URL = u.String()
			a.cache = map[string]*fetched{}
		}
	}

	// Transport.
	if u.Scheme == "https" {
		add(AuditCheck{ID: "https", Title: "Served over HTTPS", Status: StatusPass, Profiles: all, Weight: 2})
	} else {
		add(AuditCheck{ID: "https", Title: "Served over HTTPS", Status: StatusFail, Detail: "agents and payment protocols require TLS", Profiles: all, Weight: 2,
			Fix: "terminate TLS (front_proxy mode obtains certificates automatically)"})
	}

	// robots.txt and sitemaps.
	robots := a.get("/robots.txt", nil)
	var sitemaps []string
	if robots.ok() {
		blocked := robotsBlocked(string(robots.body))
		for _, line := range strings.Split(string(robots.body), "\n") {
			if k, v, ok := strings.Cut(strings.TrimSpace(line), ":"); ok && strings.EqualFold(strings.TrimSpace(k), "sitemap") {
				sitemaps = append(sitemaps, strings.TrimSpace(v))
			}
		}
		add(AuditCheck{ID: "robots", Title: "robots.txt", Status: StatusPass, Profiles: all, Weight: 1})
		detail := "no AI crawler is disallowed site-wide"
		if len(blocked) > 0 {
			detail = "disallowed site-wide: " + strings.Join(blocked, ", ") + " — this is the site owner's choice and is not scored"
		}
		add(AuditCheck{ID: "robots_ai", Title: "AI crawler policy in robots.txt", Status: StatusInfo, Detail: detail, Profiles: nil})
	} else {
		add(AuditCheck{ID: "robots", Title: "robots.txt", Status: StatusWarn, Detail: robots.describe(), Profiles: all, Weight: 1,
			Fix: "publish /robots.txt with a Sitemap: line"})
	}
	if len(sitemaps) == 0 {
		sitemaps = []string{a.base.ResolveReference(&url.URL{Path: "/sitemap.xml"}).String()}
	}
	pages := a.samplePages(sitemaps, o.MaxPages)
	if len(pages) > 0 {
		add(AuditCheck{ID: "sitemap", Title: "XML sitemap", Status: StatusPass, Detail: fmt.Sprintf("%d page(s) sampled", len(pages)), Profiles: docsish, Weight: 2})
	} else {
		add(AuditCheck{ID: "sitemap", Title: "XML sitemap", Status: StatusWarn, Detail: "no sitemap found (robots.txt Sitemap: or /sitemap.xml)", Profiles: docsish, Weight: 2,
			Fix: "publish a sitemap; AgentGate indexes pages from it"})
	}

	// Content layer.
	llms := a.get("/llms.txt", nil)
	llmsBody := bytes.TrimPrefix(llms.body, []byte{0xEF, 0xBB, 0xBF})
	switch {
	case llms.ok() && bytes.HasPrefix(bytes.TrimSpace(llmsBody), []byte("# ")):
		add(AuditCheck{ID: "llms_txt", Title: "/llms.txt", Status: StatusPass, Detail: fmt.Sprintf("%d bytes", len(llms.body)), Profiles: docsish, Weight: 3})
	case llms.ok():
		add(AuditCheck{ID: "llms_txt", Title: "/llms.txt", Status: StatusWarn, Detail: "present but does not start with an H1 title (\"# Name\")", Profiles: docsish, Weight: 3,
			Fix: "AgentGate generates /llms.txt from your sitemap"})
	default:
		add(AuditCheck{ID: "llms_txt", Title: "/llms.txt", Status: StatusFail, Detail: llms.describe(), Profiles: docsish, Weight: 3,
			Fix: "AgentGate generates /llms.txt, /llms-full.txt and per-section files from your sitemap"})
	}
	md := a.get("/", map[string]string{"Accept": "text/markdown"})
	vary := strings.ToLower(strings.Join(md.header.Values("Vary"), ","))
	switch {
	case md.ok() && strings.HasPrefix(md.ctype(), "text/markdown") && strings.Contains(vary, "accept"):
		add(AuditCheck{ID: "markdown", Title: "Markdown for agents (Accept: text/markdown)", Status: StatusPass, Profiles: docsish, Weight: 3})
	case md.ok() && strings.HasPrefix(md.ctype(), "text/markdown"):
		add(AuditCheck{ID: "markdown", Title: "Markdown for agents (Accept: text/markdown)", Status: StatusWarn,
			Detail: "Markdown is negotiated without Vary: Accept — a shared cache can serve Markdown to browsers (cache poisoning)", Profiles: docsish, Weight: 3,
			Fix: "AgentGate serves negotiated Markdown with Vary: Accept, or .md mirrors"})
	default:
		add(AuditCheck{ID: "markdown", Title: "Markdown for agents (Accept: text/markdown)", Status: StatusFail, Detail: "the home page is served as " + orDash(md.ctype()),
			Profiles: docsish, Weight: 3, Fix: "AgentGate serves clean Markdown and .md mirrors of indexed pages (saves agents most of the HTML tokens)"})
	}

	// Structured data.
	products, productPage := 0, ""
	for _, p := range append([]string{u.String()}, pages...) {
		f := a.getAbs(p)
		if !f.ok() || !strings.Contains(f.ctype(), "html") {
			continue
		}
		if n := len(commerce.ExtractJSONLD(f.body, p, "")); n > 0 {
			products += n
			if productPage == "" {
				productPage = p
			}
		}
	}
	if products > 0 {
		add(AuditCheck{ID: "jsonld_product", Title: "schema.org Product markup", Status: StatusPass,
			Detail: fmt.Sprintf("%d offer(s) with a price on sampled pages (e.g. %s)", products, productPage), Profiles: storeish, Weight: 3})
	} else {
		add(AuditCheck{ID: "jsonld_product", Title: "schema.org Product markup", Status: StatusFail, Detail: "no Product with an offer price on sampled pages",
			Profiles: storeish, Weight: 3, Fix: "add JSON-LD Product markup, or use the woocommerce / webhook catalog driver"})
	}

	// Commerce protocols.
	ucp := a.get("/.well-known/ucp", nil)
	var ucpDoc struct {
		UCP struct {
			Version  string         `json:"version"`
			Services map[string]any `json:"services"`
		} `json:"ucp"`
		Keys []any `json:"keys"`
	}
	switch {
	case ucp.ok() && json.Unmarshal(ucp.body, &ucpDoc) == nil && ucpDoc.UCP.Version != "":
		add(AuditCheck{ID: "ucp", Title: "UCP profile (/.well-known/ucp)", Status: StatusPass,
			Detail: fmt.Sprintf("version %s, %d service(s), %d signing key(s)", ucpDoc.UCP.Version, len(ucpDoc.UCP.Services), len(ucpDoc.Keys)), Profiles: storeish, Weight: 3})
	default:
		add(AuditCheck{ID: "ucp", Title: "UCP profile (/.well-known/ucp)", Status: StatusFail, Detail: ucp.describe(), Profiles: storeish, Weight: 3,
			Fix: "enable commerce.protocols: [ucp] in agentgate.yaml"})
	}
	acp := a.get("/.well-known/acp.json", nil)
	var acpDoc map[string]any
	switch {
	case acp.ok() && json.Unmarshal(acp.body, &acpDoc) == nil && acpDoc["api_base_url"] != nil:
		add(AuditCheck{ID: "acp", Title: "ACP discovery (/.well-known/acp.json)", Status: StatusPass, Detail: fmt.Sprint("api_base_url ", acpDoc["api_base_url"]), Profiles: storeish, Weight: 3})
	default:
		add(AuditCheck{ID: "acp", Title: "ACP discovery (/.well-known/acp.json)", Status: StatusFail, Detail: acp.describe(), Profiles: storeish, Weight: 3,
			Fix: "enable commerce.protocols: [acp] in agentgate.yaml"})
	}

	// WordPress / WooCommerce.
	wp := a.get("/wp-json/", nil)
	isWP := wp.ok() && strings.Contains(wp.ctype(), "json")
	woo := a.get("/wp-json/wc/store/v1/products?per_page=1", nil)
	isWoo := woo.ok() && strings.Contains(woo.ctype(), "json")
	switch {
	case isWoo:
		add(AuditCheck{ID: "woocommerce", Title: "WooCommerce Store API", Status: StatusPass, Detail: "public product endpoint reachable — the woocommerce driver can sync the catalog and price carts",
			Profiles: []string{ProfileWordPress}, Weight: 2})
	case isWP:
		add(AuditCheck{ID: "woocommerce", Title: "WooCommerce Store API", Status: StatusWarn, Detail: "WordPress REST API found, WooCommerce Store API not reachable",
			Profiles: []string{ProfileWordPress}, Weight: 2, Fix: "install WooCommerce, or use the json_ld driver for a read-only catalog"})
	default:
		add(AuditCheck{ID: "woocommerce", Title: "WooCommerce Store API", Status: StatusFail, Detail: wp.describe() + " on /wp-json/",
			Profiles: []string{ProfileWordPress}, Weight: 2})
	}

	// Tools: OpenAPI and MCP.
	openapi := ""
	for _, p := range []string{"/openapi.json", "/openapi.yaml", "/.well-known/openapi.json", "/api/openapi.json", "/swagger.json"} {
		if f := a.get(p, nil); f.ok() && !strings.Contains(f.ctype(), "html") &&
			(bytes.Contains(f.body, []byte(`"openapi"`)) || bytes.Contains(f.body, []byte("openapi:")) || bytes.Contains(f.body, []byte(`"swagger"`))) {
			openapi = p
			break
		}
	}
	if openapi != "" {
		add(AuditCheck{ID: "openapi", Title: "OpenAPI description", Status: StatusPass, Detail: openapi, Profiles: []string{ProfileAPI}, Weight: 2})
	} else {
		add(AuditCheck{ID: "openapi", Title: "OpenAPI description", Status: StatusWarn, Detail: "not found at common paths (it may exist privately)", Profiles: []string{ProfileAPI}, Weight: 2,
			Fix: "give AgentGate your OpenAPI file (mcp.openapi_spec) to publish read-only tools over MCP"})
	}
	initReq := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"agentgate-audit","version":"1"}}}`)
	mcp := a.post(o.MCPPath, map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"}, initReq)
	switch {
	case mcp.err == nil && mcp.status == 200 && bytes.Contains(mcp.body, []byte(`"protocolVersion"`)):
		add(AuditCheck{ID: "mcp", Title: "MCP server (Streamable HTTP)", Status: StatusPass, Detail: o.MCPPath, Profiles: []string{ProfileAPI, ProfileDocs, ProfileStore, ProfileWordPress}, Weight: 2})
	default:
		add(AuditCheck{ID: "mcp", Title: "MCP server (Streamable HTTP)", Status: StatusFail, Detail: mcp.describe() + " on " + o.MCPPath,
			Profiles: []string{ProfileAPI, ProfileDocs, ProfileStore, ProfileWordPress}, Weight: 2, Fix: "enable mcp in agentgate.yaml (docs and catalog search, OpenAPI tools)"})
	}

	// x402.
	if o.PaidPath == "" {
		add(AuditCheck{ID: "x402", Title: "x402 payment on a paid route", Status: StatusSkip, Detail: "pass --paid-path /your/paid/route to check it", Profiles: []string{ProfileAPI}})
	} else {
		f := a.get(o.PaidPath, nil)
		pr := ""
		if f.header != nil {
			pr = f.header.Get("PAYMENT-REQUIRED")
		}
		switch {
		case f.status == http.StatusPaymentRequired && pr != "":
			add(AuditCheck{ID: "x402", Title: "x402 payment on a paid route", Status: StatusPass, Detail: "402 with PAYMENT-REQUIRED (x402 v2)", Profiles: []string{ProfileAPI}, Weight: 3})
		case f.status == http.StatusPaymentRequired:
			add(AuditCheck{ID: "x402", Title: "x402 payment on a paid route", Status: StatusWarn, Detail: "402 without a PAYMENT-REQUIRED header (x402 v1 body only?)", Profiles: []string{ProfileAPI}, Weight: 3})
		default:
			add(AuditCheck{ID: "x402", Title: "x402 payment on a paid route", Status: StatusFail, Detail: f.describe() + " on " + o.PaidPath, Profiles: []string{ProfileAPI}, Weight: 3,
				Fix: "add an x402.rules entry for this route"})
		}
	}

	// Profile detection and scores.
	switch {
	case isWP || isWoo:
		r.Detected = ProfileWordPress
	case products > 0 || ucpDoc.UCP.Version != "" || acp.ok():
		r.Detected = ProfileStore
	case openapi != "" || o.PaidPath != "":
		r.Detected = ProfileAPI
	default:
		r.Detected = ProfileDocs
	}
	r.Profile = o.Profile
	if r.Profile == "" || r.Profile == "auto" {
		r.Profile = r.Detected
	}
	r.Scores = map[string]int{}
	for _, p := range AuditProfiles {
		got, total := 0, 0
		for _, c := range r.Checks {
			if c.Weight == 0 || !contains(c.Profiles, p) || c.Status == StatusInfo || c.Status == StatusSkip {
				continue
			}
			total += 2 * c.Weight
			switch c.Status {
			case StatusPass:
				got += 2 * c.Weight
			case StatusWarn:
				got += c.Weight
			}
		}
		if total > 0 {
			r.Scores[p] = got * 100 / total
		}
	}
	r.Duration = time.Since(start).Seconds()
	return r, nil
}

func (a *auditor) getAbs(raw string) *fetched {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Hostname(), a.base.Hostname()) {
		return &fetched{err: fmt.Errorf("off-site URL")}
	}
	p := u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return a.get(p, nil)
}

var locRe = regexp.MustCompile(`<loc>\s*([^<\s]+)\s*</loc>`)

// samplePages reads sitemaps (one level of sitemap index) and returns up to max
// same-host page URLs.
func (a *auditor) samplePages(sitemaps []string, max int) []string {
	var pages []string
	seen := map[string]bool{}
	queue := sitemaps
	for depth := 0; depth < 2 && len(queue) > 0 && len(pages) < max; depth++ {
		var next []string
		for _, sm := range queue {
			f := a.getAbs(sm)
			if !f.ok() {
				continue
			}
			body := f.body
			if len(body) > 2 && body[0] == 0x1f && body[1] == 0x8b {
				if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
					if dec, err := io.ReadAll(io.LimitReader(zr, 10<<20)); err == nil {
						body = dec
					}
					_ = zr.Close()
				}
			}
			isIndex := bytes.Contains(body, []byte("<sitemapindex"))
			for _, m := range locRe.FindAllSubmatch(body, -1) {
				loc := string(m[1])
				if seen[loc] {
					continue
				}
				seen[loc] = true
				if isIndex {
					next = append(next, loc)
				} else if len(pages) < max {
					if u, err := url.Parse(loc); err == nil && strings.EqualFold(u.Hostname(), a.base.Hostname()) {
						pages = append(pages, loc)
					}
				}
			}
		}
		queue = next
	}
	return pages
}

// robotsBlocked returns AI crawlers disallowed from "/" (by name or by "*").
func robotsBlocked(robots string) []string {
	groups := map[string]bool{} // agent -> disallow all
	var agents []string
	inRules := false
	sc := bufio.NewScanner(strings.NewReader(robots))
	for sc.Scan() {
		line := strings.TrimSpace(strings.SplitN(sc.Text(), "#", 2)[0])
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		switch k {
		case "user-agent":
			if inRules {
				agents, inRules = nil, false
			}
			agents = append(agents, strings.ToLower(v))
		case "disallow", "allow":
			inRules = true
			for _, ag := range agents {
				if k == "disallow" && v == "/" {
					groups[ag] = true
				} else if k == "allow" && v == "/" {
					groups[ag] = false
				} else if _, ok := groups[ag]; !ok {
					groups[ag] = false
				}
			}
		}
	}
	var out []string
	for _, b := range aiBots {
		block, named := groups[strings.ToLower(b)]
		if !named {
			block = groups["*"]
		}
		if block {
			out = append(out, b)
		}
	}
	return out
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func runAudit(args []string, out io.Writer) int {
	var target string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		target, args = args[0], args[1:]
	}
	fs := newFlags("audit", out, "URL [flags]")
	profile := fs.String("profile", "auto", "auto | api | store | docs | wordpress")
	mcpPath := fs.String("mcp-path", "/mcp", "MCP endpoint path to probe")
	paidPath := fs.String("paid-path", "", "a route that should answer 402 (x402)")
	asJSON := fs.Bool("json", false, "print JSON")
	allowPrivate := fs.Bool("allow-private", false, "allow private and loopback addresses (staging sites)")
	insecure := fs.Bool("insecure", false, "with --allow-private: skip TLS certificate verification (local test beds with an internal CA)")
	timeout := fs.Duration("timeout", 60*time.Second, "overall timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *insecure && !*allowPrivate {
		fmt.Fprintln(out, styleErr.Render("error:"), "--insecure is only available together with --allow-private")
		return 2
	}
	if target == "" && fs.NArg() > 0 {
		target = fs.Arg(0)
	}
	if target == "" {
		fs.Usage()
		return 2
	}
	if *profile != "auto" && !contains(AuditProfiles, *profile) {
		fmt.Fprintln(out, styleErr.Render("error:"), "--profile must be auto, api, store, docs or wordpress")
		return 2
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	client := AuditClient(*allowPrivate)
	if tr, ok := client.Transport.(*http.Transport); ok && *insecure {
		tr = tr.Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicit operator opt-in for local test beds
		client = &http.Client{Timeout: client.Timeout, Transport: tr, CheckRedirect: client.CheckRedirect, Jar: client.Jar}
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	r, err := RunAudit(ctx, target, AuditOptions{Profile: *profile, MCPPath: *mcpPath, PaidPath: *paidPath, Client: client})
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(r)
		return 0
	}
	r.Print(out)
	return 0
}

// AuditClient returns the HTTP client for audits. By default only public
// addresses are reachable (the target may redirect anywhere). Tests replace it.
var AuditClient = func(allowPrivate bool) *http.Client {
	jar, _ := cookiejar.New(nil)
	if allowPrivate {
		return &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: nil}, Jar: jar}
	}
	c := netguard.Client(netguard.Options{Timeout: 15 * time.Second, AllowHTTP: true, MaxRedirects: 10})
	c.Jar = jar
	return c
}

// Print renders the report for a terminal.
func (r *AuditReport) Print(out io.Writer) {
	fmt.Fprintf(out, "%s %s\n", styleTitle.Render("agentgate audit"), r.URL)
	det := ""
	if r.Detected != r.Profile {
		det = " (detected: " + r.Detected + ")"
	}
	fmt.Fprintf(out, "profile: %s%s\n\n", r.Profile, det)
	checks := append([]AuditCheck(nil), r.Checks...)
	sort.SliceStable(checks, func(i, j int) bool {
		return contains(checks[i].Profiles, r.Profile) && !contains(checks[j].Profiles, r.Profile)
	})
	for _, c := range checks {
		mark := map[string]string{StatusPass: styleOK.Render("✓"), StatusWarn: styleWarn.Render("!"), StatusFail: styleErr.Render("✗"),
			StatusInfo: styleDim.Render("i"), StatusSkip: styleDim.Render("-")}[c.Status]
		title := c.Title
		if c.Weight > 0 && !contains(c.Profiles, r.Profile) {
			title += styleDim.Render(" (n/a for " + r.Profile + ", not scored)")
		}
		fmt.Fprintf(out, " %s %s\n", mark, title)
		if c.Detail != "" {
			fmt.Fprintf(out, "     %s\n", styleDim.Render(c.Detail))
		}
		if c.Fix != "" && (c.Status == StatusFail || c.Status == StatusWarn) && contains(c.Profiles, r.Profile) {
			fmt.Fprintf(out, "     → %s\n", c.Fix)
		}
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "%s %d/100 for the %s profile", styleTitle.Render("Readiness:"), r.Scores[r.Profile], r.Profile)
	var others []string
	for _, p := range AuditProfiles {
		if p != r.Profile {
			others = append(others, fmt.Sprintf("%s %d", p, r.Scores[p]))
		}
	}
	fmt.Fprintf(out, "  %s\n", styleDim.Render("(other profiles: "+strings.Join(others, ", ")+")"))
	fmt.Fprintln(out, styleDim.Render("The score only counts checks that apply to this kind of site; nothing else is penalized."))
	fmt.Fprintln(out)
	fmt.Fprintln(out, styleTitle.Render("Honest boundaries"))
	for _, b := range r.Boundaries {
		fmt.Fprintf(out, " • %s\n", b)
	}
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Next: agentgate init --domain %s --profile %s\n", strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(r.URL, "https://"), "http://"), "/"), r.Profile)
}
