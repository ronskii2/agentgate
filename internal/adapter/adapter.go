// Package adapter converts agentgate.yaml into Caddy JSON (SPEC §7.3 Phase 1).
//
// The YAML is first rendered into a Caddyfile so that Caddy's own directives
// (reverse_proxy, php_fastcgi, trusted_proxies, bind, metrics, log filters) do the
// heavy lifting, then adapted with the standard Caddyfile adapter. Finally the parsed
// AgentGate configuration is attached as the "agentgate" app.
package adapter

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"github.com/caddyserver/caddy/v2/caddyconfig"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"

	"github.com/ronskii2/agentgate/internal/config"
)

// Name is the adapter name: `agentgate run --adapter agentgate --config agentgate.yaml`.
const Name = "agentgate"

// DefaultInternalListen is the loopback listener used for AgentGate's own fetches of
// php_fastcgi sites (there is no upstream HTTP port to fetch from in that case).
const DefaultInternalListen = "127.0.0.1:8788"

func init() {
	caddyconfig.RegisterAdapter(Name, Adapter{})
}

// Adapter implements caddyconfig.Adapter.
type Adapter struct{}

// Adapt converts agentgate.yaml bytes into Caddy JSON.
func (Adapter) Adapt(body []byte, options map[string]any) ([]byte, []caddyconfig.Warning, error) {
	cfg, err := config.Parse(body)
	if err != nil {
		return nil, nil, err
	}
	// Caddy passes the config file name; relative paths are resolved against it.
	if fn, ok := options["filename"].(string); ok && fn != "" {
		if abs, err := filepath.Abs(fn); err == nil {
			cfg.ResolvePaths(filepath.Dir(abs))
		}
	}
	issues := cfg.Validate()
	var warns []caddyconfig.Warning
	for _, w := range issues.Warnings {
		warns = append(warns, caddyconfig.Warning{File: "agentgate.yaml", Message: w})
	}
	if err := issues.Err(); err != nil {
		return nil, warns, err
	}
	out, cw, err := Build(cfg)
	return out, append(warns, cw...), err
}

// SensitiveRequestHeaders are removed from access logs (SPEC §5.6.3).
var SensitiveRequestHeaders = []string{
	"Authorization", "Proxy-Authorization", "Cookie",
	"Payment-Signature", "X-Payment", "Signature", "Signature-Input",
	"Agentgate-Retry-Voucher", "X-Wc-Webhook-Signature", "Stripe-Signature",
	"Merchant-Signature", "Agentgate-Signature", "X-Api-Key", "Cart-Token",
	"X-Agentgate-Internal-Bypass",
}

// SensitiveResponseHeaders are removed from access logs.
var SensitiveResponseHeaders = []string{
	"Set-Cookie", "Payment-Response", "X-Payment-Response", "Payment-Required", "Agentgate-Retry-Voucher", "Cart-Token",
}

// Build renders the Caddyfile, adapts it and attaches the agentgate app.
func Build(cfg *config.Config) ([]byte, []caddyconfig.Warning, error) {
	cf := string(caddyfile.Format([]byte(Caddyfile(cfg))))
	adapter := caddyconfig.GetAdapter("caddyfile")
	if adapter == nil {
		return nil, nil, fmt.Errorf("caddyfile adapter is not registered")
	}
	raw, warns, err := adapter.Adapt([]byte(cf), map[string]any{"filename": "agentgate.yaml (generated Caddyfile)"})
	if err != nil {
		return nil, warns, fmt.Errorf("adapting generated Caddyfile: %w\n--- generated Caddyfile ---\n%s", err, cf)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, warns, err
	}
	apps, _ := doc["apps"].(map[string]any)
	if apps == nil {
		apps = map[string]any{}
		doc["apps"] = apps
	}
	apps["agentgate"] = map[string]any{"config": cfg}
	out, err := json.Marshal(doc)
	return out, warns, err
}

// Caddyfile renders the intermediate Caddyfile for cfg.
func Caddyfile(cfg *config.Config) string {
	var b strings.Builder
	g := cfg.Global
	b.WriteString("{\n")
	if g.AdminSocket != "" {
		fmt.Fprintf(&b, "\tadmin %s\n", q(g.AdminSocket))
	} else {
		// Never expose Caddy's default unauthenticated tcp/localhost:2019 admin API.
		b.WriteString("\tadmin off\n")
	}
	fmt.Fprintf(&b, "\tstorage file_system %s\n", q(strings.TrimRight(g.DataDir, "/")+"/caddy"))
	if g.Mode == config.ModeSidecar {
		b.WriteString("\tauto_https off\n")
	}
	if g.LogLevel != "" {
		fmt.Fprintf(&b, "\tlog {\n\t\tlevel %s\n\t}\n", q(strings.ToUpper(g.LogLevel)))
	}
	b.WriteString("\tservers {\n")
	if len(g.TrustedProxies) > 0 {
		fmt.Fprintf(&b, "\t\ttrusted_proxies static %s\n", strings.Join(g.TrustedProxies, " "))
		b.WriteString("\t\ttrusted_proxies_strict\n")
		b.WriteString("\t\tclient_ip_headers X-Forwarded-For X-Real-IP\n")
	}
	b.WriteString("\t}\n")
	b.WriteString("}\n\n")

	for i := range cfg.Sites {
		writeSite(&b, cfg, &cfg.Sites[i])
	}
	// Loopback listener for AgentGate's own fetches of php_fastcgi sites.
	for i := range cfg.Sites {
		s := &cfg.Sites[i]
		if s.UpstreamFastCGI == "" {
			continue
		}
		host, port, _ := net.SplitHostPort(DefaultInternalListen)
		addrs := make([]string, 0, len(s.Domains))
		for _, d := range s.Domains {
			addrs = append(addrs, "http://"+d+":"+port)
		}
		fmt.Fprintf(&b, "%s {\n\tbind %s\n", strings.Join(addrs, ", "), host)
		b.WriteString("\troute {\n")
		writeOrigin(&b, s, "\t\t")
		b.WriteString("\t}\n}\n\n")
	}
	if g.MetricsListen != "" {
		host, port, _ := net.SplitHostPort(g.MetricsListen)
		fmt.Fprintf(&b, "http://:%s {\n", port)
		if host != "" {
			fmt.Fprintf(&b, "\tbind %s\n", host)
		}
		// route keeps the written order; Caddy's default directive order would run
		// respond before metrics and answer 404 for /metrics too.
		b.WriteString("\troute {\n\t\tmetrics /metrics\n\t\trespond 404\n\t}\n}\n")
	}
	return b.String()
}

