# Phase checklist and acceptance gates

Every requirement of [`SPEC.md`](SPEC.md) is listed here exactly once, assigned to the
phase that must deliver it. A phase is **closed** only when every item of that phase is
checked and the gate procedure below has been run.

## Gate procedure (run at the end of every phase)

1. Re-read the SPEC sections referenced by the phase, line by line.
2. For every item of the phase, fill in **Evidence**: the file/package that implements
   it and the test that proves it (`pkg/foo/bar_test.go:TestX`). An item without a test
   is not done, unless it is marked `doc` (documentation-only) or `live` (covered only by
   `make conformance-live`).
3. Run `make test` and `make conformance-offline` with the network disabled
   (from Phase 1 on). Record the commit hash in the phase log at the bottom.
4. Run the axiom checks (A1–A5) — they apply to every phase.
5. Anything deliberately deferred is written in the **Deviations** table with a reason
   and the phase that picks it up. Silent omissions are not allowed.
6. Re-check items of earlier phases that the current phase touched (regressions).

Legend: `[ ]` not started · `[~]` in progress · `[x]` done with evidence · `[-]` deviation (see table).

## Cross-cutting axioms (checked at every gate) — SPEC §2

| ID | Requirement | Evidence |
| --- | --- | --- |
| [x] A1 | No hand-written HTTP/TLS server, reverse proxy or FastCGI; everything goes through Caddy v2 (`caddycmd`) | `cmd/agentgate` is `caddycmd.Main`; serving, TLS, `reverse_proxy` and `php_fastcgi` come from the Caddyfile built by `internal/adapter` · `axioms/axioms_test.go` TestA1NoHandWrittenServers (no `ListenAndServe`/`net.Listen`/`httputil`/`fcgi` in shipped code) |
| [x] A2 | Zero LLM calls anywhere in the gateway; all processing deterministic | No LLM SDKs or API hosts · `axioms/axioms_test.go` TestA2NoLLMClients |
| [x] A3 | Non-custodial: no merchant private keys, no raw card data stored anywhere | Config has no key/card fields; payments via facilitator (`pay_to` only) and Stripe SPT with `rk_*` keys · `axioms/axioms_test.go` TestA3NonCustodialConfig; `config/config_test.go` TestStripeSecretKeyRefused |
| [x] A4 | `CGO_ENABLED=0`; no network access at startup; all reference data via `go:embed` | `Makefile` `CGO_ENABLED := 0`; vocabulary and token registry embedded (`tokenizer`, `evm`); tests run in a network namespace without network (`scripts/offline.sh`) · `axioms/axioms_test.go` TestA4NoCgoAndEmbeddedData; `make test` / `make conformance-offline` offline |
| [x] A5 | `PRAGMA secure_delete = ON` on every SQLite connection; PII never logged | `store.Open` is the only SQLite opener and sets `secure_delete` per connection; log filters and PII scrubber · `store/store_test.go`; `axioms/axioms_test.go` TestA5SingleSQLiteOpener; `e2e/logmask_test.go` TestAccessLogMasksSecretsAndBuyerData; `e2e/commerce_test.go` TestPIIScrubRemovesAddressBytes |
| [x] A6 | All code, comments, docs and commit messages in English | `axioms/axioms_test.go` TestA6English (no non-Latin text outside test corpora and frozen upstream sources) |
| [x] A7 | Protocol field names / schemas / error codes taken only from `testdata/specs/upstream/` (never from memory) | `testdata/specs/MANIFEST.lock.json`, `SPEC_LOCK_NOTES.md`; responses validated against the frozen JSON Schemas in e2e (`validateProto`, `validate`) · `axioms/axioms_test.go` TestA7FrozenSourcesPinned; `make specs-verify` |

## Phase 0 — Frozen primary sources (SPEC §7.2)

| ID | Requirement | Evidence |
| --- | --- | --- |
| [x] P0.1 | `scripts/fetch_specs.sh` downloads all sources into `testdata/specs/upstream/` | `scripts/fetch_specs.sh`, `scripts/specs.sources` (246 files) |
| [x] P0.2 | `testdata/specs/MANIFEST.lock.json`: exact source URL, commit/tag, date, `sha256` per file | `testdata/specs/MANIFEST.lock.json` |
| [x] P0.3 | Script verifies `sha256` against the manifest (re-run is reproducible) | `scripts/fetch_specs.sh --verify` / `make specs-verify` |
| [x] P0.4 | x402 v2: `specs/x402-specification-v2.md` from `coinbase/x402` | `upstream/x402/specs/x402-specification-v2.md` |
| [x] P0.5 | x402 MCP transport: `specs/transports-v2/mcp.md`; payment-required signal format fixed from the reference package | `upstream/x402/specs/transports-v2/mcp.md`; signal in `SPEC_LOCK_NOTES.md` X6 |
| [x] P0.6 | x402 v1 spec (needed for v1 compatibility, SPEC header) | `upstream/x402/specs/x402-specification-v1.md`, `transports-v1/*` |
| [x] P0.7 | ACP `2026-04-17`: spec + OpenAPI/JSON schemas, product feed schema, MCP binding | `upstream/acp/spec/2026-04-17/**`, `docs/mcp-binding.md` |
| [x] P0.8 | Stripe `shared_payment_granted_token` docs: exact API version header and `capture_method` behavior | `upstream/stripe/*.md` |
| [x] P0.9 | UCP `2026-08-25`: spec + JSON schemas, `/.well-known/ucp`, `ES256` key placement, `3DS2` escalation | `upstream/ucp/source/**`, `docs/specification/**` (tag v2026-08-25) |
| [x] P0.10 | IETF Web Bot Auth drafts (`draft-meunier-web-bot-auth-architecture` + related) | `upstream/webbotauth/*.txt` (-05 and successors) |
| [x] P0.11 | RFC 9421 text and its test vectors | `upstream/rfc/rfc9421.txt` (Appendix B vectors, line ranges in `digests/webbotauth-rfc9421.md` §3) |
| [x] P0.12 | `testdata/specs/SPEC_LOCK_NOTES.md`: every emitter cross-checked against sources; every difference vs SPEC.md recorded (upstream wins) | `testdata/specs/SPEC_LOCK_NOTES.md`, `testdata/specs/digests/*.md` |
| [x] P0.13 | Confirm Stripe API version for `stripe.api_version_header` (SPEC §6 placeholder `2026-03-31.basil`) | S1: `2026-09-30.preview` |
| [x] P0.14 | Confirm USDC preset parameters (address, EIP-712 name/version, decimals) against primary sources | X-table rows 1-2 in `digests/x402.md` §10: MATCH |

