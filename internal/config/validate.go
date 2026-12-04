package config

import (
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/ronskii2/agentgate/internal/botauth"
	"github.com/ronskii2/agentgate/internal/evm"
	"github.com/ronskii2/agentgate/internal/httpsig"
)

// Validators are extra checks registered by protocol packages (for example the
// OpenAPI auth_mode checks of the MCP module). They run at the end of Validate.
var Validators []func(c *Config, is *Issues)

// Issues collects validation results. Errors block startup; warnings are printed.
type Issues struct {
	Errors   []string
	Warnings []string
}

func (is *Issues) errf(format string, a ...any) {
	is.Errors = append(is.Errors, fmt.Sprintf(format, a...))
}
func (is *Issues) warnf(format string, a ...any) {
	is.Warnings = append(is.Warnings, fmt.Sprintf(format, a...))
}

// OK reports whether there are no errors.
func (is *Issues) OK() bool { return len(is.Errors) == 0 }

// Err returns the errors as a single error, or nil.
func (is *Issues) Err() error {
	if is.OK() {
		return nil
	}
	return fmt.Errorf("invalid agentgate.yaml:\n  - %s", strings.Join(is.Errors, "\n  - "))
}

var (
	siteIDRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	ruleIDRe     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)
	atomicRe     = regexp.MustCompile(`^[1-9][0-9]{0,77}$`)
	currencyRe   = regexp.MustCompile(`^[A-Z]{3}$`)
	countryRe    = regexp.MustCompile(`^[A-Z]{2}$`)
	envNameRe    = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	domainRe     = regexp.MustCompile(`^[A-Za-z0-9.\[\]:-]+$`)
	headerNameRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// IsValidEnvName reports whether name is a valid environment variable identifier.
func IsValidEnvName(name string) bool { return envNameRe.MatchString(name) }

func checkEnvName(is *Issues, prefix, field, val string) bool {
	if val == "" {
		return true
	}
	if !envNameRe.MatchString(val) {
		// Never include val in the error message in case an operator accidentally
		// pasted a live API key or secret instead of an environment variable name.
		is.errf("%s: %s must be an environment variable name (matching %s), not a literal secret or value", prefix, field, envNameRe)
		return false
	}
	return true
}

// Validate checks the whole configuration. Environment-dependent checks (secrets
// present, key prefixes) are performed when the referenced variables are set.
func (c *Config) Validate() *Issues {
	is := &Issues{}
	g := c.Global
	switch g.Mode {
	case ModeFrontProxy, ModeSidecar:
	default:
		is.errf("global.mode must be %q or %q, got %q", ModeFrontProxy, ModeSidecar, g.Mode)
	}
	if g.Mode == ModeSidecar {
		if _, _, err := net.SplitHostPort(g.SidecarListen); err != nil {
			is.errf("global.sidecar_listen %q is not host:port", g.SidecarListen)
		} else if h, _, _ := net.SplitHostPort(g.SidecarListen); !isLoopback(h) {
			is.warnf("global.sidecar_listen %q is not a loopback address; sidecar mode is meant to listen on 127.0.0.1 only", g.SidecarListen)
		}
	}
	if g.DataDir == "" {
		is.errf("global.data_dir is required")
	}
	if g.MetricsListen != "" {
		if _, _, err := net.SplitHostPort(g.MetricsListen); err != nil {
			is.errf("global.metrics_listen %q is not host:port", g.MetricsListen)
		}
	}
	if g.LogLevel != "" {
		switch strings.ToLower(g.LogLevel) {
		case "debug", "info", "warn", "error", "dpanic", "panic", "fatal":
		default:
			is.errf("global.log_level %q must be one of debug, info, warn, error, panic, fatal", g.LogLevel)
		}
	}
	for _, p := range g.TrustedProxies {
		if _, _, err := net.ParseCIDR(p); err != nil && net.ParseIP(p) == nil {
			is.errf("global.trusted_proxies: %q is not an IP or CIDR", p)
		}
	}
	if len(c.Sites) == 0 {
		is.errf("at least one site is required")
	}
	ids := map[string]bool{}
	domains := map[string]string{}
	for i := range c.Sites {
		s := &c.Sites[i]
		p := fmt.Sprintf("sites[%d]", i)
		if !siteIDRe.MatchString(s.ID) {
			is.errf("%s.id %q must match %s", p, s.ID, siteIDRe)
		} else {
			p = "site " + s.ID
		}
		if ids[s.ID] {
			is.errf("%s: duplicate site id", p)
		}
		ids[s.ID] = true
		if len(s.Domains) == 0 {
			is.errf("%s: domains must not be empty", p)
		}
		for _, d := range s.Domains {
			if d == "" || !domainRe.MatchString(d) {
				is.errf("%s: domain %q contains invalid characters", p, d)
				continue
			}
			d = strings.ToLower(d)
			if other, dup := domains[d]; dup {
				is.errf("%s: domain %q already used by site %s", p, d, other)
			}
			domains[d] = s.ID
		}
		c.validateUpstream(is, p, s)
		validateContent(is, p, s)
		validateMCP(is, p, s)
		validateCommerce(is, p, s)
		validateIdentity(is, p, s)
		validateX402(is, p, s)
		if s.Telemetry.WebhookOTLPURL != "" {
			is.warnf("%s: telemetry.webhook_otlp_url is parsed for forward compatibility but OTLP export is not yet implemented (see docs/PHASES.md D12)", p)
		}
	}
	for _, v := range Validators {
		v(c, is)
	}
	return is
}

