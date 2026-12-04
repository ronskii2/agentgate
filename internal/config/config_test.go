package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func loadRef(t *testing.T) *Config {
	t.Helper()
	b, err := os.ReadFile("testdata/reference.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(b)
	if err != nil {
		t.Fatalf("reference config from SPEC §6 must parse: %v", err)
	}
	return c
}

func hasIssue(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestReferenceConfigParses(t *testing.T) {
	c := loadRef(t)
	s := c.Site("store_main")
	if s == nil {
		t.Fatal("site store_main missing")
	}
	if s.Content.DocsSyncInterval.D() != 30*time.Minute || s.Content.MaxFullBytes != 2097152 {
		t.Errorf("content defaults wrong: %+v", s.Content)
	}
	if s.X402.VoucherTTLHours != 168 || s.X402.MaxInflightPerPayer != 1 || s.X402.MaxBufferedResponseBytes != 4194304 {
		t.Errorf("x402 values wrong: %+v", s.X402)
	}
	if got := s.X402.Rules[0].Methods; len(got) != 1 || got[0] != "GET" {
		t.Errorf("rule methods: %v", got)
	}
}

func TestReferenceConfigRejectsPlaceholderPayTo(t *testing.T) {
	c := loadRef(t)
	c.Sites[0].MCP.OpenAPISpec = "" // file does not exist in testdata
	is := c.Validate()
	if !hasIssue(is.Errors, "pay_to") {
		t.Fatalf("placeholder pay_to must be rejected, got %v", is.Errors)
	}
}

func TestPayToChecks(t *testing.T) {
	for _, tc := range []struct {
		addr   string
		dryRun bool
		bad    bool
	}{
		{"0x0000000000000000000000000000000000000000", false, true},
		{"0x000000000000000000000000000000000000dEaD", false, true},
		{"0x036CbD53842c5426634e7929541eC2318f3dCF7e", false, true}, // token contract
		{"0x000000000000000000000000000000000000dEaD", true, false},
		{"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", false, false},
	} {
		c := loadRef(t)
		c.Sites[0].MCP.OpenAPISpec = ""
		c.Sites[0].X402.PayTo = tc.addr
		c.Sites[0].X402.DryRun = tc.dryRun
		is := c.Validate()
		if got := hasIssue(is.Errors, "pay_to"); got != tc.bad {
			t.Errorf("%s dry_run=%v: rejected=%v want %v (%v)", tc.addr, tc.dryRun, got, tc.bad, is.Errors)
		}
	}
}

func TestMerchantProfileRequired(t *testing.T) {
	c := loadRef(t)
	c.Sites[0].Commerce.Merchant.TermsURL = ""
	c.Sites[0].Commerce.Merchant.ShippingCountries = nil
	is := c.Validate()
	if !hasIssue(is.Errors, "merchant.terms_url") || !hasIssue(is.Errors, "shipping_countries") {
		t.Fatalf("missing merchant fields must fail validation: %v", is.Errors)
	}
}

func TestVerifyThenSettleOnlyForGET(t *testing.T) {
	c := loadRef(t)
	c.Sites[0].X402.Rules[0].Methods = []string{"POST"}
	c.Sites[0].X402.Rules[1].SettlementMode = SettleVerifyThenSettle
	is := c.Validate()
	if !hasIssue(is.Errors, "only allowed for idempotent GET/HEAD") {
		t.Errorf("POST with verify_then_settle must fail: %v", is.Errors)
	}
	if !hasIssue(is.Errors, "paid MCP tools require settlement_mode settle_first") {
		t.Errorf("MCP tool with verify_then_settle must fail: %v", is.Errors)
	}
}

func TestStripeSecretKeyRefused(t *testing.T) {
	c := loadRef(t)
	t.Setenv("STRIPE_RESTRICTED_KEY", "sk_test_123")
	is := c.Validate()
	if !hasIssue(is.Errors, "restricted key") {
		t.Fatalf("sk_ key must be refused: %v", is.Errors)
	}
}

func TestTestnetFacilitatorOnMainnet(t *testing.T) {
	c := loadRef(t)
	c.Sites[0].X402.Preset = "base-mainnet-usdc"
	is := c.Validate()
	if !hasIssue(is.Errors, "testnets only") {
		t.Fatalf("x402_testnet facilitator on mainnet must fail: %v", is.Errors)
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	_, err := Parse([]byte("global:\n  mode: sidecar\n  bogus: 1\nsites: []\n"))
	if err == nil {
		t.Fatal("unknown fields must be rejected")
	}
}

func TestFastCGIOnlyInFrontProxy(t *testing.T) {
	c := loadRef(t)
	c.Global.Mode = ModeSidecar
	c.Sites[0].Upstream = ""
	c.Sites[0].UpstreamFastCGI = "unix//run/php/php8.3-fpm.sock"
	c.Sites[0].DocumentRoot = "/var/www/html"
	is := c.Validate()
	if !hasIssue(is.Errors, "only supported in front_proxy") {
		t.Fatalf("fastcgi in sidecar must fail: %v", is.Errors)
	}
}

func TestLoadResolvesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	y := `global:
  data_dir: "./data"
sites:
  - id: s1
    domains: ["a.example.com"]
    upstream: "http://127.0.0.1:8080"
    identity:
      ucp_signing_key_file: "keys/ucp.pem"
    mcp:
      enabled: true
      openapi_spec: "https://api.example.com/openapi.json"
`
	p := filepath.Join(dir, "agentgate.yaml")
	if err := os.WriteFile(p, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Global.DataDir != filepath.Join(dir, "data") || c.Sites[0].Identity.UCPSigningKeyFile != filepath.Join(dir, "keys/ucp.pem") {
		t.Fatalf("paths: %q %q", c.Global.DataDir, c.Sites[0].Identity.UCPSigningKeyFile)
	}
	if c.Global.InternalBypassTokenFile != filepath.Join(dir, "data", "internal-bypass.token") {
		t.Fatalf("defaulted path: %q", c.Global.InternalBypassTokenFile)
	}
	if c.Sites[0].MCP.OpenAPISpec != "https://api.example.com/openapi.json" {
		t.Fatal("URLs must stay untouched")
	}
}
