// Package sidecar generates web-server snippets for `agentgate init --mode sidecar`
// (SPEC §3.2). The snippets forward only agent-facing paths to AgentGate and make
// sure AgentGate's own origin requests can never be routed back into it:
//
//   - Nginx: a dedicated loopback listener (127.0.0.1:8089) that serves the site
//     directly and never forwards to AgentGate; AgentGate uses it as its upstream.
//   - Apache / LiteSpeed: every rewrite to AgentGate is conditioned on the absence of
//     the random X-AgentGate-Internal-Bypass token that AgentGate adds to its own
//     origin requests.
package sidecar

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"text/template"
)

// Servers supported by the generator.
var Servers = []string{"nginx", "apache", "litespeed"}

// Params configures the generated snippet.
type Params struct {
	Server        string
	Domains       []string
	SidecarListen string // AgentGate listener, e.g. 127.0.0.1:8787
	InternalPort  int    // Nginx dedicated origin listener port (8089)
	BypassToken   string // Apache / LiteSpeed
	MCPPath       string
	// PaidPaths are x402 match_path values that must reach AgentGate.
	PaidPaths []string
	// FeedPath is the ACP feed export path.
	FeedPath string
	// DocumentRoot and PHPFPM are used to pre-fill the Nginx internal listener.
	DocumentRoot string
	PHPFPM       string
}

// NewBypassToken returns a random 32-byte hex token.
func NewBypassToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// FileName returns the snippet file name for a server.
func FileName(server string) string { return server + "-agentgate.conf" }

// agentPrefixes are paths always handled by AgentGate.
func (p Params) exactPaths() []string {
	out := []string{"/llms.txt", "/llms-full.txt", "/.well-known/ucp", "/.well-known/jwks.json", "/.well-known/acp.json"}
	if p.MCPPath != "" {
		out = append(out, p.MCPPath)
	}
	if p.FeedPath != "" {
		out = append(out, p.FeedPath)
	}
	for _, pp := range p.PaidPaths {
		if !strings.Contains(pp, "*") {
			trimmed := strings.TrimRight(pp, "/")
			if trimmed == "" {
				trimmed = "/"
			}
			out = append(out, trimmed)
			if trimmed != "/" {
				out = append(out, trimmed+"/")
			}
		}
	}
	sort.Strings(out)
	return dedup(out)
}

func (p Params) prefixPaths() []string {
	out := []string{"/ucp/", "/acp/", "/_agentgate/"}
	for _, pp := range p.PaidPaths {
		if i := strings.Index(pp, "*"); i >= 0 {
			out = append(out, pp[:i])
		}
	}
	sort.Strings(out)
	return dedup(out)
}