## Phase 1 — Core, adapter, storage, content (SPEC §7.3)

| ID | Requirement | SPEC | Evidence |
| --- | --- | --- | --- |
| [x] P1.1 | `cmd/agentgate` builds a custom Caddy v2 with built-in modules, `CGO_ENABLED=0` | §2.1, §7.3 | `cmd/agentgate/main.go`; `make build` (CGO_ENABLED=0, `-trimpath -s -w`) |
| [x] P1.2 | `agentgate.yaml` config adapter producing Caddy JSON; full schema of §6 parsed | §6 | `internal/config/*`, `internal/adapter/adapter.go`; `config_test.go:TestReferenceConfigParses` (verbatim §6 YAML) |
| [x] P1.3 | `upstream` (HTTP) and `upstream_fastcgi` + `document_root` (`php_fastcgi`) | §3.1, §6 | `adapter.writeOrigin`; `adapter_test.go:TestFrontProxyFastCGI` |
| [x] P1.4 | Multi-domain: many `sites` in one process, isolated per `site_id` | §1.1, §4 | `gateway/app.go` (site map), `store.Manager` (file per site); `adapter_test.go:TestMultipleSitesOneProcess`, duplicate-domain check in `config/validate.go` |
| [x] P1.5 | `mode: front_proxy` and `mode: sidecar` (`sidecar_listen`) | §3.1 | `adapter.Caddyfile`; `adapter_test.go:TestSidecarBindsLoopbackWithoutTLS`, `config_test.go:TestFastCGIOnlyInFrontProxy` |
| [x] P1.6 | `trusted_proxies` honored for real client IP | §5.1, §6 | Caddyfile `trusted_proxies static` + `client_ip_headers`; `gateway.clientIP` uses Caddy `client_ip`; `adapter_test.go:TestFrontProxyFastCGI` |
| [x] P1.7 | Sidecar generator: `agentgate init --mode sidecar --server nginx` → `nginx-agentgate.conf` with `listen 127.0.0.1:8089`, no divert to `:8787`, `map $http_accept`, `CDN-Cache-Control: no-store` | §3.2.1 | `internal/sidecar`; `sidecar_test.go:TestNginxDedicatedListenerNeverForwards`, `TestNginxSyntax` (real `nginx -t`) |
| [x] P1.8 | Apache 2.4+ → `apache-agentgate.conf` (`mod_rewrite` + `mod_proxy_http`) with `RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !=<random_local_token>` | §3.2.1 | `sidecar_test.go:TestRewriteRulesAlwaysCheckBypassToken`, `TestRegexAlternationMatchesAgentPaths` |
| [x] P1.9 | LiteSpeed/OpenLiteSpeed → `litespeed-agentgate.conf`, same bypass condition | §3.2.1 | same tests (litespeed variant); External App instructions in the snippet |
| [x] P1.10 | Outgoing upstream requests carry `Via: 1.1 agentgate` + incremented `X-AgentGate-Hop` (+ bypass token in sidecar) | §3.2.2 | `upstream.Tag`; `e2e/content_test.go:TestContentLayer/origin_requests_are_tagged`, `TestApacheStyleBypassToken` |
| [x] P1.11 | Incoming `X-AgentGate-Hop >= 2` → `508 Loop Detected` + remediation log line | §3.2.2, §8.2 | `gateway/handler.go` loop breaker; `e2e:TestLoopDetected`, `TestRealProxyLoopIsBroken` |
| [x] P1.12 | Sidecar: `*.md` cache miss (`404`) falls back to the main server | §3.1 | non-indexed `.md` passes to the origin (`handler.serveContent`); `e2e:TestContentLayer/genuine_upstream_md_passes_through` (sidecar mode) |
| [x] P1.13 | SQLite per `site_id`, schema exactly as §4 (all 11 groups of tables, indexes, triggers) | §4 | `store/schema_v1.sql` (copied from §4, D1); `store_test.go` |
| [x] P1.14 | PRAGMAs: WAL, `synchronous=NORMAL`, `foreign_keys=ON`, `busy_timeout=5000`, `secure_delete=ON` on every connection | §2.5, §4 | `store.DSN` `_pragma` on every connection; `store_test.go:TestPragmasOnEveryConnection` |
| [x] P1.15 | FTS5 external-content tables use `id INTEGER PRIMARY KEY`; search survives `VACUUM` (test) | §4, §8.2 | `store_test.go:TestFTSSurvivesVacuum`, `TestOffersFTSAndVacuum` |
| [x] P1.16 | Lazy SQLite opening per site, shared pools (memory budget) | §8.1 | `store.Manager.Get` opens a site DB on first use; shared process-wide across reloads (`gateway.storeManager`). Memory budget measured in P4.10 |
| [x] P1.17 | `netguard`: SSRF-safe `net.Dialer` blocking private IP ranges for all client-influenced outbound requests | §5.1.5, §7.3 | `internal/netguard`; `netguard_test.go` (private ranges, loopback dial blocked, https only) |
| [x] P1.18 | Content sync from `sitemap_url` every `docs_sync_interval`, honoring `exclude_paths` | §6 | `content/sync.go`; `e2e:TestContentLayer` (sitemap index, foreign hosts and `exclude_paths` skipped) |
| [x] P1.19 | HTML → Markdown via go-readability + html-to-markdown, deterministic | §2.2, §7.1 | `content/convert.go`; `content_test.go:TestConvertArticle` (determinism) |
| [x] P1.20 | CSR/SPA detector → `render_status = 'csr_empty_shell'`, excluded from output; `parse_error` handled | §5.2 | `content.looksLikeCSRShell`; `content_test.go:TestCSRShellDetection`, `e2e:TestContentLayer/csr_shell_excluded` |
| [x] P1.21 | `/llms.txt`, `/llms-full.txt` (capped at `max_full_bytes`, 2 MiB), `/llms-{section}.txt` | §1, §5.2 | `content/llms.go`; `e2e:TestContentLayer/llms.txt`, `/llms-full_and_sections`, `llms_test.go:TestLLMSFullIsCapped` |
| [x] P1.22 | `GET /x.md` served from SQLite only if `/x` exists with `render_status='ok'` and `is_native_md=0`; otherwise pass-through (test with upstream `CHANGELOG.md`) | §5.2, §8.2 | `content.ResolveMirror`; `e2e:TestContentLayer/md_mirror`, `/genuine_upstream_md_passes_through` |
| [x] P1.23 | `*.md` mirrors and `?_format=md` carry `X-Robots-Tag: noindex, nofollow` | §5.2 | `content.WriteMarkdown` (VariantMirror); `e2e:TestContentLayer/md_mirror`, `/format_query` |
| [x] P1.24 | `Accept: text/markdown` on regular URLs → `Cache-Control: private, no-store`, `CDN-Cache-Control: no-store`, `Vary: Accept` | §5.2 | `content.WriteMarkdown` (VariantNegotiated); `e2e:TestContentLayer/accept_negotiation_is_never_cacheable` |
| [x] P1.25 | `Link` header advertising the Markdown alternative (front_proxy) | §3.1 | `handler.serveContent`; `e2e:TestLinkHeaderAndTelemetry` |
| [x] P1.26 | Offline `o200k_base` tokenizer (embedded); `X-Estimated-Tokens: <n>; tokenizer="o200k_base"`; docs state it is approximate for non-OpenAI models | §5.2 | `internal/tokenizer` (embedded vocabulary); `tokenizer_test.go`; approximation note in README |
| [x] P1.27 | Offline test: tokenizer and validators make no network calls | §2.4, §8.2 | `scripts/offline.sh` (netns with loopback only, GOPROXY=off); `make conformance-offline` |
| [x] P1.28 | `html_pass` bot telemetry into `agent_events` (front_proxy only), `retention_days` | §3.1, §4.11, §6 | `internal/telemetry`, `handler.record`; `e2e:TestLinkHeaderAndTelemetry` |
| [x] P1.29 | `make test`, `make conformance-offline` skeleton running without network | §8.2 | `Makefile` targets `test`, `conformance-offline` |