func writeSite(b *strings.Builder, cfg *config.Config, s *config.Site) {
	g := cfg.Global
	var addrs []string
	var bindHost string
	if g.Mode == config.ModeSidecar {
		host, port, _ := net.SplitHostPort(g.SidecarListen)
		bindHost = host
		for _, d := range s.Domains {
			addrs = append(addrs, "http://"+d+":"+port)
		}
	} else {
		addrs = append(addrs, s.Domains...)
	}
	fmt.Fprintf(b, "%s {\n", strings.Join(addrs, ", "))
	if bindHost != "" {
		fmt.Fprintf(b, "\tbind %s\n", bindHost)
	}
	// Access log with credentials, payment proofs and cookies removed.
	b.WriteString("\tlog {\n\t\tformat filter {\n\t\t\twrap json\n\t\t\tfields {\n")
	seenHdr := map[string]bool{}
	for _, h := range SensitiveRequestHeaders {
		seenHdr[strings.ToLower(h)] = true
		fmt.Fprintf(b, "\t\t\t\trequest>headers>%s delete\n", h)
	}
	if ch := strings.TrimSpace(s.MCP.StaticAuthHeader); ch != "" && !seenHdr[strings.ToLower(ch)] {
		fmt.Fprintf(b, "\t\t\t\trequest>headers>%s delete\n", q(http.CanonicalHeaderKey(ch)))
	}
	for _, h := range SensitiveResponseHeaders {
		fmt.Fprintf(b, "\t\t\t\tresp_headers>%s delete\n", h)
	}
	b.WriteString("\t\t\t\trequest>uri query {\n\t\t\t\t\treplace token REDACTED\n\t\t\t\t\treplace access_token REDACTED\n\t\t\t\t\treplace oauth_signature REDACTED\n\t\t\t\t\treplace oauth_consumer_key REDACTED\n\t\t\t\t\treplace consumer_key REDACTED\n\t\t\t\t\treplace consumer_secret REDACTED\n\t\t\t\t}\n")
	b.WriteString("\t\t\t}\n\t\t}\n\t}\n")
	b.WriteString("\troute {\n")
	fmt.Fprintf(b, "\t\tagentgate_site %s\n", s.ID)
	writeOrigin(b, s, "\t\t")
	b.WriteString("\t}\n}\n\n")
}

// writeOrigin emits the handlers that reach the origin: reverse_proxy for HTTP
// upstreams, or root + dotfile protection + php_fastcgi + file_server for direct PHP-FPM.
func writeOrigin(b *strings.Builder, s *config.Site, indent string) {
	if s.UpstreamFastCGI != "" {
		fmt.Fprintf(b, "%sroot * %s\n", indent, q(s.DocumentRoot))
		// Block direct access to dotfiles (.env, .git, .user.ini, .htaccess) while
		// leaving /.well-known/* intact.
		fmt.Fprintf(b, "%s@dotfiles {\n%s\tpath */.* .*\n%s\tnot path /.well-known/*\n%s}\n", indent, indent, indent, indent)
		fmt.Fprintf(b, "%srespond @dotfiles 404\n", indent)
		fmt.Fprintf(b, "%sphp_fastcgi %s\n", indent, q(s.UpstreamFastCGI))
		fmt.Fprintf(b, "%sfile_server\n", indent)
		return
	}
	u, _ := url.Parse(s.Upstream)
	fmt.Fprintf(b, "%sreverse_proxy %s://%s", indent, u.Scheme, u.Host)
	if u.Scheme == "https" {
		fmt.Fprintf(b, " {\n%s\theader_up Host {upstream_hostport}\n%s}\n", indent, indent)
	} else {
		b.WriteString("\n")
	}
}

// q quotes a Caddyfile token when needed (including newlines and backticks).
func q(s string) string {
	if s == "" || strings.ContainsAny(s, " \t\r\n\"{}#`") {
		return fmt.Sprintf("%q", s)
	}
	return s
}

// SortedDomains returns all configured domains, sorted (used by `init` and `audit`).
func SortedDomains(cfg *config.Config) []string {
	var out []string
	for _, s := range cfg.Sites {
		out = append(out, s.Domains...)
	}
	sort.Strings(out)
	return out
}
