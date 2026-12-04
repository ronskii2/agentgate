# AgentGate — Product and Architecture Specification (SPEC v3.0)

> This document is the single source of truth for the scope of AgentGate v1.0.
> Every implementation phase is checked against it using [`PHASES.md`](PHASES.md).
> Protocol field names, schemas and error codes are **not** defined here: they come
> from the frozen upstream files in `testdata/specs/upstream/` (see §7.2). If this
> document and a frozen upstream file disagree on a protocol detail, the frozen
> upstream file wins.

```text
Binary / CLI:       agentgate (the name "agate" is forbidden because of a package name collision)
Language & build:   Go 1.26+, strictly CGO_ENABLED=0, core built on Caddy v2
License:            Apache-2.0
Target scope:       Full v1.0 release (EVM x402 v2/v1, MCP, ACP, UCP, Markdown/llms.txt)
Out of v1.0 scope:  Non-EVM blockchains (Solana etc.), built-in headless browser for CSR
```

---

## 1. Purpose, target audience and honest boundaries

`AgentGate` is an open-source gateway for the agentic web: a specialized Caddy v2
build with built-in modules and a configuration adapter. It is placed in front of an
existing website, store or REST API (or next to an existing Nginx, Apache or
LiteSpeed in `sidecar` mode) and exposes five standard interfaces without rewriting
the origin backend:

1. **Content layer:** `/llms.txt`, `/llms-full.txt`, per-section `/llms-{section}.txt`,
   mirror `.md` routes for indexed pages, and safe serving of `Accept: text/markdown`.
2. **Tool layer:** an **MCP** server (`Streamable HTTP`) with search over
   documentation/catalog, commerce tool bindings, and publication of methods from
   `OpenAPI 3.0/3.1`.
3. **Payment layer:** a non-custodial **x402** micropayment gateway (`v2` with `v1`
   compatibility) for EVM networks, on top of HTTP routes and individual MCP tools.
4. **ACP commerce layer:** a signed product feed, the 5 checkout session endpoints and
   the order lifecycle per the Agentic Commerce Protocol (`2026-04-17`).
5. **UCP commerce layer:** the discovery profile `/.well-known/ucp`,
   `/.well-known/jwks.json` (`ES256`) and the Universal Commerce Protocol checkout
   (`2026-08-25`) with `3DS2` support and browser escalation
   (`requires_escalation` → `continue_url`).

### 1.1. Target audience

| Segment | Who deploys it | Problem solved | Key architectural requirement |
| --- | --- | --- | --- |
| **1. API services and data providers** (1–30 people, own VPS / Hetzner / AWS) | Technical founder, Backend Lead | One-off paid API calls from `Claude Code`, `Codex` and external agents without manual account signup or monthly subscriptions. | `OpenAPI → MCP + x402` pipeline that injects an internal service key and forwards the payer address to the upstream. |
| **2. Web studios and non-Shopify stores** (WooCommerce, Shopware, Medusa, custom CMS) | Web studio CTO, Lead DevOps | `ACP`/`UCP`/MCP catalog and checkout for dozens of client stores without touching legacy code. | Multi-domain in a single process, native `php_fastcgi`, and safe `sidecar` snippets for Nginx, Apache and LiteSpeed. |
| **3. Technical media, documentation and knowledge bases** | Developer-publisher, sysadmin | Serving clean Markdown to save AI context, and paid access to structured extracts without breaking SEO. | CDN cache-poisoning protection, offline token counting, and strict isolation of paid routes from search bots. |

### 1.2. Honest product boundaries (mandatory in the documentation and in `audit` output)

* **Protocol readiness vs. closed-platform moderation:** deploying `/.well-known/ucp`,
  `/acp/*` and the feed export covers 100% of the technical protocol requirements.
  However, a native buy button inside the closed storefronts of ChatGPT and Google
  additionally requires merchant registration (a partner application and feed
  submission to OpenAI/Stripe for ACP; linking Google Merchant Center for UCP).
* **Limits of the `x402` paywall:** `x402` enforces payment on every configured API
  endpoint, MCP tool, data export and paid resource regardless of `User-Agent`. At the
  same time, public HTML pages that are left open to humans without authorization
  cannot be protected with a `402` status from a scraper that fully imitates Chrome
  without showing a paywall to real visitors.

---

## 2. Inviolable engineering axioms

1. **Single Caddy v2 proxy core:** a hand-written HTTP/TLS server, `ReverseProxy` or
   `FastCGI` implementation is forbidden. The `agentgate` binary is built on the
   Caddy v2 core (`caddycmd`) and inherits automatic TLS, HTTP/3, `php_fastcgi`,
   `trusted_proxies`, multi-domain support and hot config reload.
2. **Zero LLM calls inside the gateway:** all traffic processing, HTML cleanup, schema
   building and validation are fully deterministic.
3. **Non-custodial operation and honest money protection:**
   * The gateway never stores the private keys of the merchant wallet (`pay_to`) nor
     raw card data.
   * In `verify_then_settle` mode (for idempotent reads), money is never charged when
     the upstream fails, and the response is never released to the client before
     `/settle` is confirmed.
   * In `settle_first` mode (for `POST`, heavy computations and streaming responses):
     since the gateway does not own the merchant wallet key and cannot send an
     on-chain refund itself, an upstream failure issues a long-lived retry credit
     (7 days by default). When it expires, or a refund is requested, the record is
     moved into the immutable accounting ledger `refund_ledger` (`refund_due`) and the
     merchant is alerted.
   * For physical goods, `x402` stablecoin payment is disabled by default in favor of
     reversible card payments (`Stripe SPT` with a restricted `rk_*` key) or browser
     checkout (`continue_url`).
4. **100% offline start (`CGO_ENABLED=0`):** the binary does not download tokenizer
   vocabularies, schemas or configs from the network at startup. All built-in
   reference data is embedded with `go:embed`.
5. **Cryptographic and on-disk PII hygiene:** every SQLite connection has
   `PRAGMA secure_delete = ON`. Buyer personal data is wiped 24 hours after order
   completion simultaneously in all database tables (followed by
   `PRAGMA wal_checkpoint(TRUNCATE)`) and never appears in process logs.

---

## 3. Deployment architecture and loop prevention

### 3.1. Two operating modes and capability matrix