## Phase 2 — Access matrix, botauth, x402, MCP (SPEC §7.3)

| ID | Requirement | SPEC | Evidence |
| --- | --- | --- | --- |
| [x] P2.1 | Step 1: strip all incoming `X-AgentGate-*` headers | §5.1.1 | `gateway/handler.go` (step 1 loop before identification) · `e2e/content_test.go` TestContentLayer (forged `X-AgentGate-Paid/Payer` never reach origin) |
| [x] P2.2 | Step 2: explicit `x402.rules` apply to every client; no allowlist bypass (test: `curl -A TelegramBot` and verified search bot get `402`) | §5.1.2, §8.2 | `pay402/layer.go` runs at `gateway.PriorityX402` before allowlists · `e2e/x402_test.go` TestX402PaymentRequiredForEveryClient (browser, TelegramBot, FCrDNS-verified Googlebot, curl → 402) |
| [x] P2.3 | Step 3: commerce auth hook point (`/acp/*`, mutating `/ucp/*`) | §5.1.3 | `gateway.PriorityCommerce` slot between x402 and MCP in the layer pipeline (`handler.go`, layers sorted by priority); the commerce layer itself is Phase 3 · `e2e/mcp_test.go` TestX402RuleRunsBeforeMCPLayer (ordering) |
| [x] P2.4 | Step 4: search-bot allowlist via FCrDNS with real client IP, only `GET`/`HEAD` of free HTML, robots, sitemaps, favicon, RSS | §5.1.4 | `access/identify.go` (FCrDNS, real IP via `trusted_proxies`), `access.IsPublicWebResource` · `access/access_test.go` TestFCrDNS, TestClassify, TestPublicWebResource |
| [x] P2.5 | Link-preview bot allowlist with per-subnet token bucket | §5.1.4 | `access/limiter.go` SubnetLimiter (/24, /48) used in `handler.go` serveContent · TestSubnetLimiter, `e2e/access_test.go` TestPreviewBotSubnetBucket |
| [x] P2.6 | Web Bot Auth (`draft-meunier-*` + RFC 9421), `Signature-Agent` only from `trusted_key_directories` / built-in keys; RFC 9421 test vectors pass | §5.1.5 | `httpsig/` (RFC 9421 + RFC 8941 + JWK thumbprints), `botauth/` (directories only from `trusted_key_directories`, netguard, built-in keys, test keys rejected) · TestRFC9421Vectors, TestWebBotAuthVectors, `botauth_test.go` (TestUntrustedDirectoryIsNeverFetched, TestDirectoryMediaTypeAndSSRF, TestBuiltinKeyAndP02Vector) |
| [x] P2.7 | Embedded token registry: `base-mainnet-usdc`, `base-sepolia-usdc`, `custom` | §5.3 | `evm/registry.go` (embedded presets, CAIP-2 + v1 names) · `evm/evm_test.go` |
| [x] P2.8 | x402 v2 + v1 compatibility on HTTP routes (`match_path`, `methods`) and MCP tools (`match_mcp_tool`) | §1, §5.3 | `pay402/wire.go` (v2 headers, v1 body + `X-PAYMENT`), `Engine.MatchHTTP/MatchTool` · TestX402NativeClientV2AndV1 (official client, both versions), `e2e/mcp_test.go` TestMCPPaidToolNativeClient |
| [x] P2.9 | Facilitator drivers via official `coinbase/x402/go`: `x402_testnet` (testnets only), `cdp`, `http_facilitator`; no own relayer | §5.3 | `pay402/engine.go` NewFacilitator (official `x402-foundation/x402/go/v2` HTTP facilitator client, SPEC_LOCK_NOTES X1/X10), `config/validate.go` drivers · TestTestnetFacilitatorOnMainnet |
| [x] P2.10 | `verify_then_settle` only for idempotent bufferable `GET`/`HEAD` (config validation) | §5.3 | `config/validate.go` · TestVerifyThenSettleOnlyForGET |
| [x] P2.11 | Per-payer semaphore `(network, asset, payer)`, `max_inflight_per_payer: 1`, 10 s wait queue | §5.3.1 | `pay402/engine.go` payerLocks (key network/asset/payer, `QueueWait` 10s) · TestPayerLocksSerializeAndTimeout, TestX402ConcurrentDrainExactlyOneServed |
| [x] P2.12 | `validBefore` window check (`upstream_timeout + 30s + 5s`) → `402` | §5.3.2 | `Engine.Begin` window check (`ClockSkew`, `SettleGrace`) · TestX402ReplayAndLifetimeAndMalformed |
| [x] P2.13 | Free-`aborted` limit: 10 upstream 4xx/5xx per 5 min per payer or IP subnet → `429` | §5.3.3 | `Engine.Begin` abort limit per payer and per subnet (`AbortLimit`, `AbortWindow`) · TestX402AbortLimit |
| [x] P2.14 | Buffer `2xx` up to `max_buffered_response_bytes` (4 MiB); release only after successful `/settle`; on failure → `failed_settle` + `402` | §5.3.4 | `pay402/layer.go` verifyThenSettle + bufferWriter · TestX402FailedSettleNeverLeaks, TestX402SettlementPendingThenReconciled |
| [x] P2.15 | Oversized / `text/event-stream` responses require `settle_first` | §5.3.4 | `verifyThenSettle` → 502 `response_not_bufferable` without settling; config validation for SSE routes · TestX402NotBufferableIsNeverSettled |
| [x] P2.16 | Test: 20 concurrent requests, balance for 1 → exactly 1 served; failed `/settle` never leaks buffered `200` | §8.2 | TestX402ConcurrentDrainExactlyOneServed (20 concurrent, balance for 1), TestX402FailedSettleNeverLeaks |
| [x] P2.17 | `settle_first`: verify+settle first; upstream gets `Idempotency-Key: agw_rcpt_{receipt_id}`, `X-AgentGate-Paid`, `X-AgentGate-Payer` | §5.3 | `pay402/layer.go` forwardPaid, `mcpserver/server.go` paid() · TestX402SettleFirstVoucherAndRefund, TestMCPPaidToolNativeClient |
| [x] P2.18 | Upstream 5xx/timeout → `retry_vouchers` (TTL `voucher_ttl_hours`, 168h), signed `AgentGate-Retry-Voucher` header / `result._meta["x402/retry-voucher"]`; redemption reuses the same `Idempotency-Key` | §5.3 | `Engine.IssueVoucher/LookupVoucher/MarkRedeemed` (HMAC `agv1.*`, route + body binding), MCP `_meta["x402/retry-voucher"]`, `collectors.go` ExpireVouchers · TestX402SettleFirstVoucherAndRefund, TestX402VoucherExpiryMovesToRefundLedger, TestMCPPaidToolNativeClient/upstream_failure |
| [x] P2.19 | `POST /_agentgate/x402/request-refund` → `refund_ledger` (`client_requested_refund`) | §5.3 | `pay402.RefundPath` serveRefund · TestX402SettleFirstVoucherAndRefund (ledger row `client_requested_refund`, no double refund) |
| [x] P2.20 | `payment_receipts` state machine incl. unique `(network, asset, payer, nonce)` replay protection | §4.8 | `store/schema_v1.sql` UNIQUE(network, asset, payer, nonce), `Engine.insertReceipt` state machine (+ D4) · TestX402ReplayAndLifetimeAndMalformed, TestMCPPaidToolNativeClient/replayed_payment |
| [x] P2.21 | Metric `agentgate_x402_refunds_due_total` on `metrics_listen` | §5.3, §6 | `gateway/metrics.go` on Caddy registry, `adapter.go` metrics server (route order fixed) · TestX402SettleFirstVoucherAndRefund scrapes `metrics_listen` |
| [x] P2.22 | `x402` for physical goods disabled by default | §2.3 | `config.Commerce.AllowX402ForPhysical` defaults to false; enforced in `commerce/core.go` Complete and `mcp.go` X402Quote (D8) · `e2e/commerce_test.go` TestMCPCheckoutDigitalWithX402/physical_goods_are_never_paid_with_x402 |
| [x] P2.23 | MCP server on official Go SDK, Streamable HTTP at `mcp.path` | §5.4 | `mcpserver/server.go` (`modelcontextprotocol/go-sdk` v1.9.0, StreamableHTTPHandler, stateless JSON) · `e2e/mcp_test.go` (official SDK client) |
| [x] P2.24 | MCP search tools over docs (`resources_fts`) and catalog (`offers_fts`) | §1 | `search_docs`/`get_doc` over `resources_fts`, `search_catalog` over `offers_fts` (registered when commerce is enabled) · TestMCPToolsAndPolicy/search_docs_and_get_doc, TestFTSQueryIsSafe; catalog search with real offers: `e2e/commerce_test.go` TestMCPCheckoutDigitalWithX402 |
| [x] P2.25 | OpenAPI 3.0/3.1 import (libopenapi) into `operations`; only `GET` by default; `allow_write_ops` / `allow_destructive_ops` allowlists | §5.4 | `mcpserver/openapi.go` ParseOpenAPI + Policy + Save · TestParseOpenAPI30, TestMCPToolsAndPolicy (3.1 fixture, `operations` table, allowlist) |
| [x] P2.26 | `auth_mode`: x402 → `static_key` (`static_auth_header`/`static_auth_env`, `X-AgentGate-Payer`); free + `security` → `passthrough_bearer`; else `none` | §5.4 | `Policy.Apply`, `prepareOperation` header injection · TestMCPToolsAndPolicy (none / passthrough_bearer), TestMCPPaidToolNativeClient (static_key + `X-AgentGate-Payer`) |
| [x] P2.27 | Validator warning for `static_key` on `/me`, `/user`, `/account`-like paths | §5.4 | `mcpserver.validateOpenAPI` registered in `config.Validators` · TestStaticKeySensitivePathWarning |
| [x] P2.28 | x402 inside MCP per `transports-v2/mcp.md` (`params._meta["x402/payment"]`, `result._meta["x402/payment-response"]`), passes native-client check | §5.4 | `mcpserver/server.go` paid() (payment-required tool result, `_meta` keys) · TestMCPPaidToolNativeClient with the official `x402/go/v2/mcp` client |
| [x] P2.29 | All x402 responses validated against frozen schemas in `conformance-offline` | §8.2 | `testdata/specs/schemas/x402.schema.json` (derived from frozen sources) · `validate()` in e2e: PaymentRequiredV2, PaymentRequirementsResponseV1, SettleResponseV2, SettlementResponseV1, MCPPaymentRequiredResult |

