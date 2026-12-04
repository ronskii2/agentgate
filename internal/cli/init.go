package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/sidecar"
	"github.com/ronskii2/agentgate/internal/upstream"
)

func init() {
	register(&Command{
		Name:  "init",
		Short: "Generate agentgate.yaml and web-server snippets (front_proxy or sidecar)",
		Usage: "--domain shop.example.com [--mode front_proxy|sidecar] [--server nginx|apache|litespeed] [--profile api|store|docs|wordpress] [--out DIR]",
		Run:   runInit,
	})
}

func runInit(args []string, out io.Writer) int {
	fs := newFlags("init", out, "--domain DOMAIN [flags]")
	var domains multiFlag
	var paidPaths multiFlag
	fs.Var(&domains, "domain", "site domain (repeatable or comma-separated)")
	fs.Var(&paidPaths, "paid-path", "sidecar: paid x402 path to forward to AgentGate (repeatable or comma-separated)")
	mode := fs.String("mode", config.ModeFrontProxy, "front_proxy or sidecar")
	server := fs.String("server", "nginx", "sidecar web server: nginx, apache, litespeed")
	profile := fs.String("profile", "docs", "site profile: api, store, docs, wordpress")
	upstreamURL := fs.String("upstream", "", "origin URL (default depends on mode and server)")
	fastcgi := fs.String("fastcgi", "", "front_proxy only: PHP-FPM address, e.g. unix//run/php/php8.3-fpm.sock")
	docRoot := fs.String("root", "/var/www/html", "document root for --fastcgi and the Nginx dedicated listener")
	dataDir := fs.String("data-dir", "/var/lib/agentgate", "AgentGate data directory")
	outDir := fs.String("out", ".", "output directory")
	force := fs.Bool("force", false, "overwrite existing files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if len(domains) == 0 {
		fmt.Fprintln(out, styleErr.Render("error:"), "--domain is required")
		fs.Usage()
		return 2
	}
	if *mode != config.ModeFrontProxy && *mode != config.ModeSidecar {
		fmt.Fprintln(out, styleErr.Render("error:"), "--mode must be front_proxy or sidecar")
		return 2
	}
	if *mode == config.ModeSidecar && *fastcgi != "" {
		fmt.Fprintln(out, styleErr.Render("error:"), "--fastcgi is only available in front_proxy mode; in sidecar mode the existing web server talks to PHP-FPM")
		return 2
	}
	up := *upstreamURL
	if up == "" && *fastcgi == "" {
		switch {
		case *mode == config.ModeSidecar && *server == "nginx":
			up = "http://127.0.0.1:8089"
		case *mode == config.ModeSidecar:
			up = "http://127.0.0.1:80"
		default:
			up = "http://127.0.0.1:8080"
		}
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	write := func(name, body string, mode os.FileMode) bool {
		p := filepath.Join(*outDir, name)
		if _, err := os.Stat(p); err == nil && !*force {
			fmt.Fprintf(out, "%s %s exists (use --force to overwrite)\n", styleWarn.Render("skip"), p)
			return true
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return false
		}
		fmt.Fprintf(out, "%s %s\n", styleOK.Render("wrote"), p)
		return true
	}

	tokenFile := ""
	if *mode == config.ModeSidecar && *server != "nginx" {
		// Never overwrite an existing internal-bypass.token without --force,
		// otherwise a live Apache/LiteSpeed server immediately fails with 508.
		dataTokFile := filepath.Join(*dataDir, "internal-bypass.token")
		outTokFile := filepath.Join(*outDir, "internal-bypass.token")
		var tok string
		if !*force {
			for _, cand := range []string{dataTokFile, outTokFile} {
				if existing := upstream.ReadBypassToken(cand); len(existing) >= 32 {
					tok = existing
					tokenFile = cand
					fmt.Fprintf(out, "%s %s exists (reusing existing token; use --force to rotate)\n", styleWarn.Render("skip"), cand)
					break
				}
			}
		}
		if tok == "" {
			var err error
			tok, err = sidecar.NewBypassToken()
			if err != nil {
				fmt.Fprintln(out, styleErr.Render("error:"), err)
				return 1
			}
			tokenFile = dataTokFile
			if err := os.MkdirAll(*dataDir, 0o750); err != nil || os.WriteFile(tokenFile, []byte(tok+"\n"), 0o600) != nil {
				tokenFile = outTokFile
				if !write("internal-bypass.token", tok+"\n", 0o600) {
					return 1
				}
			} else {
				fmt.Fprintf(out, "%s %s\n", styleOK.Render("wrote"), tokenFile)
			}
		}
		if abs, err := filepath.Abs(tokenFile); err == nil {
			tokenFile = abs
		}
		files, err := sidecar.GenerateFiles(sidecar.Params{Server: *server, Domains: domains, BypassToken: tok,
			MCPPath: "/mcp", FeedPath: "/_agentgate/feeds/acp.ndjson.gz", PaidPaths: paidPaths, DocumentRoot: *docRoot})
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return 1
		}
		for name, body := range files {
			if !write(name, body, 0o600) {
				return 1
			}
		}
	} else if *mode == config.ModeSidecar {
		files, err := sidecar.GenerateFiles(sidecar.Params{Server: "nginx", Domains: domains,
			MCPPath: "/mcp", FeedPath: "/_agentgate/feeds/acp.ndjson.gz", PaidPaths: paidPaths, DocumentRoot: *docRoot})
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return 1
		}
		for name, body := range files {
			if !write(name, body, 0o644) {
				return 1
			}
		}
	}

	var b strings.Builder
	err := yamlTpl.Execute(&b, map[string]any{
		"Mode": *mode, "DataDir": *dataDir, "Domains": domains, "ID": siteID(domains[0]), "Upstream": up,
		"FastCGI": *fastcgi, "Root": *docRoot, "Profile": *profile, "TokenFile": tokenFile,
	})
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	if !write("agentgate.yaml", b.String(), 0o640) {
		return 1
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, styleTitle.Render("Next steps"))
	fmt.Fprintln(out, "  1. Review agentgate.yaml (x402.pay_to, merchant profile, secrets in environment variables).")
	fmt.Fprintln(out, "  2. agentgate validate --config agentgate.yaml")
	if *mode == config.ModeSidecar {
		fmt.Fprintf(out, "  3. Install the %s snippet (see the comments inside), reload the web server.\n", *server)
		fmt.Fprintln(out, "  4. agentgate run --config agentgate.yaml")
	} else {
		fmt.Fprintln(out, "  3. agentgate run --config agentgate.yaml   (binds :80 and :443, obtains TLS certificates)")
	}
	return 0
}