| Capability | `mode: front_proxy` (Caddy on `:80`/`:443`) | `mode: sidecar` (`127.0.0.1:8787` behind a web server) |
| --- | --- | --- |
| Serving `/llms*.txt`, `/mcp`, `/.well-known/ucp`, `/ucp/*`, `/acp/*` | Full support | Full support (via path proxying) |
| `x402` paywall on APIs and exports | Full support | Full support (with proxy-loop protection) |
| Mirror `*.md` routes for indexed pages | Full support | Full support (on cache `404` — fall back to the main server) |
| `Link` header and `Accept: text/markdown` on regular URLs | Done by `AgentGate` itself | Done by the generated Nginx / Apache / LiteSpeed snippet |
| Bot telemetry on regular public HTML pages | Available (`html_pass`) | **Not available** (HTML traffic does not pass through `AgentGate`) |
| Direct WordPress operation without an intermediate HTTP server | Native via `upstream_fastcgi` (`php-fpm`) | Via the existing Nginx / Apache / LiteSpeed |

### 3.2. Infinite-loop protection in `sidecar` mode (`Nginx / Apache / LiteSpeed + PHP-FPM`)

A typical WordPress/WooCommerce installation runs as `web server → php-fpm` without a
separate internal application HTTP port. To prevent `AgentGate`'s own requests to the
upstream (for `sitemap.xml`, pages, the `WooCommerce API`, or when proxying a paid
`x402` call) from looping back into `AgentGate`, a double protection is implemented:

1. **Configuration decoupling in the generator
   `agentgate init --mode sidecar --server [nginx|apache|litespeed]`:**
   * For **Nginx**, `nginx-agentgate.conf` is generated with a dedicated local block
     `listen 127.0.0.1:8089;` (without rules that divert to `:8787`), which is set as
     the `upstream` in `agentgate.yaml`, plus a `map $http_accept` for safe routing of
     `text/markdown` with the header `CDN-Cache-Control: no-store`.
   * For **Apache (`httpd` 2.4+)** and **LiteSpeed / OpenLiteSpeed**, the files
     `apache-agentgate.conf` and `litespeed-agentgate.conf` are generated on top of
     `mod_rewrite` + `mod_proxy_http`, where every `RewriteRule` to `127.0.0.1:8787`
     carries the mandatory exclusion condition for the internal signed header
     `RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !=<random_local_token>`.
2. **Hard loop breaker in `AgentGate`:** every outgoing request to the upstream is
   tagged with `Via: 1.1 agentgate` and an incrementing `X-AgentGate-Hop` counter. If a
   request with `X-AgentGate-Hop >= 2` arrives at the gateway (an administrator
   misconfiguration), the gateway immediately breaks the chain with
   `508 Loop Detected` and logs precise remediation instructions.

---

## 4. SQLite storage schema (an isolated file per `site_id`)

Every table indexed through external-content `FTS5` tables must have an explicit
primary key `id INTEGER PRIMARY KEY` (an alias of the system `rowid`, which is
guaranteed **not to be renumbered** by `VACUUM`) and be kept in sync by strict
triggers.

