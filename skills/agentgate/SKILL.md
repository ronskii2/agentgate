---
name: agentgate
description: Set up AgentGate (Caddy v2 gateway) in front of or next to an existing website, store, or REST API to add /llms.txt, *.md mirrors, Accept: text/markdown, MCP (docs/catalog search and OpenAPI tools), x402 USDC paywalls, or ACP/UCP commerce.
---

# AgentGate Setup Procedure

AgentGate is modular: every layer (`content`, `mcp`, `x402`, `commerce`) toggles independently in `agentgate.yaml`. Default to the smallest set of modules the user needs (typically read-only `content` + `mcp` first in `sidecar` mode so human browser traffic is untouched), and enable `x402` or `commerce` only when requested.

All commands are non-interactive and support deterministic exit codes.

## 1. Install

- macOS / Linux (Homebrew): `brew install ronskii2/tap/agentgate`
- Docker: `docker pull ghcr.io/ronskii2/agentgate:latest`
- From source (Go 1.26.10+): `git clone https://github.com/ronskii2/agentgate.git && cd agentgate && make build`

## 2. Audit the Target Site First

Run a machine-readable audit before modifying any web-server configuration:

```sh
agentgate audit https://<DOMAIN> --profile <docs|api|store|wordpress> --json
```

Inspect the JSON output to confirm HTTPS, `robots.txt`, XML sitemap availability, and whether the site already serves `/llms.txt` (do not overwrite an existing curated `/llms.txt` unless the user asks).

## 3. Choose Mode and Modules

- **`sidecar` mode (safest default when Nginx, Apache, or LiteSpeed already serves the site):**
  - AgentGate listens on `127.0.0.1:8787` and reads the origin from a dedicated loopback port or internal listener (zero impact on human browser traffic; proxy loops prevented by dedicated listener or `X-AgentGate-Internal-Bypass`).
  - `global.trusted_proxies` defaults to `["127.0.0.1/32", "::1/128"]` in `sidecar` mode.
  - Ensure public HTML responses carry `Vary: Accept` and negotiated Markdown responses carry `CDN-Cache-Control: no-store` so CDNs (e.g. Cloudflare) never serve Markdown to browsers.
- **`front_proxy` mode:** AgentGate binds `:80`/`:443` directly with automatic TLS (Caddy v2) and supports `upstream` (HTTP) or `upstream_fastcgi` (PHP-FPM).

Generate the starter config and web-server snippets non-interactively:

```sh
agentgate init \
  --domain <DOMAIN> \
  --profile <docs|api|store|wordpress> \
  --mode <sidecar|front_proxy> \
  --server <nginx|apache|litespeed> \
  --out /etc/agentgate
```

Disable any unused modules explicitly (`x402.enabled: false`, `commerce.enabled: false`).

## 4. Configure Secrets Safely and Validate

- **Never** write API keys, webhook secrets, or wallet keys into `agentgate.yaml` or git. Reference environment variable names (`*_env` fields) only.
- Never store merchant wallet private keys or raw card numbers (AgentGate is strictly non-custodial: x402 takes only a public `pay_to` EVM address; Stripe takes only a restricted `rk_*` key via `restricted_key_env`).
- Run validation until it reports zero errors:

```sh
agentgate validate --config /etc/agentgate/agentgate.yaml
```

For live x402 token verification over RPC, also run `--online --rpc <RPC_URL>`.

## 5. Start, Sync, and Verify

1. Start AgentGate (`systemd` or `agentgate run --config /etc/agentgate/agentgate.yaml`).
2. Run an immediate sync: `agentgate sync --config /etc/agentgate/agentgate.yaml`.
3. Test locally against `127.0.0.1:8787` before reloading Nginx/Apache/LiteSpeed (`nginx -t && systemctl reload nginx`).
4. Verify live public endpoints:
   - `agentgate audit https://<DOMAIN> --profile <profile>`
   - `curl -sI https://<DOMAIN>/llms.txt`
   - `curl -sI -H 'Accept: text/markdown' https://<DOMAIN>/<page>`
   - `agentgate top --config /etc/agentgate/agentgate.yaml --once`

## 6. Optional External Onboarding (Only When Enabled)

If the user enabled commerce or x402, guide them through the account-level steps that require their login:
- **Stripe SPT:** create a restricted key (`rk_live_*` / `rk_test_*`) with Payment Intents (write), Charges & Refunds (write), and Shared Payment Tokens (read).
- **ACP (ChatGPT):** prepare the merchant profile, `/_agentgate/feeds/acp.ndjson.gz` feed URL, and `/acp/*` endpoints for OpenAI/Stripe merchant onboarding.
- **UCP (Google Shopping):** verify `/.well-known/ucp` and `/.well-known/jwks.json`, then link the store in Google Merchant Center.
- **x402:** confirm the merchant's public EVM `pay_to` address, facilitator credentials, and switch `dry_run: false` only after verifying dry-run telemetry.