func dedup(in []string) []string {
	var out []string
	for i, s := range in {
		if i == 0 || s != in[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// Generate renders the main snippet for p.Server.
func Generate(p Params) (string, error) {
	files, err := GenerateFiles(p)
	if err != nil {
		return "", err
	}
	return files[FileName(p.Server)], nil
}

// GenerateFiles renders every file for p.Server, keyed by file name. Nginx gets
// nginx-agentgate.conf (http context), agentgate-locations.conf and
// agentgate-proxy.conf (server context snippets).
func GenerateFiles(p Params) (map[string]string, error) {
	if p.SidecarListen == "" {
		p.SidecarListen = "127.0.0.1:8787"
	}
	if p.InternalPort == 0 {
		p.InternalPort = 8089
	}
	if p.DocumentRoot == "" {
		p.DocumentRoot = "/var/www/html"
	}
	if p.PHPFPM == "" {
		p.PHPFPM = "unix:/run/php/php-fpm.sock"
	}
	tpls := map[string]*template.Template{}
	switch p.Server {
	case "nginx":
		tpls[FileName("nginx")] = nginxTpl
		tpls["agentgate-locations.conf"] = nginxLocationsTpl
		tpls["agentgate-proxy.conf"] = nginxProxyTpl
	case "apache":
		tpls[FileName("apache")] = apacheTpl
	case "litespeed":
		tpls[FileName("litespeed")] = litespeedTpl
	default:
		return nil, fmt.Errorf("unknown server %q (nginx, apache, litespeed)", p.Server)
	}
	if p.Server != "nginx" && len(p.BypassToken) < 32 {
		return nil, fmt.Errorf("a bypass token of at least 32 characters is required for %s", p.Server)
	}
	data := map[string]any{
		"P": p, "Exact": p.exactPaths(), "Prefixes": p.prefixPaths(),
		"ServerNames": strings.Join(p.Domains, " "), "RegexAlt": regexAlternation(p),
	}
	out := map[string]string{}
	for name, tpl := range tpls {
		var b strings.Builder
		if err := tpl.Execute(&b, data); err != nil {
			return nil, err
		}
		out[name] = b.String()
	}
	return out, nil
}

// regexAlternation builds a PCRE alternation (without leading slash) for Apache /
// LiteSpeed RewriteRules. Exact paths accept optional trailing slashes so
// /v1/report/ cannot bypass sidecar forwarding to reach the origin directly.
func regexAlternation(p Params) string {
	var parts []string
	seen := map[string]bool{}
	for _, e := range p.exactPaths() {
		trimmed := strings.TrimRight(strings.TrimPrefix(e, "/"), "/")
		if trimmed == "" {
			if e == "/" && !seen[""] {
				seen[""] = true
				parts = append(parts, "")
			}
			continue
		}
		pat := regexQuote(trimmed) + "/*"
		if !seen[pat] {
			seen[pat] = true
			parts = append(parts, pat)
		}
	}
	parts = append(parts, `llms-[a-z0-9-]+\.txt`)
	for _, pr := range p.prefixPaths() {
		parts = append(parts, regexQuote(strings.TrimPrefix(pr, "/"))+".*")
	}
	return strings.Join(parts, "|")
}

func regexQuote(s string) string {
	r := strings.NewReplacer(".", `\.`, "+", `\+`, "?", `\?`, "(", `\(`, ")", `\)`, "[", `\[`, "]", `\]`, "$", `\$`, "^", `\^`, "|", `\|`)
	return r.Replace(s)
}

var funcs = template.FuncMap{"trim": strings.TrimPrefix}

var nginxTpl = template.Must(template.New("nginx").Funcs(funcs).Parse(`# Generated by: agentgate init --mode sidecar --server nginx
# Include this file in the http{} context, e.g. /etc/nginx/conf.d/nginx-agentgate.conf.
# AgentGate listens on {{.P.SidecarListen}}. Set sites[].upstream in agentgate.yaml to
# "http://127.0.0.1:{{.P.InternalPort}}" (the dedicated listener below).
# Then add to your PUBLIC server{} block (listen 80/443):
#     include /etc/nginx/snippets/agentgate-locations.conf;
# and inside its "location / { ... }":
#     error_page 418 = @agentgate_md;
#     if ($agentgate_wants_md) { return 418; }

# Dedicated origin listener used ONLY by AgentGate. It serves the site like your
# public server but contains NO rules that forward to AgentGate, so AgentGate's own
# requests can never loop (SPEC §3.2). Copy the root/index/PHP blocks of your public
# server here if they differ.
server {
    listen 127.0.0.1:{{.P.InternalPort}};
    server_name {{.ServerNames}};
    root {{.P.DocumentRoot}};
    index index.php index.html;

    location / {
        try_files $uri $uri/ /index.php?$args;
    }
    location ~ \.php$ {
        include fastcgi_params;
        fastcgi_param SCRIPT_FILENAME $document_root$fastcgi_script_name;
        fastcgi_param HTTPS on;
        fastcgi_pass {{.P.PHPFPM}};
    }
}

# Accept-header negotiation for Markdown.
map $http_accept $agentgate_wants_md {
    default 0;
    "~*text/markdown" 1;
}
`))

var nginxLocationsTpl = template.Must(template.New("nginx-locations").Parse(`# Generated by: agentgate init --mode sidecar --server nginx
# Include inside your PUBLIC server{} block.
{{- range .Exact}}
location = {{.}} {
    proxy_pass http://{{$.P.SidecarListen}};
    include /etc/nginx/snippets/agentgate-proxy.conf;
}
{{- end}}
location ~ ^/llms-[a-z0-9-]+\.txt$ {
    proxy_pass http://{{.P.SidecarListen}};
    include /etc/nginx/snippets/agentgate-proxy.conf;
}
{{- range .Prefixes}}
location ^~ {{.}} {
    proxy_pass http://{{$.P.SidecarListen}};
    include /etc/nginx/snippets/agentgate-proxy.conf;
}
{{- end}}
# Markdown mirrors: AgentGate answers for indexed pages and passes every other .md
# (for example a real CHANGELOG.md) through to the dedicated listener unchanged.
location ~ \.md$ {
    proxy_pass http://{{.P.SidecarListen}};
    include /etc/nginx/snippets/agentgate-proxy.conf;
}
# Regular URLs requested with "Accept: text/markdown" (see the 418 trick in
# nginx-agentgate.conf). The response must never be stored by a CDN (SPEC §5.2).
# Also ensure normal HTML responses carry "Vary: Accept" and a Link header in your
# public "location /" block:
#     add_header Vary "Accept" always;
#     add_header Link "</llms.txt>; rel=\"alternate\"; type=\"text/plain\"" always;
location @agentgate_md {
    proxy_pass http://{{.P.SidecarListen}};
    include /etc/nginx/snippets/agentgate-proxy.conf;
    # Strip upstream copies before re-adding defensively so headers are never duplicated.
    proxy_hide_header CDN-Cache-Control;
    proxy_hide_header Cache-Control;
    proxy_hide_header Vary;
    add_header CDN-Cache-Control "no-store" always;
    add_header Cache-Control "private, no-store" always;
    add_header Vary "Accept" always;
}
`))

var nginxProxyTpl = template.Must(template.New("nginx-proxy").Parse(`# Generated by: agentgate init --mode sidecar --server nginx
proxy_http_version 1.1;
proxy_set_header Host $host;
proxy_set_header X-Real-IP $remote_addr;
proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header Connection "";
proxy_buffering off;
proxy_read_timeout 300s;
`))

var apacheTpl = template.Must(template.New("apache").Parse(`# Generated by: agentgate init --mode sidecar --server apache
# Apache httpd 2.4+ with mod_rewrite, mod_proxy, mod_proxy_http and mod_headers.
# Include inside your <VirtualHost> for {{.ServerNames}}.
# Do NOT paste into .htaccess: ProxyPreserveHost is only valid in server/VirtualHost context.
# AgentGate listens on {{.P.SidecarListen}}; set sites[].upstream in agentgate.yaml to
# this virtual host (for example "http://127.0.0.1:80").
#
# Loop protection (SPEC §3.2): AgentGate sends
#   X-AgentGate-Internal-Bypass: <token>
# on its own origin requests. Every rule below is skipped for such requests, so they
# are served by PHP/static files and never forwarded back to AgentGate.
# Keep this token secret; it is also stored in AgentGate's internal_bypass_token_file.

<IfModule mod_rewrite.c>
RewriteEngine On
ProxyPreserveHost On
RequestHeader set X-Forwarded-Proto "expr=%{REQUEST_SCHEME}"

# Agent-facing endpoints, llms*.txt and paid routes (^/* matches any number of leading slashes).
RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteRule ^/*({{.RegexAlt}})$ http://{{.P.SidecarListen}}%{REQUEST_URI} [P,L,NE]

# Markdown mirrors (AgentGate passes non-indexed .md files back to this server).
RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteRule \.md$ http://{{.P.SidecarListen}}%{REQUEST_URI} [P,L,NE]

# Accept: text/markdown on regular URLs.
RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteCond %{HTTP:Accept} text/markdown [NC]
RewriteCond %{REQUEST_METHOD} ^(GET|HEAD)$
RewriteRule ^ http://{{.P.SidecarListen}}%{REQUEST_URI} [P,L,NE,E=AGENTGATE_MD:1]
</IfModule>

<IfModule mod_headers.c>
# Never expose the internal bypass secret to origin PHP scripts.
RequestHeader unset X-AgentGate-Internal-Bypass
# Markdown variants must never be cached by a CDN (SPEC §5.2).
Header always merge Vary "Accept"
Header always set CDN-Cache-Control "no-store" "expr=%{resp:Content-Type} =~ m#^text/markdown#"
# Advertise llms.txt on HTML pages (SPEC §3.1; avoids broken </.md> links on "/" or trailing-slash URLs).
Header always add Link "</llms.txt>; rel=\"alternate\"; type=\"text/plain\"" "expr=%{resp:Content-Type} =~ m#^text/html#"
</IfModule>
`))

var litespeedTpl = template.Must(template.New("litespeed").Parse(`# Generated by: agentgate init --mode sidecar --server litespeed
# LiteSpeed Enterprise / OpenLiteSpeed.
#
# 1) In the WebAdmin console create an External App:
#      Type: Web Server   Name: agentgate   Address: {{.P.SidecarListen}}
#      Max Connections: 100   Initial/Retry Timeout: 60 / 0
#    (LiteSpeed Enterprise also accepts direct http:// proxy targets in .htaccess.)
# 2) Put the rules below into the virtual host rewrite rules (or .htaccess) for
#    {{.ServerNames}}, then restart LiteSpeed.
# 3) Set sites[].upstream in agentgate.yaml to this virtual host
#    (for example "http://127.0.0.1:80").
#
# Loop protection (SPEC §3.2): AgentGate's own origin requests carry
# X-AgentGate-Internal-Bypass with the token below and are never proxied back.

RewriteEngine On
RequestHeader set X-Forwarded-Proto "expr=%{REQUEST_SCHEME}"

RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteRule ^/*({{.RegexAlt}})$ http://agentgate%{REQUEST_URI} [P,L,NE]

RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteRule \.md$ http://agentgate%{REQUEST_URI} [P,L,NE]

RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !={{.P.BypassToken}}
RewriteCond %{HTTP:Accept} text/markdown [NC]
RewriteCond %{REQUEST_METHOD} ^(GET|HEAD)$
RewriteRule ^ http://agentgate%{REQUEST_URI} [P,L,NE,E=AGENTGATE_MD:1]

# Strip the internal bypass secret before passing to origin PHP scripts, ensure CDNs
# vary HTML responses on Accept, and advertise the Markdown alternative (SPEC §3.1, §5.2).
RequestHeader unset X-AgentGate-Internal-Bypass
Header always merge Vary "Accept"
Header always add Link "</llms.txt>; rel=\"alternate\"; type=\"text/plain\""
# AgentGate itself sends "Cache-Control: private, no-store", "CDN-Cache-Control: no-store"
# and "Vary: Accept" on negotiated Markdown responses; LiteSpeed Cache honors them.
`))