```sql
PRAGMA journal_mode = WAL;
PRAGMA synchronous = NORMAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;
PRAGMA secure_delete = ON;

-- 1. Content pages and documentation
CREATE TABLE resources (
    id                INTEGER PRIMARY KEY, -- stable rowid for FTS5, safe across VACUUM
    path              TEXT NOT NULL UNIQUE,
    canonical_url     TEXT NOT NULL,
    is_native_md      INTEGER NOT NULL DEFAULT 0, -- 1 if the upstream really serves its own .md file
    title             TEXT NOT NULL,
    summary           TEXT NOT NULL,
    section           TEXT NOT NULL DEFAULT 'general',
    priority          INTEGER NOT NULL DEFAULT 0,
    markdown_body     TEXT NOT NULL,
    estimated_tokens  INTEGER NOT NULL, -- estimate via offline o200k_base
    html_bytes        INTEGER NOT NULL,
    md_bytes          INTEGER NOT NULL,
    content_hash      TEXT NOT NULL,
    etag              TEXT NOT NULL,
    render_status     TEXT NOT NULL DEFAULT 'ok', -- 'ok' | 'csr_empty_shell' | 'parse_error'
    access_policy     TEXT NOT NULL DEFAULT 'public', -- 'public' | 'x402' | 'excluded'
    updated_at        INTEGER NOT NULL
);

CREATE VIRTUAL TABLE resources_fts USING fts5(
    title, summary, section, markdown_body,
    content='resources', content_rowid='id'
);

CREATE TRIGGER resources_ai AFTER INSERT ON resources WHEN new.render_status = 'ok' BEGIN
    INSERT INTO resources_fts(rowid, title, summary, section, markdown_body)
    VALUES (new.id, new.title, new.summary, new.section, new.markdown_body);
END;
CREATE TRIGGER resources_ad AFTER DELETE ON resources WHEN old.render_status = 'ok' BEGIN
    INSERT INTO resources_fts(resources_fts, rowid, title, summary, section, markdown_body)
    VALUES ('delete', old.id, old.title, old.summary, old.section, old.markdown_body);
END;
CREATE TRIGGER resources_au AFTER UPDATE ON resources BEGIN
    INSERT INTO resources_fts(resources_fts, rowid, title, summary, section, markdown_body)
    VALUES ('delete', old.id, old.title, old.summary, old.section, old.markdown_body);
    INSERT INTO resources_fts(rowid, title, summary, section, markdown_body)
    SELECT new.id, new.title, new.summary, new.section, new.markdown_body
    WHERE new.render_status = 'ok';
END;

-- 2. Product offers
-- offer_id derivation rule:
--   WooCommerce: 'wc_' || product_id || '_' || coalesce(variation_id, 0) (does not change when the URL slug changes!)
--   JSON-LD:     'gtin_' || gtin, else 'sku_' || sku, else 'id_' || @id, and only as a last resort a hash of the URL
CREATE TABLE offers (
    id               INTEGER PRIMARY KEY, -- stable rowid for FTS5
    offer_id         TEXT NOT NULL UNIQUE,
    sku              TEXT,
    gtin             TEXT,
    parent_group_id  TEXT,
    title            TEXT NOT NULL,
    description      TEXT NOT NULL,
    brand            TEXT,
    category         TEXT,
    price_minor      INTEGER NOT NULL,
    currency         TEXT NOT NULL,
    availability     TEXT NOT NULL, -- 'in_stock' | 'out_of_stock' | 'preorder' | 'backorder'
    stock_qty        INTEGER,
    item_condition   TEXT NOT NULL DEFAULT 'new',
    fulfillment_kind TEXT NOT NULL DEFAULT 'physical', -- 'physical' | 'digital'
    attributes_json  TEXT NOT NULL DEFAULT '{}',
    images_json      TEXT NOT NULL DEFAULT '[]',
    source_url       TEXT NOT NULL,
    checkout_url     TEXT,
    updated_at       INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_offers_sku_nonempty ON offers(sku) WHERE sku IS NOT NULL AND sku != '';

CREATE VIRTUAL TABLE offers_fts USING fts5(
    sku, title, description, brand, category, attributes_json,
    content='offers', content_rowid='id'
);

CREATE TRIGGER offers_ai AFTER INSERT ON offers BEGIN
    INSERT INTO offers_fts(rowid, sku, title, description, brand, category, attributes_json)
    VALUES (new.id, coalesce(new.sku, ''), new.title, new.description, coalesce(new.brand, ''), coalesce(new.category, ''), new.attributes_json);
END;
CREATE TRIGGER offers_ad AFTER DELETE ON offers BEGIN
    INSERT INTO offers_fts(offers_fts, rowid, sku, title, description, brand, category, attributes_json)
    VALUES ('delete', old.id, coalesce(old.sku, ''), old.title, old.description, coalesce(old.brand, ''), coalesce(old.category, ''), old.attributes_json);
END;
CREATE TRIGGER offers_au AFTER UPDATE ON offers BEGIN
    INSERT INTO offers_fts(offers_fts, rowid, sku, title, description, brand, category, attributes_json)
    VALUES ('delete', old.id, coalesce(old.sku, ''), old.title, old.description, coalesce(old.brand, ''), coalesce(old.category, ''), old.attributes_json);
    INSERT INTO offers_fts(rowid, sku, title, description, brand, category, attributes_json)
    VALUES (new.id, coalesce(new.sku, ''), new.title, new.description, coalesce(new.brand, ''), coalesce(new.category, ''), new.attributes_json);
END;

-- 3. Operations from OpenAPI 3.0/3.1
CREATE TABLE operations (
    op_id               TEXT PRIMARY KEY,
    http_method         TEXT NOT NULL,
    upstream_path       TEXT NOT NULL,
    summary             TEXT NOT NULL,
    description         TEXT NOT NULL,
    input_schema_json   TEXT NOT NULL,
    output_schema_json  TEXT,
    safety_class        TEXT NOT NULL, -- 'read' | 'write' | 'destructive'
    mcp_exposed         INTEGER NOT NULL DEFAULT 0,
    auth_mode           TEXT NOT NULL, -- 'none' | 'static_key' | 'passthrough_bearer'
    x402_rule_id        TEXT,
    updated_at          INTEGER NOT NULL
);

-- 4. Checkout sessions and distributed saga step
CREATE TABLE checkout_sessions (
    id                       TEXT PRIMARY KEY,
    protocol                 TEXT NOT NULL, -- 'acp' | 'ucp' | 'mcp'
    actor_key_hash           TEXT NOT NULL, -- for per-client open-session quotas
    internal_state           TEXT NOT NULL, -- 'incomplete' | 'ready' | 'escalated' | 'processing' | 'completed' | 'canceled'
    saga_step                TEXT NOT NULL DEFAULT 'none',
    -- 'none' | 'creating_pending_order' | 'verifying_totals' | 'charging_payment' | 'capturing_payment' | 'marking_order_paid' | 'compensating' | 'done'
    currency                 TEXT NOT NULL,
    line_items_json          TEXT NOT NULL,
    buyer_json               TEXT,          -- wiped after 24h
    shipping_address_json    TEXT,          -- wiped after 24h
    fulfillment_options_json TEXT NOT NULL DEFAULT '[]',
    selected_fulfillment_id  TEXT,
    totals_json              TEXT NOT NULL,
    messages_json            TEXT NOT NULL DEFAULT '[]',
    continue_url             TEXT,
    upstream_cart_token      TEXT,
    upstream_order_id        TEXT,
    payment_provider         TEXT,          -- 'stripe_spt' | 'x402' | 'browser_handoff'
    payment_intent_id        TEXT,
    stripe_charge_id         TEXT,          -- ch_... for a regular refund in WooCommerce
    pii_redacted             INTEGER NOT NULL DEFAULT 0,
    lease_expires_at         INTEGER,       -- to recover stuck sagas after a process crash
    expires_at               INTEGER NOT NULL,
    completed_at             INTEGER,
    created_at               INTEGER NOT NULL,
    updated_at               INTEGER NOT NULL
);
CREATE INDEX idx_sessions_actor_open ON checkout_sessions(actor_key_hash, internal_state);
CREATE INDEX idx_sessions_saga_recovery ON checkout_sessions(internal_state, lease_expires_at);
CREATE INDEX idx_sessions_pii_gc ON checkout_sessions(pii_redacted, internal_state, updated_at);

-- 5. Local stock reservations (for the digital driver and limits)
CREATE TABLE stock_reservations (
    reservation_id      TEXT PRIMARY KEY,
    checkout_session_id TEXT NOT NULL REFERENCES checkout_sessions(id) ON DELETE CASCADE,
    offer_id            TEXT NOT NULL REFERENCES offers(offer_id) ON DELETE CASCADE,
    qty                 INTEGER NOT NULL,
    status              TEXT NOT NULL, -- 'active' | 'committed' | 'released'
    expires_at          INTEGER NOT NULL,
    created_at          INTEGER NOT NULL
);
CREATE INDEX idx_reservations_active ON stock_reservations(offer_id, status, expires_at);

-- 6. Order lifecycle and outgoing webhook queue (Transactional Outbox)
CREATE TABLE orders (
    order_id            TEXT PRIMARY KEY,
    checkout_session_id TEXT UNIQUE REFERENCES checkout_sessions(id),
    upstream_order_id   TEXT NOT NULL UNIQUE,
    protocol            TEXT NOT NULL,
    status              TEXT NOT NULL, -- 'processing' | 'shipped' | 'delivered' | 'canceled' | 'refunded'
    tracking_json       TEXT NOT NULL DEFAULT '[]',
    totals_json         TEXT NOT NULL,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL
);

CREATE TABLE webhook_outbox (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id        TEXT NOT NULL REFERENCES orders(order_id),
    target_url      TEXT NOT NULL,
    event_type      TEXT NOT NULL, -- 'order.created' | 'order.updated' | 'order.shipped' | 'order.refunded'
    payload_json    TEXT NOT NULL, -- wiped 24h after delivery
    pii_redacted    INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'pending', -- 'pending' | 'delivered' | 'dead_letter'
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at INTEGER NOT NULL,
    delivered_at    INTEGER,
    created_at      INTEGER NOT NULL
);

-- 7. Idempotency keys (with a lease against hanging forever after a crash)
CREATE TABLE idempotency_keys (
    scope            TEXT NOT NULL,
    idem_key         TEXT NOT NULL,
    endpoint         TEXT NOT NULL,
    request_hash     TEXT NOT NULL,
    status_code      INTEGER,       -- NULL while the request is in flight
    response_headers TEXT,
    response_body    TEXT,          -- deleted entirely when the TTL (24h) expires
    lease_expires_at INTEGER NOT NULL,
    created_at       INTEGER NOT NULL,
    expires_at       INTEGER NOT NULL,
    PRIMARY KEY (scope, idem_key)
);

-- 8. x402 payment register
CREATE TABLE payment_receipts (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    network          TEXT NOT NULL, -- CAIP-2: 'eip155:8453' | 'eip155:84532'
    asset            TEXT NOT NULL, -- ERC-20 contract address, lowercase
    payer_address    TEXT NOT NULL,
    client_nonce     TEXT NOT NULL, -- 32-byte hex EIP-3009 nonce
    pay_to           TEXT NOT NULL,
    amount_atomic    TEXT NOT NULL,
    state            TEXT NOT NULL, -- 'verifying' | 'verified_inflight' | 'settling' | 'settled' | 'aborted' | 'failed_settle'
    tx_hash          TEXT,
    route_target     TEXT NOT NULL,
    lease_expires_at INTEGER NOT NULL,
    error_detail     TEXT,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    UNIQUE (network, asset, payer_address, client_nonce)
);
CREATE INDEX idx_receipts_payer_state ON payment_receipts(network, asset, payer_address, state);

-- 9. Long-lived retry credits and the x402 refund ledger
CREATE TABLE retry_vouchers (
    voucher_id    TEXT PRIMARY KEY,
    receipt_id    INTEGER NOT NULL UNIQUE REFERENCES payment_receipts(id),
    payer_address TEXT NOT NULL,
    route_target  TEXT NOT NULL,
    req_body_hash TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'active', -- 'active' | 'redeemed' | 'moved_to_refund'
    expires_at    INTEGER NOT NULL, -- +7 days by default
    created_at    INTEGER NOT NULL
);

CREATE TABLE refund_ledger (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    receipt_id    INTEGER NOT NULL UNIQUE REFERENCES payment_receipts(id),
    network       TEXT NOT NULL,
    asset         TEXT NOT NULL,
    payer_address TEXT NOT NULL,
    amount_atomic TEXT NOT NULL,
    original_tx   TEXT,
    reason        TEXT NOT NULL, -- 'upstream_5xx_voucher_expired' | 'client_requested_refund'
    status        TEXT NOT NULL DEFAULT 'refund_due', -- 'refund_due' | 'refunded_manually'
    refund_tx     TEXT,
    created_at    INTEGER NOT NULL,
    resolved_at   INTEGER
);

-- 10. Emergency reconciliation queue for payments and orders
CREATE TABLE failed_fulfillments (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    checkout_session_id TEXT NOT NULL,
    upstream_order_id   TEXT,
    payment_intent_id   TEXT NOT NULL,
    stage               TEXT NOT NULL, -- 'mark_paid_failed' | 'auto_refund_failed' | 'cancel_hold_failed'
    payload_json        TEXT NOT NULL, -- wiped 24h after resolved = 1
    pii_redacted        INTEGER NOT NULL DEFAULT 0,
    retry_count         INTEGER NOT NULL DEFAULT 0,
    next_retry_at       INTEGER NOT NULL,
    resolved            INTEGER NOT NULL DEFAULT 0,
    last_error          TEXT,
    resolved_at         INTEGER,
    created_at          INTEGER NOT NULL
);

-- 11. Local agent-traffic telemetry
CREATE TABLE agent_events (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    ts                 INTEGER NOT NULL,
    agent_id           TEXT NOT NULL,
    auth_tier          TEXT NOT NULL,
    protocol           TEXT NOT NULL,
    method             TEXT NOT NULL,
    path               TEXT NOT NULL,
    status_code        INTEGER NOT NULL,
    bytes_sent         INTEGER NOT NULL,
    estimated_tokens   INTEGER NOT NULL DEFAULT 0,
    html_bytes_saved   INTEGER NOT NULL DEFAULT 0,
    revenue_usd_micros INTEGER NOT NULL DEFAULT 0,
    shadow_usd_micros  INTEGER NOT NULL DEFAULT 0,
    error_code         TEXT,
    latency_us         INTEGER NOT NULL
);
CREATE INDEX idx_agent_events_ts ON agent_events(ts);
```