## Phase 3 — Commerce core, saga, workers (SPEC §7.3)

| ID | Requirement | SPEC | Evidence |
| --- | --- | --- | --- |
| [x] P3.1 | Merchant profile mandatory (all 8 fields) — config validation; included in ACP feed and checkout responses | §5.5 | `config/validate.go` merchant checks; `commerce/acp.go` checkout `links[]` + `Order.support`, `feed.go` `seller`, `ucp.go` `links[]` (SPEC_LOCK_NOTES A10, U5) · `config/config_test.go` TestMerchantProfileRequired, `e2e/commerce_test.go` TestACPFeedExport (seller), checkout responses validated against frozen schemas |
| [x] P3.2 | Catalog drivers: `json_ld`, `woocommerce`, `webhook`, `digital`; sync every `catalog_sync_interval` | §6 | `commerce/driver_{jsonld,woo,webhook,digital}.go`, `layer.go` Start (`gateway.Every(catalog_sync_interval)`, first run after 3 s) · `e2e/drivers_test.go` TestJSONLDDriverHandoff, TestDigitalDriverReservations, `e2e/merchant_test.go` TestGenericWebhookDriver, `e2e/commerce_test.go` (WooCommerce, variable products) |
| [x] P3.3 | `offer_id` derivation rules (WooCommerce `wc_{pid}_{vid}`; JSON-LD gtin → sku → @id → URL hash) | §4.2 | `driver_woo.go` (`wc_{pid}_{vid}` in product mapping), `driver_jsonld.go` productOffers · `commerce/jsonld_test.go` TestExtractJSONLDOfferIDs, `e2e/commerce_test.go` (`wc_101_0`, `wc_200_201`) |
| [x] P3.4 | ACP signed product feed export at `feed_export_path` (ndjson.gz) protected by `feed_read_token_env` | §1, §6 | `commerce/feed.go` ServeFeed (gzip JSON Lines of ACP `Product`, Bearer token, `Content-Digest`, `ETag`/304; unsigned → D5) · `e2e/commerce_test.go` TestACPFeedExport (each line validated against frozen `schema.feed.json#/$defs/Product`) |
| [x] P3.5 | ACP 5 checkout session endpoints + order lifecycle per frozen `2026-04-17` schema | §1, §5.5 | `commerce/acp.go` ServeACP, `outbox.go` order webhooks · `e2e/commerce_test.go` TestACPCheckoutWooStripe (create/update/get/complete/cancel, `order_create`/`order_update`, refunds), TestACPAuthVersionAndIdempotency |
| [x] P3.6 | `/acp/*` auth: Bearer from `allowed_keys_env` and/or ACP request signature; anonymous → `401` | §5.5 | `acp.go` acpKeyHash (Bearer mandatory; signatures not verifiable, SPEC_LOCK_NOTES A2), `API-Version` checks · TestACPAuthVersionAndIdempotency (anonymous/wrong key 401, `missing_api_version`) |
| [x] P3.7 | UCP: `/.well-known/ucp`, `/.well-known/jwks.json` (`ES256`, `ucp_signing_key_file`), checkout per frozen `2026-08-25` schema | §1, §5.5 | `commerce/ucp.go` ServeUCPProfile/ServeUCP, `ucpsig.go` LoadOrCreateSigner (P-256, 0600) · `e2e/commerce_test.go` TestUCPSignedCheckout (profile, JWKS, checkout and order validated against frozen UCP schemas) |
| [x] P3.8 | Mutating `/ucp/*` require RFC 9421 signature from trusted registry (except stateless `json_ld`) | §5.5 | `ucpsig.go` UCPAuth.Verify (SPEC_LOCK_NOTES U2: also reads) · TestUCPSignedCheckout (unsigned 401 `signature_missing`, tampered body 400 `digest_mismatch`, unsigned order read 401), `e2e/drivers_test.go` TestJSONLDDriverHandoff (unsigned allowed) |
| [x] P3.9 | `max_open_sessions_per_actor` (5) via `actor_key_hash`; idle session TTL 15 min | §5.5 | `core.go` Create quota, `ExpireSessions` · `e2e/commerce_test.go` TestSessionQuotaAndIdleExpiry (6th → 429 + Retry-After; expired after 16 min; quota freed) |
| [x] P3.10 | MCP commerce tools aligned with the ACP MCP binding: physical → `continue_url`; digital → x402 in `_meta` allowed | §5.4 | `commerce/mcp.go`, `mcpserver/commerce.go` (SPEC_LOCK_NOTES A9, C3, C4, C7) · `e2e/commerce_test.go` TestMCPCheckoutDigitalWithX402 (official x402 MCP client pays a digital order; physical → `requires_escalation` + `continue_url`; x402 refused for physical) |
| [x] P3.11 | `stock_reservations` for `digital` driver and limits | §4.5 | `core.go` reserve/releaseReservations, `driver_digital.go` available · `e2e/drivers_test.go` TestDigitalDriverReservations (second buyer out_of_stock, release on cancel, sold out after purchase) |
| [x] P3.12 | Idempotency keys with lease (`idempotency_keys`) on mutating commerce endpoints | §4.7 | `commerce/idempotency.go` (scope per protocol/actor/endpoint, semantic hash, lease, 5xx never stored; SPEC_LOCK_NOTES A7) · TestACPAuthVersionAndIdempotency (replay with `Idempotent-Replayed`, 422 conflict), TestStaleIdempotencyLeaseIsReaped (409 in flight) |
| [x] P3.13 | Saga step 1 `creating_pending_order`: lookup by `_agentgate_session_id`, else `POST /wc/v3/orders` `pending`, `set_paid:false`; commit id immediately | §5.5.1 | `saga.go` step 1, `driver_woo.go` FindPendingOrder/CreatePendingOrder (SPEC_LOCK_NOTES S3) · `e2e/commerce_test.go` TestSagaLostCreateResponseFindsOrder, TestACPCheckoutWooStripe (meta `_agentgate_session_id`) |
| [x] P3.14 | Saga step 2 `verifying_totals`: compare with Store API cart total; mismatch ≥1 minor unit → cancel order, error before Stripe | §5.5.2 | `saga.go` totalsMismatch · `e2e/commerce_test.go` TestSagaTotalMismatchCancelsBeforePayment (1 minor unit, no Stripe call, order cancelled, `price_change`) |
| [x] P3.15 | Saga step 3 `charging_payment`: versioned Stripe client, `rk_*` only, `Idempotency-Key: agw_pi_{session.id}`, `shared_payment_granted_token` | §5.5.3 | `commerce/stripe.go` (pinned `Stripe-Version`, `rk_` enforced in config, PIKey; SPEC_LOCK_NOTES S1, S5) · TestACPCheckoutWooStripe (headers, token, amount), TestSagaDeclineThenRetry (`agw_pi_{id}_2`) |
| [x] P3.16 | `requires_action` → `escalated` (UCP `requires_escalation` + `continue_url`; ACP per schema), pending order kept | §5.5.3 | `saga.go` chargeStripe (SPEC_LOCK_NOTES A8, U4, S6, D7) · `e2e/commerce_test.go` TestSaga3DSEscalationAndReconciler |
| [x] P3.17 | `requires_capture` → `capturing_payment`; capture failure → cancel hold + cancel order | §5.5.3 | `saga.go` capture path (`commerce.stripe.manual_capture`) · `e2e/commerce_test.go` TestSagaManualCapture, TestSagaCaptureFailureCancelsHold |
| [x] P3.18 | Saga step 4 `marking_order_paid`: `latest_charge` (`expand[]`), `PUT` with `processing`, `transaction_id=ch_…`, `_stripe_intent_id`, `_stripe_charge_captured=yes` | §5.5.4 | `saga.go` markPaid, `driver_woo.go` MarkPaid (SPEC_LOCK_NOTES S7, S8) · TestACPCheckoutWooStripe (Woo order fields) |
| [x] P3.19 | `saga_reconciler` by `lease_expires_at`: Stripe PI + Woo order state; drive to `processing`; deleted order → `POST /v1/refunds` or `failed_fulfillments` | §5.5.5 | `saga.go` Reconcile/refundDeleted (registered in `stale_lease_reaper`; SPEC_LOCK_NOTES S2, S4) · TestSagaCrashRecovery (live lease untouched, then one PI and one order), TestSaga3DSEscalationAndReconciler, TestSagaDeletedOrderIsRefunded, TestSagaLostCreateResponseFindsOrder |
| [x] P3.20 | `POST /_agentgate/webhooks/woocommerce` with `X-WC-Webhook-Signature`; `webhook` driver events | §5.5 | `commerce/webhooks_in.go` ServeWooWebhook/ServeMerchantWebhook (dedupe in `inbound_webhooks`) · TestACPCheckoutWooStripe (bad signature 401, duplicate delivery, refund), `e2e/merchant_test.go` TestGenericWebhookDriver (bad/stale signature, dedupe, tracking) |
| [x] P3.21 | `orders` table + `webhook_outbox` transactional outbox with retries and `dead_letter` | §4.6, §5.5 | `saga.go` finish (order + outbox row in one transaction), `outbox.go` DispatchOutbox (30 s·2^(n−1), cap 6 h, 15 attempts; SPEC_LOCK_NOTES C6) · `e2e/commerce_test.go` TestOutboxRetriesAndDeadLetter, `commerce/outbox_test.go` TestWebhookClientForTarget |
| [x] P3.22 | Worker `stale_lease_reaper` (idempotency leases, `verifying`→`aborted`, `settling` reconcile, wake saga) | §5.6.1 | `gateway/workers.go` reapIdempotencyLeases, `pay402` collectors (Phase 2), `commerce/layer.go` Reconcile · TestStaleIdempotencyLeaseIsReaped, TestX402SettlementPendingThenReconciled, TestSagaCrashRecovery |
| [x] P3.23 | Worker `session_and_voucher_gc` (expire sessions, release reservations, vouchers → `refund_due`) | §5.6.2 | `core.go` ExpireSessions, `pay402` ExpireVouchers · TestSessionQuotaAndIdleExpiry, TestDigitalDriverReservations, TestX402VoucherExpiryMovesToRefundLedger |
| [x] P3.24 | Worker `pii_scrubber` (`[REDACTED]` in sessions/outbox/failed_fulfillments, delete expired idempotency rows, `wal_checkpoint(TRUNCATE)`), `pii_retention_hours` | §2.5, §5.6.3 | `gateway/workers.go` scrubPII · `e2e/commerce_test.go` TestPIIScrubRemovesAddressBytes |
| [x] P3.25 | All workers run every 60 s and immediately at start | §5.6 | `gateway/site.go` (`every(WorkerInterval, 0)`), `workers.go` RunWorkers in SPEC order · `gateway/workers_test.go` TestEveryRunsImmediatelyThenPeriodically |
| [x] P3.26 | Caddy log filter masking auth, payment headers and buyer fields | §5.6.3 | `adapter/adapter.go` SensitiveRequestHeaders/SensitiveResponseHeaders + query `replace` (bodies are never logged) · `e2e/logmask_test.go` TestAccessLogMasksSecretsAndBuyerData (real access log after a full checkout) |
| [x] P3.27 | Test: no test shipping-address bytes in `.db` and `-wal` after scrub, in all tables | §8.2 | `e2e/commerce_test.go` TestPIIScrubRemovesAddressBytes (raw bytes of every `*.db*` file before and after `pii_scrubber`) |
| [x] P3.28 | All ACP/UCP responses validated against frozen schemas in `conformance-offline` | §8.2 | `e2e/commerce_test.go` validateProto (ACP `schema.agentic_checkout.json` CheckoutSession/CheckoutSessionWithOrder/Order/Error/DiscoveryResponse, `schema.feed.json` Product; UCP `source/schemas` loaded by `$id`: profile, checkout, order) used by every commerce e2e test |

