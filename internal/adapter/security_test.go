package adapter_test

import (
	"strings"
	"testing"

	"github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/config"
)

func TestAdapterSecurityHardening(t *testing.T) {
	cfg, err := config.Parse([]byte(`
global:
  mode: front_proxy
  data_dir: /tmp/ag
  trusted_proxies: ["10.0.0.0/8"]
sites:
  - id: wp
    domains: [blog.example.test]
    upstream_fastcgi: "unix//run/php/php8.3-fpm.sock"
    document_root: /var/www/html
    mcp:
      enabled: true
      static_auth_header: "X-Custom-Secret"
      static_auth_env: "API_SECRET"
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate().Err(); err != nil {
		t.Fatal(err)
	}
	cf := adapter.Caddyfile(cfg)
	for _, want := range []string{
		"admin off",
		"trusted_proxies_strict",
		"@dotfiles",
		"respond @dotfiles 404",
		"request>headers>X-Agentgate-Internal-Bypass delete",
		"request>headers>X-Custom-Secret delete",
		"replace consumer_key REDACTED",
		"replace consumer_secret REDACTED",
	} {
		if !strings.Contains(cf, want) {
			t.Errorf("Caddyfile missing %q:\n%s", want, cf)
		}
	}
	if _, _, err := adapter.Build(cfg); err != nil {
		t.Fatalf("adapter.Build failed: %v", err)
	}
}