---

## 5. Functional modules and state machines

### 5.1. Access priority matrix and bot identification

The order of checks on an incoming request is strictly deterministic and rules out
bypassing payment by forging the `User-Agent` header:

1. **Trusted-header scrubbing:** every incoming header with the `X-AgentGate-*` prefix
   is unconditionally removed.
2. **Explicit `x402` rules (highest priority):** if the route or the invoked MCP tool
   matches an `x402.rules` entry, the payment requirement applies **to every client
   without exception** — including browsers, a search crawler verified by `FCrDNS`,
   and messengers. No allowlist can bypass an explicit `x402` rule.
3. **Commerce protocol authentication (`/acp/*`, mutating `/ucp/*`):** platform keys /
   signatures and open-session quotas are checked (see §5.5).
4. **Public-web allowlist (applies ONLY to `GET`/`HEAD` of free public HTML pages,
   `/robots.txt`, `/sitemap*.xml`, `/favicon.ico` and RSS):**
   * Search bots (`Googlebot`, `Bingbot`, `Applebot`, `DuckDuckBot`, `YandexBot`)
     confirmed by forward-confirmed reverse DNS (`FCrDNS`), using the real client IP
     resolved through `trusted_proxies`.
   * Link-preview bots (`TelegramBot`, `Slackbot`, `Twitterbot`, `Discordbot`,
     `WhatsApp`, `facebookexternalhit`, `LinkedInBot`) — allowed only for `GET`/`HEAD`
     of free HTML pages, with a strict per-subnet token-bucket limit.