func siteID(domain string) string {
	r := strings.NewReplacer(".", "_", "-", "_")
	id := strings.ToLower(r.Replace(domain))
	if len(id) > 60 {
		id = id[:60]
	}
	return id
}

var yamlTpl = template.Must(template.New("yaml").Parse(`# AgentGate configuration (SPEC §6). Generated by "agentgate init".
# Secrets are never stored here: every *_env field names an environment variable.
global:
  mode: "{{.Mode}}"
  sidecar_listen: "127.0.0.1:8787"
  data_dir: "{{.DataDir}}"
  admin_socket: "unix//run/agentgate/admin.sock|0600"
  metrics_listen: "127.0.0.1:9187"
  trusted_proxies:
    - "127.0.0.1/32"
    - "::1/128"
{{- if .TokenFile}}
  internal_bypass_token_file: "{{.TokenFile}}"
{{- end}}

sites:
  - id: "{{.ID}}"
    domains: [{{range $i, $d := .Domains}}{{if $i}}, {{end}}"{{$d}}"{{end}}]
{{- if .FastCGI}}
    upstream_fastcgi: "{{.FastCGI}}"
    document_root: "{{.Root}}"
{{- else}}
    upstream: "{{.Upstream}}"
{{- end}}

    identity:
      verify_web_bot_auth: true
      verify_search_rdns: true
{{- if or (eq .Profile "store") (eq .Profile "wordpress")}}
      ucp_signing_key_file: "{{.DataDir}}/keys/{{.ID}}_es256.pem"
{{- end}}
      trusted_key_directories: []

    content:
      enabled: true
      sitemap_url: "/sitemap.xml"
      docs_sync_interval: "30m"
      max_full_bytes: 2097152
      exclude_paths: ["/wp-admin/*", "/wp-login.php", "/cart/*", "/checkout/*", "/my-account/*"]

    mcp:
      enabled: true
      path: "/mcp"
{{- if eq .Profile "api"}}
      openapi_spec: "./openapi.json"
      static_auth_header: "Authorization"
      static_auth_env: "INTERNAL_UPSTREAM_API_KEY"
{{- end}}
      allow_write_ops: []
      allow_destructive_ops: []
{{if or (eq .Profile "store") (eq .Profile "wordpress")}}
    commerce:
      enabled: true
      protocols: ["ucp", "acp", "mcp"]
      catalog_sync_interval: "5m"
      pii_retention_hours: 24
      max_open_sessions_per_actor: 5
      merchant:
        legal_name: ""          # required
        display_name: ""        # required
        support_email: ""       # required
        terms_url: ""           # required, https
        privacy_url: ""         # required, https
        return_policy_url: ""   # required, https
        return_window_days: 30
        shipping_countries: []  # required, ISO 3166-1 alpha-2
      driver: "{{if eq .Profile "wordpress"}}woocommerce{{else}}json_ld{{end}}"
{{- if eq .Profile "store"}}
      currency: "USD"   # for schema.org offers without priceCurrency
{{- end}}
      woocommerce:
        base_url: "{{if .FastCGI}}http://127.0.0.1:8788{{else}}{{.Upstream}}{{end}}"
        consumer_key_env: "WC_CONSUMER_KEY"
        consumer_secret_env: "WC_CONSUMER_SECRET"
        webhook_secret_env: "WC_WEBHOOK_SECRET"
      acp:
        allowed_keys_env: "ACP_PLATFORM_BEARER_KEYS"
        feed_export_path: "/_agentgate/feeds/acp.ndjson.gz"
        feed_read_token_env: "ACP_FEED_TOKEN"
      stripe:
        enabled: {{if eq .Profile "wordpress"}}true{{else}}false{{end}}
        restricted_key_env: "STRIPE_RESTRICTED_KEY"   # rk_live_... or rk_test_... only
{{end}}
    x402:
      enabled: {{if eq .Profile "api"}}true{{else}}false{{end}}
      dry_run: true
      preset: "base-sepolia-usdc"
      pay_to: "YOUR_EVM_WALLET_ADDRESS_REQUIRED"   # validate refuses to start until replaced (unless dry_run)
      max_inflight_per_payer: 1
      max_buffered_response_bytes: 4194304
      voucher_ttl_hours: 168
      facilitator:
        driver: "x402_testnet"
        url: "https://x402.org/facilitator"
      rules: []

    telemetry:
      retention_days: 30
`))