func isLoopback(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (c *Config) validateUpstream(is *Issues, p string, s *Site) {
	switch {
	case s.Upstream != "" && s.UpstreamFastCGI != "":
		is.errf("%s: set either upstream or upstream_fastcgi, not both", p)
	case s.Upstream == "" && s.UpstreamFastCGI == "":
		is.errf("%s: upstream or upstream_fastcgi is required", p)
	case s.Upstream != "":
		u, err := url.Parse(s.Upstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			is.errf("%s: upstream %q must be an http(s) URL", p, s.Upstream)
		} else if c.Global.Mode == ModeSidecar && u.Host == c.Global.SidecarListen {
			is.errf("%s: upstream %q points at the sidecar listener itself; this is a proxy loop (SPEC §3.2)", p, s.Upstream)
		}
	case s.UpstreamFastCGI != "":
		if c.Global.Mode != ModeFrontProxy {
			is.errf("%s: upstream_fastcgi is only supported in front_proxy mode (SPEC §3.1)", p)
		}
		if s.DocumentRoot == "" {
			is.errf("%s: document_root is required with upstream_fastcgi", p)
		}
	}
}

func validateContent(is *Issues, p string, s *Site) {
	ct := s.Content
	if !ct.Enabled {
		return
	}
	if ct.MaxFullBytes < 1024 {
		is.errf("%s: content.max_full_bytes must be at least 1024", p)
	}
	if !strings.HasPrefix(ct.SitemapURL, "/") && !strings.HasPrefix(ct.SitemapURL, "http") {
		is.errf("%s: content.sitemap_url must be a path or an absolute URL", p)
	}
	if ct.DocsSyncInterval.D().Minutes() < 1 {
		is.errf("%s: content.docs_sync_interval must be at least 1m", p)
	}
}

func validateMCP(is *Issues, p string, s *Site) {
	m := s.MCP
	if !m.Enabled {
		return
	}
	if !strings.HasPrefix(m.Path, "/") {
		is.errf("%s: mcp.path must start with /", p)
	}
	checkEnvName(is, p, "mcp.static_auth_env", m.StaticAuthEnv)
	if m.StaticAuthHeader != "" && !headerNameRe.MatchString(m.StaticAuthHeader) {
		is.errf("%s: mcp.static_auth_header %q is not a valid HTTP header name", p, m.StaticAuthHeader)
	}
	if m.StaticAuthEnv != "" && s.X402.Enabled && s.X402.DryRun {
		is.warnf("%s: x402.dry_run is true with mcp.static_auth_env=%s; the service key is suppressed on unpaid dry-run MCP calls", p, m.StaticAuthEnv)
	}
	if m.OpenAPISpec != "" {
		if _, err := os.Stat(m.OpenAPISpec); err != nil && !strings.HasPrefix(m.OpenAPISpec, "http") {
			is.errf("%s: mcp.openapi_spec: %v", p, err)
		}
	}
}

func validateCommerce(is *Issues, p string, s *Site) {
	cm := s.Commerce
	if !cm.Enabled {
		return
	}
	for _, pr := range cm.Protocols {
		if pr != "ucp" && pr != "acp" && pr != "mcp" {
			is.errf("%s: commerce.protocols: unknown protocol %q", p, pr)
		}
	}
	// Mandatory merchant profile (SPEC §5.5).
	mp := cm.Merchant
	req := map[string]string{
		"legal_name": mp.LegalName, "display_name": mp.DisplayName, "support_email": mp.SupportEmail,
		"terms_url": mp.TermsURL, "privacy_url": mp.PrivacyURL, "return_policy_url": mp.ReturnPolicyURL,
	}
	for _, k := range []string{"legal_name", "display_name", "support_email", "terms_url", "privacy_url", "return_policy_url"} {
		if strings.TrimSpace(req[k]) == "" {
			is.errf("%s: commerce.merchant.%s is required", p, k)
		}
	}
	if mp.SupportEmail != "" {
		if _, err := mail.ParseAddress(mp.SupportEmail); err != nil {
			is.errf("%s: commerce.merchant.support_email %q is not an email address", p, mp.SupportEmail)
		}
	}
	for k, v := range map[string]string{"terms_url": mp.TermsURL, "privacy_url": mp.PrivacyURL, "return_policy_url": mp.ReturnPolicyURL} {
		if v != "" && !isHTTPSURL(v) {
			is.errf("%s: commerce.merchant.%s must be an absolute https URL", p, k)
		}
	}
	if mp.ReturnWindowDays < 0 {
		is.errf("%s: commerce.merchant.return_window_days must not be negative", p)
	}
	if mp.ReturnWindowDays == 0 {
		is.warnf("%s: commerce.merchant.return_window_days is 0 (no returns accepted)", p)
	}
	if len(mp.ShippingCountries) == 0 {
		is.errf("%s: commerce.merchant.shipping_countries is required", p)
	}
	for _, cc := range mp.ShippingCountries {
		if !countryRe.MatchString(cc) {
			is.errf("%s: commerce.merchant.shipping_countries: %q is not an ISO 3166-1 alpha-2 code", p, cc)
		}
	}
	if cm.MaxOpenSessionsPerActor < 1 {
		is.errf("%s: commerce.max_open_sessions_per_actor must be >= 1", p)
	}
	if cm.PIIRetentionHours < 1 || cm.PIIRetentionHours > 24 {
		is.errf("%s: commerce.pii_retention_hours must be between 1 and 24 (SPEC §2.5)", p)
	}
	switch cm.Driver {
	case DriverWooCommerce:
		w := cm.WooCommerce
		if w.BaseURL == "" || w.ConsumerKeyEnv == "" || w.ConsumerSecretEnv == "" {
			is.errf("%s: commerce.woocommerce.base_url, consumer_key_env and consumer_secret_env are required", p)
		}
		checkEnvName(is, p, "commerce.woocommerce.consumer_key_env", w.ConsumerKeyEnv)
		checkEnvName(is, p, "commerce.woocommerce.consumer_secret_env", w.ConsumerSecretEnv)
		checkEnvName(is, p, "commerce.woocommerce.webhook_secret_env", w.WebhookSecretEnv)
		if w.WebhookSecretEnv == "" {
			is.warnf("%s: commerce.woocommerce.webhook_secret_env is empty; order status webhooks will be rejected", p)
		}
	case DriverJSONLD:
		if cm.Currency == "" {
			is.warnf("%s: commerce.currency is empty; offers without an explicit currency are skipped", p)
		}
		if cm.Stripe.Enabled {
			is.warnf("%s: driver json_ld is stateless; checkout ends with a browser hand-off (continue_url) and Stripe is not used", p)
		}
	case DriverWebhook:
		if cm.Webhook.OrderURL == "" || cm.Webhook.SecretEnv == "" {
			is.errf("%s: commerce.webhook.order_url and secret_env are required for driver webhook", p)
		}
		checkEnvName(is, p, "commerce.webhook.secret_env", cm.Webhook.SecretEnv)
	case DriverDigital:
		if cm.Digital.CatalogFile == "" {
			is.errf("%s: commerce.digital.catalog_file is required for driver digital", p)
		}
	default:
		is.errf("%s: commerce.driver must be one of json_ld, woocommerce, webhook, digital (got %q)", p, cm.Driver)
	}
	if cm.Currency != "" && !currencyRe.MatchString(cm.Currency) {
		is.errf("%s: commerce.currency %q is not an ISO 4217 code", p, cm.Currency)
	}
	if cm.HasProtocol("acp") {
		if cm.ACP.AllowedKeysEnv == "" {
			is.errf("%s: commerce.acp.allowed_keys_env is required when ACP is enabled (anonymous ACP calls are rejected)", p)
		}
		checkEnvName(is, p, "commerce.acp.allowed_keys_env", cm.ACP.AllowedKeysEnv)
		checkEnvName(is, p, "commerce.acp.feed_read_token_env", cm.ACP.FeedReadTokenEnv)
		checkEnvName(is, p, "commerce.acp.webhook_secret_env", cm.ACP.WebhookSecretEnv)
		if !strings.HasPrefix(cm.ACP.FeedExportPath, "/") {
			is.errf("%s: commerce.acp.feed_export_path must start with /", p)
		}
		if cm.ACP.WebhookURL != "" && (!isWebhookURL(cm.ACP.WebhookURL) || cm.ACP.WebhookSecretEnv == "") {
			is.errf("%s: commerce.acp.webhook_url must be an https URL (http only for loopback) and needs commerce.acp.webhook_secret_env (ACP Merchant-Signature)", p)
		}
		if cm.ACP.WebhookURL == "" && cm.Driver != DriverJSONLD {
			is.warnf("%s: commerce.acp.webhook_url is empty; ACP platforms will not receive order_create/order_update events", p)
		}
	}
	if cm.HasProtocol("ucp") && cm.Driver != DriverJSONLD && len(s.Identity.TrustedKeyDirectories) == 0 && len(cm.UCP.TrustedPlatformKeys) == 0 {
		is.warnf("%s: UCP is enabled but no platform is trusted (identity.trusted_key_directories / commerce.ucp.trusted_platform_keys); every UCP call is refused with profile_not_trusted", p)
	}
	if cm.UCP.WebhookURL != "" && !isWebhookURL(cm.UCP.WebhookURL) {
		is.errf("%s: commerce.ucp.webhook_url must be an https URL (http only for loopback)", p)
	}
	if id := cm.Stripe.AccountID; id != "" && !strings.HasPrefix(id, "acct_") {
		is.errf("%s: commerce.stripe.account_id must look like acct_...", p)
	}
	if cm.HasProtocol("ucp") && cm.Driver != DriverJSONLD && s.Identity.UCPSigningKeyFile == "" {
		is.errf("%s: identity.ucp_signing_key_file is required when UCP is enabled", p)
	}
	if st := cm.Stripe; st.Enabled {
		if st.RestrictedKeyEnv == "" {
			is.errf("%s: commerce.stripe.restricted_key_env is required", p)
		} else if checkEnvName(is, p, "commerce.stripe.restricted_key_env", st.RestrictedKeyEnv) {
			if v := os.Getenv(st.RestrictedKeyEnv); v != "" && !strings.HasPrefix(v, "rk_live_") && !strings.HasPrefix(v, "rk_test_") {
				is.errf("%s: %s must hold a restricted key (rk_live_... or rk_test_...); secret keys sk_* are refused", p, st.RestrictedKeyEnv)
			}
		}
		if st.APIVersionHeader == "" {
			is.errf("%s: commerce.stripe.api_version_header is required (pinned Stripe API version)", p)
		}
	}
}

// isWebhookURL accepts https URLs and plain http to loopback hosts (local test
// receivers).
func isWebhookURL(v string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" {
		return false
	}
	h := u.Hostname()
	return u.Scheme == "https" || (u.Scheme == "http" && (h == "127.0.0.1" || h == "localhost" || h == "::1"))
}