5. **`Web Bot Auth` verification:** implemented per the IETF draft family
   (`draft-meunier-web-bot-auth-architecture` and RFC 9421). The `Signature-Agent`
   header is verified strictly against an explicit allowlist of trusted key
   directories from the config (`trusted_key_directories`, empty by default, plus
   built-in keys from the configuration; no arbitrary outbound requests to
   client-supplied URLs, and private IP ranges fully blocked in `net.Dialer`).

### 5.2. Content layer: `llms.txt`, safe `*.md` and offline tokenization

* **Offline tokenizer:** the tokenizer ships with an embedded vocabulary
  (`tiktoken-go-loader` / `go:embed` for `o200k_base`). The field and header are named
  `X-Estimated-Tokens: <n>; tokenizer="o200k_base"`; the documentation states
  explicitly that for models outside the OpenAI family this is an approximation.
* **Protection of genuine upstream `.md` files:** a request `GET /path/to/doc.md`
  serves generated Markdown from SQLite **only if** the `resources` table contains an
  indexed HTML resource `/path/to/doc` with `render_status = 'ok'` and
  `is_native_md = 0`. In every other case (for example `/CHANGELOG.md` or `/README.md`
  in the upstream), the request goes to the upstream transparently, without
  interception.
* **CDN cache-poisoning and search-duplicate protection:**
  * Generated `*.md` mirrors and `?_format=md` always carry the header
    `X-Robots-Tag: noindex, nofollow`.
  * On regular URLs, responses selected by `Accept: text/markdown` always carry
    `Cache-Control: private, no-store`, `CDN-Cache-Control: no-store` and
    `Vary: Accept`.
* **CSR/SPA detector and limits:** pages without server-side rendering are marked
  `csr_empty_shell` and excluded from output; `/llms-full.txt` is hard-capped by
  `max_full_bytes` (`2 MiB`) and is split into `/llms-{section}.txt`.

### 5.3. `x402` payment gateway (EVM only in `v1.0`)

* **Built-in token registry and `EIP-712` verification:** the binary embeds a table of
  reference parameters for popular contracts, which removes the `EIP-712` domain name
  mismatch between mainnet and testnet:

  ```text
  Preset: base-mainnet-usdc
    network:            eip155:8453
    asset:              0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913
    eip712_name:        "USD Coin"
    eip712_version:     "2"
    decimals:           6

  Preset: base-sepolia-usdc
    network:            eip155:84532
    asset:              0x036CbD53842c5426634e7929541eC2318f3dCF7e
    eip712_name:        "USDC"
    eip712_version:     "2"
    decimals:           6
  ```

  `agentgate validate` rejects known placeholder/example addresses (`0x000...`,
  `0x...dEaD` and test addresses from the documentation) when `dry_run: false`, and
  with `--online` checks `name()`, `version()` and `decimals()` directly against the
  contract over RPC.
* **No hand-written relayer:** verification and settlement use the official Go `x402`
  package and the standard facilitator protocol (`x402_testnet` for testnets only;
  `cdp` or any self-hosted / compatible `http_facilitator` for mainnet, which must
  correctly support smart wallets including `EIP-1271` and `EIP-6492`).
* **`verify_then_settle` safeguards (allowed only for idempotent, bufferable
  `GET`/`HEAD`):**
  1. **Per-payer serialization against parallel balance draining:** the gateway holds
     a mutex/semaphore on the tuple `(network, asset, payer_address)` with the default
     `max_inflight_per_payer: 1` (wait queue up to 10 s). A second concurrent request
     from the same wallet does not enter `/verify` until the first one completes
     `/settle` on-chain.
  2. **Signature lifetime window check:** before contacting the upstream, the gateway
     checks `now + upstream_timeout + settle_grace_seconds (30s) + clock_skew (5s) <=
     validBefore`. If the margin is insufficient, the request is rejected immediately
     with `402`.
  3. **Limit on free `aborted` failures:** at most `10` upstream `4xx`/`5xx` responses
     per 5 minutes per `payer_address` or IP subnet; above that, `429 Too Many
     Requests` is returned.
  4. **Response buffering until `/settle` completes:** a `2xx` upstream response is
     buffered in memory (limit `max_buffered_response_bytes`, default `4 MiB`; if the
     response exceeds the limit or uses streaming `text/event-stream`, the config must
     use `settle_first` mode). The response body is sent to the client **strictly
     after** `/settle` returns successfully. If `/settle` fails, the buffer is
     destroyed, the record gets the `failed_settle` status, and the client receives
     `402` — data is never released for free.
* **`settle_first` mode (mandatory for `POST`, streaming responses and paid MCP
  computations):**
  1. `/verify` and `/settle` are executed first.
  2. The upstream request is forcibly given the deterministic header
     `Idempotency-Key: agw_rcpt_{receipt_id}` (plus `X-AgentGate-Paid: true` and
     `X-AgentGate-Payer: {payer_address}`).
  3. If the upstream returns `5xx` or a network timeout, the gateway creates a
     `retry_vouchers` record (valid for `7 days`) and returns a signed retry token in
     the HTTP header `AgentGate-Retry-Voucher` (for REST) or in
     `result._meta["x402/retry-voucher"]` (for MCP). A repeated call with this token
     forwards the very same `Idempotency-Key: agw_rcpt_{receipt_id}`, ruling out
     duplicated operations on an idempotent backend.
  4. A background worker moves every voucher that expired unused (or that was
     explicitly presented to `POST /_agentgate/x402/request-refund`) into the
     `refund_ledger` table with status `refund_due`, incrementing the metric
     `agentgate_x402_refunds_due_total`, so that the merchant pays the refund out via
     `agentgate refunds list`.

### 5.4. `MCP` module (`Streamable HTTP`) and upstream authorization rules

* Built on the official MCP Go SDK. By default only `GET` operations from `OpenAPI` are
  published; `write` and `destructive` operations require explicit listing in the
  config allowlist.
