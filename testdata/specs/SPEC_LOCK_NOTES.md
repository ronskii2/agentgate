# SPEC lock notes (Phase 0, SPEC §7.2)

Primary sources are frozen in `testdata/specs/upstream/` and pinned by
`testdata/specs/MANIFEST.lock.json` (`make specs-verify` checks every sha256 offline).
Line-cited engineering digests of those sources live in `testdata/specs/digests/`:

| Digest | Sources |
| --- | --- |
| [`digests/x402.md`](digests/x402.md) | `coinbase/x402@0e6e8c55` specs (v1, v2, HTTP/MCP transports, exact EVM) + `x402-foundation/x402` Go module v2.33.0 |
| [`digests/acp.md`](digests/acp.md) | `agentic-commerce-protocol@7fdd78df`, revision `2026-04-17` |
| [`digests/ucp.md`](digests/ucp.md) | `Universal-Commerce-Protocol/ucp` tag `v2026-08-25` (`87dd4b1f`) |
| [`digests/webbotauth-rfc9421.md`](digests/webbotauth-rfc9421.md) | Web Bot Auth drafts (meunier -05, webbotauth-httpsig-protocol-02, httpsig-directory-00), RFC 9421/9530/8941/7517/7638/8037 |
| [`digests/stripe-woocommerce.md`](digests/stripe-woocommerce.md) | Stripe docs (fetched 2026-12-04), WooCommerce REST v3 docs, Store API docs |

Rule: when SPEC.md and a frozen source disagree on a protocol detail, the frozen source
wins. Every such case is listed below with the decision taken. Items that are AgentGate
policy (not protocol) keep the SPEC behavior.

## x402

| ID | SPEC says | Frozen source says | Decision |
| --- | --- | --- | --- |
| X1 | Go package `github.com/coinbase/x402/go` | Module is `github.com/x402-foundation/x402/go/v2` (v2.33.0), requires Go 1.26.10 | Use the foundation module. Only its `types` and HTTP facilitator client are used. |
| X2 | Use the official package for verify/settle | The package's resource server calls `GET /supported` during `Initialize` (network at startup) | Do not use the resource-server wrapper. Requirements are built locally from the embedded registry; the facilitator client is created lazily. Keeps axiom §2.4 (offline start). |
| X3 | "x402 v2 + v1 compatibility" | v2 headers `PAYMENT-REQUIRED` / `PAYMENT-SIGNATURE` / `PAYMENT-RESPONSE` (base64 JSON); v1 uses a JSON 402 body + `X-PAYMENT` / `X-PAYMENT-RESPONSE`; the Go server is v2-only | A 402 carries the v2 `PAYMENT-REQUIRED` header **and** a v1-shaped JSON body. Requests may pay with `PAYMENT-SIGNATURE` (v2, wins if both present) or `X-PAYMENT` (v1). The settlement response is returned in the header matching the request version. |
| X4 | `settle_first`: verify, settle, then upstream | This is the `upfront` payment flow; when the flow is not `authorization`, `accepts[].extra.paymentFlow` MUST be advertised | `settle_first` rules advertise `extra.paymentFlow: "upfront"`; `verify_then_settle` rules use the default `authorization` flow. |
| X5 | Receipt states end at `settled` / `failed_settle` | `/settle` may answer `settlement_pending` (broadcast, unconfirmed) and the caller must reconcile | Added receipt state `settlement_pending` (deviation D4). Data is still never released before confirmed settlement; `stale_lease_reaper` reconciles. If the chain later confirms a payment whose response was withheld, a retry voucher is issued so the payer can redeem it. |
| X6 | MCP payment-required signal "fixed in Phase 0" | A normal tool result with `isError: true`, `structuredContent` = `PaymentRequired`, `content[0].text` = the same JSON string. Not a JSON-RPC error. | Implemented exactly so. |
| X7 | `_meta["x402/payment"]`, `_meta["x402/payment-response"]` | Match | — |
| X8 | `result._meta["x402/retry-voucher"]` | Not in source (AgentGate-specific) | Kept as SPEC says (risk of a future collision is noted). |
| X9 | 402 when the signature lifetime is too short | No dedicated reason code | Reason `invalid_exact_evm_payload_authorization_valid_before` (closest registered code). |
| X10 | Facilitator driver `cdp` | No CDP URL or auth scheme in any frozen source | `cdp` is an `http_facilitator` whose URL and `Authorization` header value (`auth_header_env`) are supplied by the operator; AgentGate does not mint CDP API tokens (`api_key_*_env` only produce a warning). Live-tested only in `conformance-live`. |
| X11 | EIP-1271 / EIP-6492 support | Not a protocol requirement; the Go reference facilitator supports both | Facilitator responsibility; documented. |
| X12 | 429 after 10 aborted upstream failures | Not in source | AgentGate policy, kept. |