func isHTTPSURL(v string) bool {
	u, err := url.Parse(v)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

func validateX402(is *Issues, p string, s *Site) {
	x := s.X402
	if !x.Enabled {
		return
	}
	var tok evm.Token
	switch x.Preset {
	case "custom":
		tok = evm.Token{Network: x.Network, Asset: x.Asset, EIP712Name: x.EIP712Name, EIP712Version: x.EIP712Version, Decimals: x.Decimals}
		if !evm.IsEIP155Network(x.Network) {
			is.errf("%s: x402.network %q must be a CAIP-2 eip155 network (only EVM is supported in v1.0)", p, x.Network)
		}
		if !evm.IsAddress(x.Asset) {
			is.errf("%s: x402.asset %q is not an EVM address", p, x.Asset)
		}
		if x.EIP712Name == "" || x.EIP712Version == "" || x.Decimals <= 0 {
			is.errf("%s: x402 custom preset requires eip712_name, eip712_version and decimals", p)
		}
	default:
		t, ok := evm.Presets[x.Preset]
		if !ok {
			is.errf("%s: x402.preset %q is unknown (base-mainnet-usdc, base-sepolia-usdc, custom)", p, x.Preset)
		}
		tok = t
	}
	if !evm.IsAddress(x.PayTo) {
		if x.DryRun {
			is.warnf("%s: x402.pay_to %q is not an EVM address (allowed only because dry_run is true)", p, x.PayTo)
		} else {
			is.errf("%s: x402.pay_to %q is not an EVM address; set your own wallet address", p, x.PayTo)
		}
	} else if evm.IsPlaceholderAddress(x.PayTo) {
		if x.DryRun {
			is.warnf("%s: x402.pay_to %s is a placeholder/example address (allowed only in dry_run)", p, x.PayTo)
		} else {
			is.errf("%s: x402.pay_to %s is a known placeholder/example address; payments would be lost", p, x.PayTo)
		}
	}
	checkEnvName(is, p, "x402.facilitator.auth_header_env", x.Facilitator.AuthHeaderEnv)
	checkEnvName(is, p, "x402.facilitator.api_key_id_env", x.Facilitator.APIKeyIDEnv)
	checkEnvName(is, p, "x402.facilitator.api_key_secret_env", x.Facilitator.APIKeySecretEnv)
	switch x.Facilitator.Driver {
	case "x402_testnet":
		if !tok.Testnet && x.Preset != "custom" {
			is.errf("%s: facilitator driver x402_testnet is for testnets only; use cdp or http_facilitator for %s", p, x.Preset)
		}
		if x.Facilitator.URL == "" {
			is.errf("%s: x402.facilitator.url is required", p)
		}
	case "cdp":
		// No frozen source defines the CDP endpoint or its authentication
		// (SPEC_LOCK_NOTES X10): the operator supplies both.
		if x.Facilitator.URL == "" {
			is.errf("%s: x402.facilitator.url is required for driver cdp", p)
		}
		if x.Facilitator.AuthHeaderEnv == "" {
			is.errf("%s: facilitator driver cdp requires auth_header_env (an environment variable holding the Authorization header value)", p)
		}
		if x.Facilitator.APIKeyIDEnv != "" || x.Facilitator.APIKeySecretEnv != "" {
			is.warnf("%s: facilitator api_key_id_env/api_key_secret_env are not used; AgentGate does not mint CDP tokens, set auth_header_env", p)
		}
	case "http_facilitator":
		if x.Facilitator.URL == "" {
			is.errf("%s: x402.facilitator.url is required", p)
		}
	default:
		is.errf("%s: x402.facilitator.driver must be x402_testnet, cdp or http_facilitator", p)
	}
	if x.Facilitator.URL != "" && !isHTTPSURL(x.Facilitator.URL) {
		u, _ := url.Parse(x.Facilitator.URL)
		if u == nil || !isLoopback(u.Hostname()) {
			is.errf("%s: x402.facilitator.url must be https (plain http only for loopback)", p)
		}
	}
	// The Go client signs validBefore = now + maxTimeoutSeconds, so the advertised
	// timeout must cover the lifetime window of SPEC §5.3.2 plus client latency.
	if minT := int(x.UpstreamTimeout.D().Seconds()) + 35 + 10; x.MaxTimeoutSeconds < minT {
		is.errf("%s: x402.max_timeout_seconds (%d) must be at least upstream_timeout + 45s (%d), otherwise signed payments expire before settlement", p, x.MaxTimeoutSeconds, minT)
	}
	if x.MaxInflightPerPayer < 1 {
		is.errf("%s: x402.max_inflight_per_payer must be >= 1", p)
	}
	if x.VoucherTTLHours < 1 {
		is.errf("%s: x402.voucher_ttl_hours must be >= 1", p)
	}
	ids := map[string]bool{}
	for j, r := range x.Rules {
		rp := fmt.Sprintf("%s: x402.rules[%d]", p, j)
		if !ruleIDRe.MatchString(r.ID) {
			is.errf("%s.id %q is invalid", rp, r.ID)
		}
		if ids[r.ID] {
			is.errf("%s: duplicate rule id %q", rp, r.ID)
		}
		ids[r.ID] = true
		if (r.MatchPath == "") == (r.MatchMCPTool == "") {
			is.errf("%s: exactly one of match_path or match_mcp_tool is required", rp)
		}
		if r.MatchPath != "" && !strings.HasPrefix(r.MatchPath, "/") {
			is.errf("%s: match_path must start with /", rp)
		}
		if !atomicRe.MatchString(r.AmountAtomic) {
			is.errf("%s: amount_atomic %q must be a positive integer string", rp, r.AmountAtomic)
		}
		switch r.SettlementMode {
		case SettleVerifyThenSettle:
			if r.MatchMCPTool != "" {
				is.errf("%s: paid MCP tools require settlement_mode settle_first (SPEC §5.3)", rp)
			}
			for _, m := range r.Methods {
				if m != "GET" && m != "HEAD" {
					is.errf("%s: verify_then_settle is only allowed for idempotent GET/HEAD, not %s (SPEC §5.3)", rp, m)
				}
			}
		case SettleFirst:
		default:
			is.errf("%s: settlement_mode must be verify_then_settle or settle_first", rp)
		}
	}
}

func validateIdentity(is *Issues, p string, s *Site) {
	id := s.Identity
	for _, d := range id.TrustedKeyDirectories {
		if _, err := botauth.NormalizeOrigin(d); err != nil {
			is.errf("%s: identity.trusted_key_directories %q: %v", p, d, err)
		}
	}
	for i, k := range id.TrustedKeys {
		key, err := httpsig.ParseJWK([]byte(k))
		if err != nil {
			is.errf("%s: identity.trusted_keys[%d] is not a public JWK: %v", p, i, err)
			continue
		}
		if botauth.IsTestKey(key.Thumbprint) {
			is.errf("%s: identity.trusted_keys[%d] is a published RFC 9421 test key", p, i)
		}
	}
	if !id.VerifyWebBotAuth && (len(id.TrustedKeyDirectories) > 0 || len(id.TrustedKeys) > 0) {
		is.warnf("%s: trusted Web Bot Auth keys are configured but identity.verify_web_bot_auth is false", p)
	}
}