* **`auth_mode` logic without contradicting anonymous payment:**
  * If an **`x402`** payment rule is attached to the operation, the default auth mode
    is **`static_key`**: the calling agent does not need to register on the site; after
    verifying payment, the gateway itself injects the internal upstream service token
    and passes the payer identifier in `X-AgentGate-Payer`. (When `static_key` is
    enabled on routes with paths like `/me`, `/user`, `/account`, the config validator
    emits a security warning.)
  * If the operation is **free** and has a `security` block in `OpenAPI`, the default
    is **`passthrough_bearer`** (the client's `Authorization` is forwarded as is).
* **`x402` payment inside `MCP`:** implemented strictly per the transport specification
  `specs/transports-v2/mcp.md` from the official `x402` repository (keys
  `params._meta["x402/payment"]` and `result._meta["x402/payment-response"]`; the
  format of the payment-required signal is fixed in Phase 0 from the reference `x402`
  package and must pass a check with the native client).
* **Purchases via `MCP`:** since arbitrary MCP clients (`Claude Code`, `Codex`) have no
  `Stripe SPT` platform tokens, the cart tools are aligned with the official ACP MCP
  binding, and:
  * for physical goods, the final step returns a `continue_url` so a human can pay
    instantly in a browser;
  * for digital goods (`fulfillment_kind = 'digital'`), direct `x402` payment inside
    `_meta` is additionally allowed.

### 5.5. Commerce core (`ACP 2026-04-17` and `UCP 2026-08-25`), session protection and the `Order-First` saga

* **Authentication and protection against session spam:**
  * `/acp/*` endpoints require a valid platform `Bearer` key from
    `commerce.acp.allowed_keys_env` and/or a request signature per the ACP
    specification. Anonymous requests are rejected with `401`.
  * Mutating `/ucp/*` endpoints require a valid RFC 9421 signature from a key in the
    trusted registry (except for the stateless `driver: "json_ld"` mode, where no CMS
    carts are created and no stock is reserved).
  * Each authenticated actor is limited by `max_open_sessions_per_actor` (default `5`,
    idle session TTL `15 minutes`).
* **Mandatory merchant profile (`merchant`):** the commerce config fails validation
  without complete merchant details (`legal_name`, `display_name`, `support_email`,
  `terms_url`, `privacy_url`, `return_policy_url`, `return_window_days`,
  `shipping_countries`), which are included in the ACP product feed export and in
  checkout responses.
* **`UCP 2026-08-25` changes:** `ES256` public keys are published at the standard
  `/.well-known/jwks.json`, and the `/.well-known/ucp` structure and `3DS2` flow are
  built strictly per the `2026-08-25` schema frozen in Phase 0.
* **Reliable `Order-First` saga for `Stripe SPT` + `WooCommerce`:** to rule out lost
  money, total mismatches between the `Store API` and `REST v3`, and duplicate orders
  on timeouts, checkout completion (`complete`) runs strictly in the following order,
  with each step recorded in `checkout_sessions.saga_step`:
  1. **`creating_pending_order`:** if `upstream_order_id` in the session is still
     empty, the gateway first looks up a WooCommerce order by the unique meta field
     `_agentgate_session_id == session.id` (protection against re-creation when a
     network response is lost), and if there is none, creates an order via
     `POST /wp-json/wc/v3/orders` with status **`pending`** (`set_paid: false`). The
     returned `upstream_order_id` is committed to SQLite immediately.
  2. **`verifying_totals`:** the created order's `wc_order.total` and currency are
     compared with the session's frozen total `session.totals.total` (computed earlier
     via the `Store API /wc/store/v1/cart`). On a mismatch of even 1 minor currency
     unit, the `pending` order in WooCommerce is immediately moved to `cancelled`, and
     the client receives a cart recalculation error **before any call to Stripe**.
  3. **`charging_payment`:** a versioned Stripe HTTP client is called (with a pinned
     API version header to support
     `payment_method_data[shared_payment_granted_token]`, using a restricted **`rk_*`**
     key with only `PaymentIntents: write` and `Refunds: write` permissions, and the
     header `Idempotency-Key: agw_pi_{session.id}`):
     * If the Stripe response has status **`requires_action` (`3DS2`)**, the session
       moves to `escalated` (`UCP`: `requires_escalation` with the `3DS2` URL in
       `continue_url`; `ACP`: the standard escalation/action response per the
       `2026-04-17` schema), and the `pending` order is kept until confirmation.
     * If a two-phase hold is available for SPT (`requires_capture`), the gateway
       checks database readiness and calls `Capture` (`capturing_payment`); if
       `Capture` fails, the hold is canceled and the `pending` order is moved to
       `cancelled`.
  4. **`marking_order_paid`:** the identifier of the actual charge, **`latest_charge`
     (`ch_...`)**, is extracted from the successful `PaymentIntent` (with
     `expand[]=latest_charge` if needed). The WooCommerce order is updated via
     `PUT /wp-json/wc/v3/orders/{id}` with `status: "processing"`,
     **`transaction_id: "{ch_id}"`** and the meta fields `_stripe_intent_id: "{pi_id}"`,
     `_stripe_charge_captured: "yes"`.
  5. **Emergency completion and crash recovery:** if the process crashed on any of
     steps 1–4, or the network to WooCommerce dropped after the Stripe charge, the
     background saga recovery worker (`saga_reconciler`), driven by
     `lease_expires_at`, queries the `PaymentIntent` state by `agw_pi_{session.id}` in
     Stripe and the order state in WooCommerce, and drives the `pending` order to
     `processing` (and if the order was forcibly deleted on the CMS side, it
     automatically issues a refund via `POST /v1/refunds` in Stripe, or raises a
     critical incident in `failed_fulfillments`).
* **Post-order events (Order Webhooks):** the gateway accepts signed status-change and
  tracking-number webhooks from WooCommerce
  (`POST /_agentgate/webhooks/woocommerce`, verifying `X-WC-Webhook-Signature`) and
  from the `webhook` driver, updates the `orders` table, and guarantees delivery of
  notifications to platforms via the `webhook_outbox` table.

### 5.6. Background collectors for garbage and stuck transactions

Every 60 seconds (and immediately at process start) three system workers run:

1. **`stale_lease_reaper`:** deletes `idempotency_keys` records left hanging by a crash
   (`status_code IS NULL AND lease_expires_at < now`), moves expired `payment_receipts`
   from `verifying` to `aborted`, reconciles stuck `settling` receipts with the
   facilitator, and wakes `saga_reconciler` for unfinished `checkout_sessions`.
2. **`session_and_voucher_gc`:** expires abandoned checkout sessions, releases
   `stock_reservations`, and moves expired `retry_vouchers` into `refund_ledger`
   (`refund_due`).
3. **`pii_scrubber`:** for all records completed more than 24 hours ago, replaces PII
   with `"[REDACTED]"` in `checkout_sessions`, `webhook_outbox` and
   `failed_fulfillments`, deletes expired `idempotency_keys` rows, and then runs
   `PRAGMA wal_checkpoint(TRUNCATE)`. The Caddy logger has a mandatory filter that
   masks authorization headers, payment headers and buyer fields.

---

## 6. Reference configuration `agentgate.yaml`

```yaml
global:
  mode: "front_proxy"               # "front_proxy" | "sidecar"
  sidecar_listen: "127.0.0.1:8787"
  data_dir: "/var/lib/agentgate"
  admin_socket: "unix//run/agentgate.sock"
  metrics_listen: "127.0.0.1:9187"
  trusted_proxies:
    - "127.0.0.1/32"

sites:
  - id: "store_main"
    domains: ["shop.example.test"]
    # In front_proxy mode either an HTTP upstream or direct php_fastcgi is supported:
    upstream: "http://127.0.0.1:8089"
    # upstream_fastcgi: "unix//run/php/php8.3-fpm.sock"
    # document_root: "/var/www/html"

    identity:
      verify_web_bot_auth: true
      verify_search_rdns: true
      ucp_signing_key_file: "/var/lib/agentgate/keys/store_es256.pem"
      trusted_key_directories: []   # explicit list of trusted HTTPS key directories

    content:
      enabled: true
      sitemap_url: "/sitemap.xml"
      docs_sync_interval: "30m"
      max_full_bytes: 2097152
      exclude_paths: ["/wp-admin/*", "/cart/*", "/checkout/*", "/my-account/*"]

    mcp:
      enabled: true
      path: "/mcp"
      openapi_spec: "./openapi.json"
      static_auth_header: "Authorization"
      static_auth_env: "INTERNAL_UPSTREAM_API_KEY"
      allow_write_ops: []
      allow_destructive_ops: []

    commerce:
      enabled: true
      protocols: ["ucp", "acp", "mcp"]
      catalog_sync_interval: "5m"
      pii_retention_hours: 24
      max_open_sessions_per_actor: 5
      merchant:
        legal_name: "Example Goods LLC"
        display_name: "Example Goods"
        support_email: "support@shop.example.test"
        terms_url: "https://shop.example.test/terms"
        privacy_url: "https://shop.example.test/privacy"
        return_policy_url: "https://shop.example.test/returns"
        return_window_days: 30
        shipping_countries: ["US", "JP", "DE"]
      driver: "woocommerce"         # "json_ld" | "woocommerce" | "webhook" | "digital"
      woocommerce:
        base_url: "http://127.0.0.1:8089"
        consumer_key_env: "WC_CONSUMER_KEY"
        consumer_secret_env: "WC_CONSUMER_SECRET"
        webhook_secret_env: "WC_WEBHOOK_SECRET"
      acp:
        allowed_keys_env: "ACP_PLATFORM_BEARER_KEYS"
        feed_export_path: "/_agentgate/feeds/acp.ndjson.gz"
        feed_read_token_env: "ACP_FEED_TOKEN"
      stripe:
        enabled: true
        restricted_key_env: "STRIPE_RESTRICTED_KEY" # strictly rk_live_... or rk_test_...
        api_version_header: "2026-03-31.basil"      # to be confirmed from the Phase 0 files

    x402:
      enabled: true
      dry_run: false
      preset: "base-sepolia-usdc"   # "base-mainnet-usdc" | "base-sepolia-usdc" | "custom"
      pay_to: "YOUR_EVM_WALLET_ADDRESS_REQUIRED" # validate refuses to start until this is replaced!
      max_inflight_per_payer: 1
      max_buffered_response_bytes: 4194304
      voucher_ttl_hours: 168        # 7 days before moving to refund_due
      facilitator:
        driver: "x402_testnet"      # "x402_testnet" | "cdp" | "http_facilitator"
        url: "https://x402.org/facilitator"
      rules:
        - id: "market_report"
          match_path: "/api/v1/market-report"
          methods: ["GET"]
          amount_atomic: "50000"
          settlement_mode: "verify_then_settle"
        - id: "heavy_simulation"
          match_mcp_tool: "run_simulation"
          amount_atomic: "250000"
          settlement_mode: "settle_first"

    telemetry:
      retention_days: 30
      webhook_otlp_url: ""
```

---

## 7. Dependencies, project structure and the mandatory Phase 0

### 7.1. Vetted dependency stack

```text
github.com/caddyserver/caddy/v2                  # proxy, TLS, HTTP/3, php_fastcgi, logging
github.com/modelcontextprotocol/go-sdk/mcp       # official MCP Streamable HTTP SDK
github.com/coinbase/x402/go                      # official x402 types, MCP transport and facilitator
github.com/ethereum/go-ethereum                  # EIP-712 / ABI cryptography for offline checks and tests
modernc.org/sqlite                               # pure-Go SQLite with FTS5, no CGO
codeberg.org/readeck/go-readability/v2           # actively maintained Readability fork
github.com/JohannesKaufmann/html-to-markdown/v2  # deterministic DOM to CommonMark conversion
github.com/pkoukk/tiktoken-go                    # BPE tokenizer
github.com/pkoukk/tiktoken-go-loader             # embedded offline vocabulary, no network access
github.com/pb33f/libopenapi                      # OpenAPI 3.0 / 3.1 parsing
github.com/santhosh-tekuri/jsonschema/v6         # response validation against spec schemas
github.com/charmbracelet/bubbletea               # terminal monitor agentgate top
github.com/charmbracelet/lipgloss                # styling for audit reports and the TUI
```

### 7.2. Phase 0 (strictly before any business logic!)