## ACP (2026-04-17)

| ID | SPEC says | Frozen source says | Decision |
| --- | --- | --- | --- |
| A1 | "Signed product feed", pull export `acp.ndjson.gz` | No feed signing. The merchant pushes products to an agent-hosted Feed API, or hands over `metadata.json` + `products.jsonl` | The export at `feed_export_path` is a gzipped JSON Lines file whose lines are ACP `Product` objects (`schema.feed.json`), protected by `feed_read_token_env`, with `Content-Digest` (RFC 9530) and `ETag`. `agentgate sync --acp-feed-push` pushes the same products to an agent-hosted Feed API. "Signed" is dropped (D5). |
| A2 | Bearer key and/or request signature | Bearer is REQUIRED; `Signature` + `Timestamp` are only RECOMMENDED and the algorithm is unspecified | Bearer from `allowed_keys_env` is mandatory; anonymous → 401. Signatures are not verified (no algorithm to verify against). |
| A3 | — | `/.well-known/acp.json` discovery is a MUST | Served. |
| A4 | Webhook events `order.created/updated/shipped/refunded` | `order_create` / `order_update` with the full Order, `Merchant-Signature: t=…,v1=hex(HMAC-SHA256(t + "." + body))` | Wire events follow ACP; SPEC event names remain internal outbox labels. Config adds `acp.webhook_url` / `acp.webhook_secret_env`. |
| A5 | `orders.status` processing/shipped/delivered/canceled/refunded | ACP Order status `created`, `confirmed`, `manual_review`, `processing`, `shipped`, `completed`, `canceled`; refunds are `adjustments[]` + `totals[amount_refunded]` | SPEC enum kept internally, mapped to ACP on the wire (delivered → completed, refunded → adjustment). |
| A6 | `selected_fulfillment_id` (single) | `selected_fulfillment_options[]` | Column keeps its name and stores the JSON array (D6). |
| A7 | Idempotency PK `(scope, idem_key)` | Keys are scoped to caller identity + endpoint; 5xx responses are never stored | `scope = <protocol>:<actor hash>:<endpoint>`; 5xx never cached; 409/422 conflict codes per source. |
| A8 | Escalation/action response for Stripe `requires_action` | Only `authentication_required` + `authentication_metadata` is specified (agent-side 3DS); `requires_escalation` exists without semantics | Stripe redirect 3DS is returned as `status: "requires_escalation"` with `continue_url` (Stripe's redirect URL) and an info message. Agent-side 3DS (`authentication_metadata`) is not offered (D7). |
| A9 | MCP "cart tools" aligned with the ACP MCP binding | Binding defines five checkout tools: `create_/get_/update_/complete_/cancel_checkout_session` (args `meta`, `id`, `payload`) | MCP commerce tools use exactly these names and shapes. |
| A10 | Merchant profile in feed and checkout | Checkout `links[]` (`terms_of_use`, `privacy_policy`, `return_policy`), `Order.support.email`; feed `seller`; no fields for `legal_name`, `return_window_days`, `shipping_countries` | Mapped where fields exist; the rest appear in the feed `seller` block where possible, `/llms.txt` merchant section and UCP policies. |

## UCP (2026-08-25)

| ID | SPEC says | Frozen source says | Decision |
| --- | --- | --- | --- |
| U1 | ES256 keys at `/.well-known/jwks.json` | Keys belong in the top-level `keys[]` of `/.well-known/ucp`; raw `r‖s` ES256 signatures | Keys published in `keys[]`; `/.well-known/jwks.json` is served as well with the same set (SPEC compatibility). |
| U2 | Mutating `/ucp/*` need an RFC 9421 signature from a trusted registry | Signing is SHOULD; the key comes from the platform profile named by `UCP-Agent`; `GET /orders/{id}` must be authenticated too | Stricter policy kept: every `/ucp/v1` call of a stateful driver (create, update, complete, cancel, **and** checkout/order reads) needs a valid signature. Keys are resolved from allowlisted platform profile URLs (`identity.trusted_key_directories`, fetched through `netguard`, 5 min cache) or `commerce.ucp.trusted_platform_keys` (identity `key:<kid>`). Verification follows `signatures.md:700-760` in order: signature present → `Content-Digest` (body) → key → coverage → verify. `json_ld` stays exempt (no state). |
| U3 | `/ucp/*` prefix | Business chooses base endpoints; operation paths are fixed (`/checkout-sessions`, …) | REST base `https://<domain>/ucp/v1`; MCP endpoint is the site's `mcp.path`. |
| U4 | 3DS2 via `requires_escalation` → `continue_url` | Standard 3DS is the `dev.ucp.common.payment.authentication` extension with action objects; escalation must carry `continue_url` + a buyer-input message | Stripe 3DS returns `requires_escalation` + `continue_url` + `requires_buyer_input` message (allowed by the source). The authentication extension is not advertised (D7). |
| U5 | Merchant details in checkout responses | `links[]` (`terms_of_service`, `privacy_policy`, `refund_policy`, …) and `policies[]` | Mapped to `links[]`. |
| U6 | Order status enum, webhook `event_type` | No order-level status; webhook body is the full order, signed (RFC 9421) with `Webhook-Id`, `Webhook-Timestamp`, `UCP-Agent` | Internal enum kept; wire is the full order snapshot. |
| U7 | Session idle TTL 15 min | Default `expires_at` 6 h | Our policy (15 min idle, renewed on update) is surfaced through `expires_at`. |
| U8 | Stripe SPT | UCP defines no concrete payment handler | AgentGate declares its own handler namespaced under its reverse domain (`io.github.ronskii2.agentgate.stripe_spt`). |

## Web Bot Auth / RFC 9421

| ID | SPEC says | Frozen source says | Decision |
| --- | --- | --- | --- |
| W1 | `draft-meunier-web-bot-auth-architecture` | Superseded by `draft-meunier-webbotauth-httpsig-protocol-02` (+ `httpsig-directory-00`) | Implement -02: `Signature-Agent` required and covered, `tag="web-bot-auth"`, `created`/`expires`/`keyid` (JWK thumbprint), no HMAC; directory media type `application/http-message-signatures-directory+json`; redirects not followed. |
| W2 | Built-in keys from config | Allowed; identity is then the key thumbprint | Kept. |

## Stripe / WooCommerce

| ID | SPEC says | Frozen source says | Decision |
| --- | --- | --- | --- |
| S1 | `Stripe-Version: 2026-03-31.basil` | SPT doc uses `2026-09-30.preview` | Default `api_version_header` is `2026-09-30.preview`; config can override. |
| S2 | Reconciler queries the PaymentIntent "by `agw_pi_{session.id}`" | A PaymentIntent cannot be fetched by idempotency key; re-POSTing the same key within 24 h replays the original response | The `pi_…` id is persisted as soon as it is known. If the process died before that, the reconciler replays the identical create request with the same key (within 24 h) to learn the id; after 24 h it raises `failed_fulfillments`. |
| S3 | Find the Woo order by meta `_agentgate_session_id` | REST v3 order listing has no meta filter | Lookup lists recent `pending` orders created after the session start and matches `meta_data` client-side. |
| S4 | Refund with `api_refund: true` | `api_refund` defaults to true | When AgentGate refunds in Stripe itself it sends `api_refund: false` to avoid a double refund. |
| S5 | `Idempotency-Key: agw_pi_{session.id}` | Reusing a key replays the first response (a decline stays a decline for 24 h) | The first attempt of a session uses exactly `agw_pi_{session.id}`; a new attempt after a decline (new SPT) uses `agw_pi_{session.id}_{n}` (`commerce.PIKey`). The reconciler never starts a new attempt; it replays the current key. |
| S6 | 3DS URL in `continue_url` | `next_action` shape not in frozen sources (digest OPEN QUESTION) | `next_action.redirect_to_url.url` is read best-effort; if absent, `continue_url` is the merchant hand-off page. Live-checked only in `conformance-live`. |
| S7 | `PUT … status: processing, transaction_id` | `set_paid: true` records the paid date and reduces stock (`woocommerce-rest-orders.md:50`) | The paid update sends `status: processing`, `set_paid: true`, `transaction_id: ch_…` and the two `_stripe_*` meta fields, so WooCommerce stock and paid date behave as for its own checkout. |
| S8 | `expand[]=latest_charge` | `expand` is not in frozen sources; `latest_charge` is returned as the id string | Sent as SPEC says; the client accepts `latest_charge` as a string or an expanded object (`PaymentIntent.ChargeID`). The 24 h replay window of S2 is enforced as 23 h (safety margin). |

## Phase 3 decisions (commerce)

| ID | Topic | Decision |
| --- | --- | --- |
| C1 | UCP `not_found` / unknown item | Returned as HTTP 200 `error_response` with an `unrecoverable` message (`checkout.md` error model: business outcomes are not transport errors). Idempotency conflicts and `not_cancelable` are 409. |
| C2 | UCP `ucp.payment_handlers` on checkout responses | Always present (`ucp.json#/$defs/response_checkout_schema` requires it); empty object for stateless `json_ld` and stores without Stripe. |
| C3 | ACP MCP binding errors | ACP errors are JSON-RPC errors `-32000` with the ACP `Error` object in `error.data` (`mcp-binding.md:151-180`); the x402 payment-required signal stays a tool result (X6). |
| C4 | ACP MCP binding identity | An MCP caller has no API key. The actor is the Web Bot Auth identity, else `net:<subnet>`; for sessions created over MCP the unguessable session id is the capability (owner check relaxed only MCP→MCP). Quotas still apply per actor. |
| C5 | Payment handler config | ACP `dev.acp.tokenized.card` (`card_tokenized`, version `2026-01-22`): `config = {psp: "stripe", merchant_id: stripe.account_id}`; UCP `io.github.ronskii2.agentgate.stripe_spt` (`stripe_spt`): `config = {psp, credential_type: "spt", merchant_id}`. `commerce.stripe.account_id` (`acct_…`) is a new optional config key. |
| C6 | Webhook receiver URLs | `acp.webhook_url` / `ucp.webhook_url` must be `https`, except `http` to a loopback host (local development and tests). Deliveries go through `netguard` (private ranges refused). |
| C7 | x402 for orders over MCP | Amount = total in cents × 10^(decimals−2) of the configured token, rule `settle_first`, settled inside saga step 3. Only USD sessions; physical goods only with `allow_x402_for_physical` (D8). The official x402 client caps payments at $1 by default; buyers must raise `MaxAmountPerPayment` for orders. |
| C8 | Digital order delivery link | The ACP `Order` (webhooks) carries the `delivery_url_template` link; the public order permalink page never shows it. |

## Storage schema

| ID | Issue | Decision |
| --- | --- | --- |
| D1 | `resources_au` in SPEC §4 issues an FTS5 `'delete'` for rows that were never indexed (`render_status != 'ok'`). With external-content FTS5 this cancels a later insert: a page that was first a CSR shell and later rendered can never be found. Reproduced in `internal/store/store_test.go:TestFTSNonOKRowsAndUpdates`. | The delete is guarded with `WHERE old.render_status = 'ok'`. |

## x402 schemas used by conformance tests

The x402 repository publishes field tables, not JSON Schema. `testdata/specs/schemas/x402.schema.json`
is derived field-by-field from the frozen tables (line citations in its `$comment`) and every
x402 response produced by the end-to-end tests is validated against it.