## Phase 4 — CLI, examples, release (SPEC §7.3)

| ID | Requirement | SPEC | Evidence |
| --- | --- | --- | --- |
| [x] P4.1 | `agentgate audit` with 4 site profiles, no manipulative penalties; prints the honest boundaries of §1.2 | §1.2, §7.3 | `cli/audit.go` (profiles api/store/docs/wordpress, scores only applicable checks, `robots_ai` info-only, `HonestBoundaries` printed) · `cli/cli_test.go` TestAuditBareDocsSite, TestRobotsBlocked; `e2e/cli_test.go` TestCLIAuditAgainstGateway |
| [x] P4.2 | `agentgate init` (incl. `--mode sidecar --server nginx|apache|litespeed`) | §3.2, §7.3 | `cli/init.go`, `sidecar/sidecar.go` · `cli/cli_test.go` TestInitVariantsValidate (front_proxy docs/api/wordpress+fastcgi, sidecar nginx/apache/litespeed); `sidecar/sidecar_test.go`; `examples/03-docs-sidecar-nginx` generated by `init` |
| [x] P4.3 | `agentgate validate`: rejects placeholder `pay_to`/known example addresses when `dry_run:false`; merchant profile; `rk_*` key shape; `--online` checks `name()/version()/decimals()` over RPC | §5.3, §5.5, §6 | `cli/validate.go`, `config/validate.go`, `evm/` · `config/config_test.go` TestPayToChecks, TestReferenceConfigRejectsPlaceholderPayTo, TestMerchantProfileRequired, TestStripeSecretKeyRefused; `cli/cli_test.go` TestValidateOnline (fake RPC), TestInitVariantsValidate (placeholder `pay_to` with `dry_run:false` refused) |
| [x] P4.4 | `agentgate sync` | §7.3 | `cli/sync.go`, `gateway/admin.go` (`POST /agentgate/sync` on the admin API), `commerce/feedpush.go` · `e2e/cli_test.go` TestCLISyncAndFeedPush; `commerce/feedpush_test.go` |
| [x] P4.5 | `agentgate refunds` (`list`, mark `refunded_manually` with `refund_tx`) | §5.3, §7.3 | `cli/refunds.go` (`list`, `mark ID --tx`) · `e2e/cli_test.go` TestCLIRefundsAndTop; `cli/cli_test.go` TestFormatAtomic |
| [x] P4.6 | `agentgate top` (bubbletea TUI over `agent_events`) | §7.1, §7.3 | `cli/top.go` (bubbletea; `--once` snapshot) · `e2e/cli_test.go` TestCLIRefundsAndTop |
| [x] P4.7 | `examples/` test beds, including `examples/02-woocommerce-full` | §7.3, §8.2 | `examples/01-api-x402`, `02-woocommerce-full` (Compose test bed: WordPress + WooCommerce + Stripe gateway + AgentGate, setup script, webhooks), `03-docs-sidecar-nginx`, `04-digital-store` · `cli/examples_test.go` TestExamplesValidate (every example passes `validate`) |
| [x] P4.8 | `.goreleaser.yaml` + own Homebrew tap (`brew install ronskii2/tap/agentgate`); distroless OCI image | §7.3, §8.1 | `.goreleaser.yaml` (linux/darwin × amd64/arm64, `dockers_v2` multi-arch `ghcr.io/ronskii2/agentgate`, `homebrew_casks` → `ronskii2/homebrew-tap`), `Dockerfile.release` (distroless static, nonroot), `Dockerfile` (source build) · `goreleaser check` valid; `goreleaser build --snapshot --single-target` OK; image built and run (`agentgate version`) |
| [x] P4.9 | `make bench` (vegeta 1000 RPS / 100 conns / 60 s): HTML overhead p99 ≤ 1.5 ms vs stock Caddy; `*.md` p99 ≤ 3.0 ms | §8.1 | `scripts/bench/main.go` (`make bench`: stock Caddy v2.11.9 built from the same module vs AgentGate on one mock upstream, vegeta 1000 RPS / 100 conns / 60 s, Markdown report) · `bench/results/2026-12-04-0349.md`: AgentGate HTML p99 2.665 ms vs stock 3.221 ms (overhead below noise, ≤ 1.5 ms), `*.md` p99 1.635 ms (≤ 3.0 ms), 100 % success |
| [x] P4.10 | Memory: ≤ 120 MiB idle (1 site, 10k pages, 50k offers), ≤ +15 MiB per extra site | §8.1 | Same run: idle RSS 90.0 MiB with 10,000 indexed pages, 50,000 offers and the o200k vocabulary loaded (≤ 120); second active site +4.0 MiB (≤ 15). Fixes: compact BPE counter (`tokenizer`, ~5 MiB instead of ~40 MiB; counts equal to the reference encoder, `tokenizer_test.go` TestCountMatchesReferenceEncoder, TestVocabularyIsCompact), `llms*.txt` built without loading every body (`content/llms.go`), memory returned after bulk syncs (`internal/memory`) |
| [x] P4.11 | Sizes: binary ≤ 95 MiB; image layer ≤ 40 MiB compressed, ≤ 100 MiB uncompressed | §8.1 | Binary 74.0 MiB (`make build`, ≤ 95); distroless image from `Dockerfile.release`: 81.0 MiB uncompressed (≤ 100), 27.9 MiB gzip (≤ 40), measured with `docker image inspect` / `docker save | gzip -9` (built from the pre-tokenizer binary of 79 MiB; the current one is smaller) |
| [x] P4.12 | `make conformance-live`: exits 2 without `STRIPE_RESTRICTED_TEST_KEY`, `BASE_SEPOLIA_RPC_URL`, `X402_TEST_BUYER_KEY`; `go test` skips | §8.2.2 | `Makefile` `conformance-live` (exits 2 when any variable is missing, and when any live test is skipped; D11), `e2e/live_test.go` (`//go:build conformance_live`, `t.Skip` without env) · verified: `make conformance-live` without variables → exit 2; `go vet -tags conformance_live` clean |
| [-] P4.13 | Live: real x402 payment on Base Sepolia (`"USDC"` domain) | §8.2.2 | `e2e/live_test.go` TestLiveX402BaseSepolia: `evm.CheckToken` on the USDC contract, official x402 client pays through the `x402_testnet` facilitator, receipt `status 0x1` on chain, `payment_receipts.state = settled` — **not executed yet** (D12) |
| [-] P4.14 | Live: Woo + Stripe test order, totals match, `ch_…` in `transaction_id`, real refund with `api_refund:true`, no `Transaction ID is missing` | §8.2.2 | `e2e/live_test.go` TestLiveWooCommerceStripe: catalog sync from the test store, ACP checkout, SPT from Stripe's test helper, Woo order `processing` with `ch_…` `transaction_id` and equal total, refund via Woo REST `api_refund:true` without `Transaction ID is missing`, refund `succeeded`/`pending` for the full amount in Stripe (`GET /v1/refunds?charge=`); test bed `examples/02-woocommerce-full` — **not executed yet** (D12) |
| [x] P4.15 | Docs: honest boundaries (§1.2), tokenizer approximation note, operator guides for both modes | §1.2, §5.2 | `README.md` (honest boundaries §1.2, token-estimate note, principles, commands), `docs/operator-front-proxy.md`, `docs/operator-sidecar.md`, `docs/drivers/webhook.md`, `examples/*/README.md`; boundaries also printed by `audit` |