The implementer is **strictly forbidden** from reconstructing protocol JSON schemas and
field names from memory. The first step creates the script `scripts/fetch_specs.sh`
and the lock file `testdata/specs/MANIFEST.lock.json` (with the exact source URL,
commit/tag, date and `sha256` of every file), which downloads the complete primary
sources into `testdata/specs/upstream/`:

1. The `x402` v2 specification (`specs/x402-specification-v2.md`) and the MCP
   transport specification (`specs/transports-v2/mcp.md`) from the official
   `coinbase/x402` repository.
2. The `ACP` specification and OpenAPI/JSON schemas, revision `2026-04-17` (including
   the product feed schema, the MCP binding, and the Stripe
   `shared_payment_granted_token` documentation with the exact API version header and
   `capture_method` behavior).
3. The `UCP` specification and JSON schemas, revision `2026-08-25` (including the
   `/.well-known/ucp` structure, `ES256` key placement and the `3DS2` escalation flow).
4. The IETF `Web Bot Auth` drafts and the RFC 9421 test vectors.

After the download, the implementer writes a short engineering report
`testdata/specs/SPEC_LOCK_NOTES.md` in the repository, cross-checking every emitter
against the downloaded primary sources. If a primary source differs in a field name or
error code, the frozen file in `testdata/specs/upstream/` always takes precedence.

### 7.3. Implementation phase sequence

* **Phase 0:** download the primary specification sources, pin
  `MANIFEST.lock.json` and `SPEC_LOCK_NOTES.md`.
* **Phase 1:** custom Caddy v2 build (`cmd/agentgate`), `agentgate.yaml` adapter
  (including `php_fastcgi`), `sidecar` config generator (`Nginx`, `Apache`,
  `LiteSpeed`) with `508` loop protection, isolated SQLite databases with `FTS5`
  triggers, `PRAGMA secure_delete = ON`, `netguard` (SSRF) and the content module
  (`llms*.txt`, safe `*.md`, offline `o200k_base`).
* **Phase 2:** access matrix and `botauth`, the `pay402` module (built-in `USDC`
  Mainnet/Sepolia registry, `max_inflight_per_payer` serialization, response buffering
  until `/settle`, `settle_first` with `Idempotency-Key`, long-lived vouchers and
  `refund_ledger`) and the `MCP` server on the official SDK.
* **Phase 3:** commerce core (`ACP` + `UCP` + `merchant` profile + session quotas), the
  `Order-First` saga for Stripe SPT and WooCommerce (`Store API v1` + `REST v3` with
  `ch_...`), the `orders` table + `webhook_outbox`, and the `stale_lease_reaper` and
  `pii_scrubber` workers.
* **Phase 4:** CLI (`audit` with 4 site profiles and no manipulative penalties, `init`,
  `validate`, `sync`, `refunds`, `top`), `examples/` test beds, and the
  `.goreleaser.yaml` build pipeline (publishing to an own Homebrew tap:
  `brew install <org>/tap/agentgate`).

---

## 8. SLO verification method and honest acceptance criteria

### 8.1. Load-testing method (`make bench`) and realistic budgets

Reference measurement environment: `Linux x86_64, 2 vCPU, 4 GiB RAM`; load is generated
locally with `vegeta` (`1000 RPS`, `100` persistent connections, `60 s` duration)
against a local mock upstream:

* **HTML proxying overhead (`front_proxy`):** added `p99` latency of at most `1.5 ms`
  relative to stock Caddy v2 without the plugin.
* **Serving cached Markdown (`*.md`):** `p99` of at most `3.0 ms`.
* **Memory usage:** at most `120 MiB` RSS at idle for 1 active site (with the offline
  BPE vocabulary loaded, an index of 10,000 pages and 50,000 products) and at most
  `+15 MiB` RSS per additional active site, thanks to lazy SQLite opening and shared
  connection pools.
* **Artifact size (`CGO_ENABLED=0`, flags `-trimpath -ldflags="-s -w"`):** uncompressed
  static `linux/amd64` binary at most `95 MiB`; compressed distroless OCI image layer
  (`gzip`/`zstd`) at most `40 MiB` (uncompressed image at most `100 MiB`).

### 8.2. Two-tier acceptance (`Offline CI` vs `Live Release Gate`)

Marking skipped network checks as "passed" without an explicit separation of tiers is
forbidden:

1. **`make test` and `make conformance-offline` (mandatory on every commit, 100% without
   network access or external secrets):**
   * Run in an isolated environment without external internet access (which also
     verifies that the tokenizer and validators make no hidden network calls).
   * Check every `ACP`, `UCP` and `x402` response against the frozen JSON schemas from
     `testdata/specs/upstream/`.
   * Check that `FTS5` search survives a forced `VACUUM;` on a populated database.
   * Check that `curl -A TelegramBot` and a verified search bot receive `402` on a paid
     API route.
   * Check that 20 concurrent requests from one wallet with a balance for exactly 1
     call serve exactly 1 request, and that when `/settle` fails, the buffered upstream
     `200 OK` is **not released** to the client.
   * Check the `508 Loop Detected` loop breaker and the transparent pass-through of a
     genuine upstream `CHANGELOG.md`.
   * Check PII scrubbing in every database table and the absence of the test shipping
     address bytes in the `.db` and `-wal` files after a `pii_scrubber` run.
2. **`make conformance-live` (mandatory release gate before a tag is published):**
   * Requires the developer/CI to pass environment variables explicitly:
     `STRIPE_RESTRICTED_TEST_KEY` (`rk_test_...`), `BASE_SEPOLIA_RPC_URL` and
     `X402_TEST_BUYER_KEY` (funded with Base Sepolia test `USDC`). If the variables are
     not set, such tests call `t.Skip(...)` under a regular `go test`, while an explicit
     `make conformance-live` run exits with a **non-zero error code (`exit 2`)**,
     blocking the release.
   * Runs a real `x402` payment on `Base Sepolia` (`eip155:84532`, checking the
     `"USDC"` domain).
   * On the `examples/02-woocommerce-full` test bed, places a test order through
     `WooCommerce + Stripe Test`, checks that `Store API` and `REST v3` totals match,
     confirms that `ch_...` is written to the `transaction_id` field, and **performs a
     real refund via the WooCommerce API/admin**
     (`POST /wp-json/wc/v3/orders/{id}/refunds` with `api_refund: true`), confirming
     the test refund status in Stripe without the `Transaction ID is missing` error.
