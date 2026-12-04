# Operator guide: `front_proxy` mode

In `front_proxy` mode AgentGate **is** the web server of your domain: it binds ports
80 and 443, obtains and renews TLS certificates (Caddy's automatic HTTPS), serves the
agent interfaces and proxies everything else to your site, store or API — over HTTP
(`upstream`) or straight to PHP-FPM (`upstream_fastcgi`, e.g. WordPress/WooCommerce
without Nginx or Apache).

```
             ┌──────────────────────── AgentGate (Caddy v2) ────────────────────────┐
 agents ───▶ │ TLS ▸ access matrix ▸ x402 ▸ content (llms.txt, .md) ▸ MCP ▸ ACP/UCP │ ──▶ origin
 humans ───▶ │                       └──────────── everything else ───────────────▶│      (HTTP or PHP-FPM)
             └──────────────────────────────────────────────────────────────────────┘
```

Use it when you can point DNS at the AgentGate host. If an existing Nginx, Apache or
LiteSpeed must stay in front, use [`sidecar` mode](operator-sidecar.md).

## 1. Install

```sh
brew install ronskii2/tap/agentgate            # macOS / Linux (Homebrew)
# or
docker pull ghcr.io/ronskii2/agentgate:latest  # distroless image, runs as uid 65532
# or download a release archive from GitHub and put `agentgate` on PATH
```

AgentGate is a single static binary: Caddy v2 with the AgentGate modules built in. It
needs no network access at startup and makes no LLM calls.

## 2. Generate the configuration

```sh
agentgate init --domain shop.example.com --profile wordpress \
  --fastcgi unix//run/php/php8.3-fpm.sock --root /var/www/html --out /etc/agentgate
```

Profiles: `api` (OpenAPI → MCP tools, x402), `store` (schema.org JSON-LD offers),
`docs` (content only), `wordpress` (WooCommerce). Then fill in what only you know:

- `commerce.merchant`: legal name, support e-mail, terms/privacy/returns URLs,
  shipping countries. Validation refuses to start a store without them.
- `x402.pay_to`: **your** wallet address. AgentGate is non-custodial: it never holds
  keys and never receives the funds itself. Placeholder and well-known example
  addresses are refused unless `dry_run: true`.
- Secrets: every `*_env` field names an environment variable. Put the values in an
  environment file readable only by the service (see below), never in the YAML.

```sh
agentgate validate --config /etc/agentgate/agentgate.yaml
agentgate validate --config /etc/agentgate/agentgate.yaml --online --rpc https://mainnet.base.org
```

`--online` checks the token contract's `name()`, `version()` and `decimals()` against
the EIP-712 domain AgentGate will sign for.

## 3. Run as a service

`/etc/systemd/system/agentgate.service`:

```ini
[Unit]
Description=AgentGate
After=network-online.target
Wants=network-online.target

[Service]
User=agentgate
Group=agentgate
EnvironmentFile=/etc/agentgate/secrets.env
ExecStart=/usr/local/bin/agentgate run --config /etc/agentgate/agentgate.yaml
ExecReload=/usr/local/bin/agentgate reload --config /etc/agentgate/agentgate.yaml
AmbientCapabilities=CAP_NET_BIND_SERVICE
RuntimeDirectory=agentgate
StateDirectory=agentgate
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
LimitNOFILE=1048576
Restart=on-failure

[Install]
WantedBy=multi-user.target
```

```sh
sudo useradd --system --home /var/lib/agentgate agentgate
sudo install -m 600 -o agentgate /dev/null /etc/agentgate/secrets.env   # then edit it
sudo systemctl enable --now agentgate
```

`secrets.env` holds lines such as `STRIPE_RESTRICTED_KEY=rk_live_…`,
`WC_CONSUMER_KEY=ck_…`, `ACP_PLATFORM_BEARER_KEYS=…`. Stripe keys must be
**restricted** keys (`rk_live_…` / `rk_test_…`); full-access keys `sk_…` are refused.
Create one in the Stripe Dashboard: API keys → Create secret key → Custom
permissions, with Payment Intents — write, Charges and Refunds — write (refunds when
an order cannot be placed) and Shared Payment Tokens — read.

## 4. Check it

```sh
agentgate audit https://shop.example.com            # what an agent sees, scored per profile
curl -s https://shop.example.com/llms.txt | head
curl -s -H 'Accept: text/markdown' https://shop.example.com/about/ | head
agentgate top --config /etc/agentgate/agentgate.yaml # live agent traffic, payments, orders
```

## 5. Day-to-day operations

| Task | Command |
| --- | --- |
| Re-index content / reload the catalog now | `agentgate sync --content --catalog` |
| Push the product feed to an ACP platform | `agentgate sync --acp-feed-push --feed-id … --feed-token-env …` |
| x402 payments that need a manual refund | `agentgate refunds list`, `agentgate refunds mark ID --tx 0x…` |
| Apply a changed configuration | `systemctl reload agentgate` (zero downtime) |
| Metrics | Prometheus at `global.metrics_listen` (`/metrics`, loopback by default) |

**Data.** Each site has its own SQLite database under `global.data_dir`
(`PRAGMA secure_delete = ON`). Back up the directory with the service stopped, or
with `sqlite3 site.db ".backup …"` while it runs. Buyer personal data is scrubbed
after `commerce.pii_retention_hours` (at most 24 h) and never written to logs.

**Admin API.** `global.admin_socket` (a Unix socket by default) controls the running
server; the CLI uses it for `sync` and `reload`. Keep it out of reach of other users.

**Upgrades.** Replace the binary and `systemctl restart agentgate`. Database schema
migrations run automatically at start.

## 6. What AgentGate does not do

See [Honest boundaries](../README.md#honest-boundaries): protocol readiness does not
register you with ChatGPT or Google, and x402 cannot protect HTML that stays open to
human visitors from a scraper that perfectly imitates a browser.