## Deviations

| ID | What | Why | Picked up in |
| --- | --- | --- | --- |
| D1 | `resources_au` trigger guards the FTS5 delete with `old.render_status = 'ok'` | Verbatim SPEC trigger corrupts the index for re-rendered CSR pages (reproduced in a test) | Phase 1 (done) |
| D2 | Extra tables/indexes `kv`, `webhook_targets` and lookup indexes (`schema_ext_v1.sql`) | Sync cursors, platform webhook targets, worker query plans | Phase 1 (done) |
| D3 | Config additions: `global.internal_bypass_token_file`, `global.log_level`, `identity.trusted_keys`, `identity.preview_bot_rate_per_minute`, `content.max_pages/title/description`, `mcp.upstream_timeout`, `commerce.session_idle_ttl/currency/allow_x402_for_physical/webhook/digital/ucp`, `acp.webhook_url/webhook_secret_env`, `stripe.base_url/account_id/manual_capture`, `x402.network/asset/eip712_*/decimals/upstream_timeout/max_timeout_seconds/voucher_secret_file`, `facilitator.auth_header_env/api_key_*` | Needed by SPEC behaviors that the reference config does not spell out | All phases |
| D4 | Receipt state `settlement_pending` | x402 v2 `/settle` can be pending (SPEC_LOCK_NOTES X5) | Phase 2 |
| D5 | ACP feed export is unsigned JSON Lines (gz) + optional push | ACP has no feed signing (A1) | Phase 3 |
| D6 | `selected_fulfillment_id` stores a JSON array | ACP uses `selected_fulfillment_options[]` (A6) | Phase 3 |
| D7 | No agent-side 3DS (`authentication_metadata` / UCP authentication extension); Stripe 3DS via `requires_escalation` + `continue_url` | Stripe SPT performs 3DS through a redirect (A8, U4) | Phase 3 |
| D8 | P2.22 evidence (x402 refused for physical goods unless `commerce.allow_x402_for_physical`) is a Phase 3 commerce test | Physical goods are sold only through the commerce layer | Phase 3 (done) |

