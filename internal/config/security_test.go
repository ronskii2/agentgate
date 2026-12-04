package config

import (
	"strings"
	"testing"
)

func TestValidateRejectsLiteralSecretsWithoutLeakingAndBadLogLevelDomains(t *testing.T) {
	secret := "sk_live_SUPER_SECRET_SHOULD_NEVER_PRINT"
	cfg, err := Parse([]byte(`
global:
  mode: sidecar
  data_dir: /tmp/ag
  log_level: "info\nadmin :2019"
sites:
  - id: shop
    domains: ["bad domain.test"]
    upstream: "http://127.0.0.1:8089"
    commerce:
      enabled: true
      protocols: ["acp"]
      driver: "digital"
      digital: {catalog_file: "/tmp/cat.json"}
      merchant:
        legal_name: "Shop LLC"
        display_name: "Shop"
        support_email: "s@shop.test"
        terms_url: "https://shop.test/terms"
        privacy_url: "https://shop.test/privacy"
        return_policy_url: "https://shop.test/returns"
        return_window_days: 30
        shipping_countries: ["US"]
      acp:
        allowed_keys_env: "ACP_KEYS"
      stripe:
        enabled: true
        restricted_key_env: "` + secret + `"
`))
	if err != nil {
		t.Fatal(err)
	}
	is := cfg.Validate()
	if is.OK() {
		t.Fatal("expected validation errors")
	}
	joined := strings.Join(append(append([]string{}, is.Errors...), is.Warnings...), "\n")
	if strings.Contains(joined, secret) {
		t.Fatalf("validation leaked literal secret into output:\n%s", joined)
	}
	for _, want := range []string{"global.log_level", "invalid characters", "restricted_key_env"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected error mentioning %q, got:\n%s", want, joined)
		}
	}
}

func TestSidecarDefaultTrustedProxiesAndDryRunMCPStaticAuthWarning(t *testing.T) {
	cfg, err := Parse([]byte(`
global:
  mode: sidecar
  data_dir: /tmp/ag
sites:
  - id: api
    domains: ["api.example.test"]
    upstream: "http://127.0.0.1:8089"
    mcp:
      enabled: true
      static_auth_env: "INTERNAL_API_KEY"
    x402:
      enabled: true
      dry_run: true
      preset: "base-sepolia-usdc"
      pay_to: "YOUR_EVM_WALLET_ADDRESS_REQUIRED"
      facilitator:
        driver: "x402_testnet"
      rules:
        - id: "r1"
          match_path: "/v1/report"
          amount_atomic: "1000"
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Global.TrustedProxies) != 2 || cfg.Global.TrustedProxies[0] != "127.0.0.1/32" || cfg.Global.TrustedProxies[1] != "::1/128" {
		t.Fatalf("sidecar default trusted_proxies = %v, want [127.0.0.1/32 ::1/128]", cfg.Global.TrustedProxies)
	}
	is := cfg.Validate()
	warnings := strings.Join(is.Warnings, "\n")
	if !strings.Contains(warnings, "x402.dry_run is true with mcp.static_auth_env=INTERNAL_API_KEY") {
		t.Fatalf("expected dry_run + static_auth_env warning, got:\n%s", warnings)
	}
}
