package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/evm"
)

func init() {
	register(&Command{
		Name:  "validate",
		Short: "Validate agentgate.yaml (and, with --online, the x402 token contract over RPC)",
		Usage: "[--config agentgate.yaml] [--online --rpc URL]",
		Run:   runValidate,
	})
}

// ExtraChecks are additional validators registered by protocol packages (for
// example the OpenAPI auth_mode checks of the MCP layer).
var ExtraChecks []func(cfg *config.Config, is *config.Issues)

func runValidate(args []string, out io.Writer) int {
	fs := newFlags("validate", out, "[flags]")
	cfgPath := fs.String("config", "", "config file (default ./agentgate.yaml or /etc/agentgate/agentgate.yaml)")
	online := fs.Bool("online", false, "check name(), version() and decimals() of the x402 asset contract over RPC")
	rpc := fs.String("rpc", os.Getenv("AGENTGATE_RPC_URL"), "JSON-RPC endpoint for --online (or AGENTGATE_RPC_URL)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path, err := FindConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 2
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	is := cfg.Validate()
	for _, chk := range ExtraChecks {
		chk(cfg, is)
	}
	checkSecrets(cfg, is)
	if is.OK() {
		if _, _, err := adapter.Build(cfg); err != nil {
			is.Errors = append(is.Errors, "Caddy configuration: "+err.Error())
		}
	}
	if *online {
		onlineChecks(cfg, *rpc, is)
	}
	fmt.Fprintf(out, "%s %s\n", styleTitle.Render("agentgate validate"), styleDim.Render(path))
	for _, w := range is.Warnings {
		fmt.Fprintln(out, styleWarn.Render("warning:"), w)
	}
	for _, e := range is.Errors {
		fmt.Fprintln(out, styleErr.Render("error:"), e)
	}
	if !is.OK() {
		fmt.Fprintf(out, "%s %d error(s), %d warning(s)\n", styleErr.Render("INVALID"), len(is.Errors), len(is.Warnings))
		return 1
	}
	fmt.Fprintf(out, "%s %d site(s), %d warning(s)\n", styleOK.Render("VALID"), len(cfg.Sites), len(is.Warnings))
	return 0
}

// checkSecrets warns about referenced environment variables that are not set.
func checkSecrets(cfg *config.Config, is *config.Issues) {
	warnEnv := func(site, field, name string) {
		if name != "" && config.IsValidEnvName(name) && os.Getenv(name) == "" {
			is.Warnings = append(is.Warnings, fmt.Sprintf("site %s: %s names %s, which is not set in this environment", site, field, name))
		}
	}
	for _, s := range cfg.Sites {
		if s.MCP.Enabled {
			warnEnv(s.ID, "mcp.static_auth_env", s.MCP.StaticAuthEnv)
		}
		if s.X402.Enabled {
			warnEnv(s.ID, "x402.facilitator.auth_header_env", s.X402.Facilitator.AuthHeaderEnv)
		}
		if c := s.Commerce; c.Enabled {
			if c.Driver == config.DriverWooCommerce {
				warnEnv(s.ID, "commerce.woocommerce.consumer_key_env", c.WooCommerce.ConsumerKeyEnv)
				warnEnv(s.ID, "commerce.woocommerce.consumer_secret_env", c.WooCommerce.ConsumerSecretEnv)
				warnEnv(s.ID, "commerce.woocommerce.webhook_secret_env", c.WooCommerce.WebhookSecretEnv)
			}
			if c.Driver == config.DriverWebhook {
				warnEnv(s.ID, "commerce.webhook.secret_env", c.Webhook.SecretEnv)
			}
			if c.HasProtocol("acp") {
				warnEnv(s.ID, "commerce.acp.allowed_keys_env", c.ACP.AllowedKeysEnv)
				warnEnv(s.ID, "commerce.acp.feed_read_token_env", c.ACP.FeedReadTokenEnv)
				warnEnv(s.ID, "commerce.acp.webhook_secret_env", c.ACP.WebhookSecretEnv)
			}
			if c.Stripe.Enabled {
				warnEnv(s.ID, "commerce.stripe.restricted_key_env", c.Stripe.RestrictedKeyEnv)
			}
		}
	}
}

func onlineChecks(cfg *config.Config, rpcURL string, is *config.Issues) {
	if rpcURL == "" {
		is.Errors = append(is.Errors, "--online needs --rpc URL (or AGENTGATE_RPC_URL)")
		return
	}
	for _, s := range cfg.Sites {
		if !s.X402.Enabled {
			continue
		}
		tok, ok := evm.Presets[s.X402.Preset]
		if s.X402.Preset == "custom" || !ok {
			tok = evm.Token{Network: s.X402.Network, Asset: s.X402.Asset, EIP712Name: s.X402.EIP712Name, EIP712Version: s.X402.EIP712Version, Decimals: s.X402.Decimals}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		res, err := evm.CheckToken(ctx, rpcURL, tok)
		cancel()
		if err != nil {
			is.Errors = append(is.Errors, fmt.Sprintf("site %s: online token check: %v", s.ID, err))
			continue
		}
		for _, m := range res.Mismatches {
			is.Errors = append(is.Errors, fmt.Sprintf("site %s: token %s: %s", s.ID, tok.Asset, m))
		}
	}
}