| D9 | `acp.webhook_url` / `ucp.webhook_url` may be `http://` on a loopback host; configured receivers bypass `netguard`, platform-supplied ones do not | Local receivers and tests; the operator chose the URL (SPEC_LOCK_NOTES C6) | Phase 3 (done) |
| D10 | UCP checkout/order reads also require signatures; UCP `not_found` is a 200 `error_response` | Stricter than the UCP SHOULD; error model of the frozen source (SPEC_LOCK_NOTES U2, C1) | Phase 3 (done) |
| D11 | `make conformance-live` also requires `WOO_TEST_BASE_URL`, `WOO_TEST_CONSUMER_KEY`, `WOO_TEST_CONSUMER_SECRET`; a skipped live test fails the gate (exit 2) | SPEC §8.2.2 needs a WooCommerce test store for the Woo+Stripe check; the three listed vars cannot reach one | Phase 4 |
| D12 | P4.13 and P4.14 are implemented (`e2e/live_test.go`, test bed `examples/02-woocommerce-full`) but have not been executed: the build environment has no Stripe test key, WooCommerce test store or funded Base Sepolia wallet, and secrets are never requested in plain text | `make conformance-live` must be run by the operator before tagging v1.0; it refuses to pass without the credentials | Release |

## Phase log

| Phase | Closed on | Commit | Notes |
| --- | --- | --- | --- |
| 0 | 2026-12-04 | 7d1ec3d | All P0 items done; differences recorded in `SPEC_LOCK_NOTES.md` |
| 1 | 2026-12-04 | see git log ("Close Phase 1") | All P1 items done; `make conformance-offline` green |
| 2 | 2026-12-04 | see git log ("Close Phase 2") | All P2 items done except P2.22 (D8); `make conformance-offline` green; stripped binary 78 MB |
| 3 | 2026-12-04 | see git log ("Close Phase 3") | All P3 items done; P2.22 closed (D8); `make test` and `make conformance-offline` green |
| 4 | 2026-12-04 | see git log ("Close Phase 4") | All P4 items done except P4.13/P4.14, implemented but not executed (D12: no live credentials); axioms A1–A7 checked by `internal/axioms`; `make test`, `make conformance-offline`, `make specs-verify` green; `make bench` within every §8.1 budget |
