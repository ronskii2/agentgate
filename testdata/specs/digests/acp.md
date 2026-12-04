# ACP 2026-04-17 — merchant-side engineering digest

Scope: the Agentic Commerce Protocol, revision `2026-04-17`, as frozen under
`testdata/specs/upstream/acp/`. Written for implementers of the merchant (seller)
side of AgentGate. Every fact cites `path:line`. Nothing here comes from memory; where
the frozen files are silent or contradict each other, the item is marked
**OPEN QUESTION**. Precedence used in this digest when sources disagree: dated
`spec/2026-04-17/**` schemas > `examples/2026-04-17/**` > `changelog/2026-04-17.md` >
`rfcs/*.md` (most RFCs carry older version stamps, e.g. `RFC-CO:4` says `2026-01-16`).

## 0. Citation aliases

All paths are relative to `testdata/specs/upstream/acp/`.

| Alias | File |
|---|---|
| `OAS` | `spec/2026-04-17/openapi/openapi.agentic_checkout.yaml` |
| `JS` | `spec/2026-04-17/json-schema/schema.agentic_checkout.json` |
| `WH` | `spec/2026-04-17/openapi/openapi.agentic_checkout_webhook.yaml` |
| `FOAS` | `spec/2026-04-17/openapi/openapi.feed.yaml` |
| `FJS` | `spec/2026-04-17/json-schema/schema.feed.json` |
| `DPOAS` | `spec/2026-04-17/openapi/openapi.delegate_payment.yaml` |
| `DPJS` | `spec/2026-04-17/json-schema/schema.delegate_payment.json` |
| `DAOAS` | `spec/2026-04-17/openapi/openapi.delegate_authentication.yaml` |
| `CARTOAS` | `spec/2026-04-17/openapi/openapi.cart.yaml` |
| `RPC` | `spec/2026-04-17/openrpc/openrpc.agentic_checkout.json` |
| `EX` | `examples/2026-04-17/examples.agentic_checkout.json` |
| `EXMI` | `examples/2026-04-17/examples.multi_item_checkout.json` |
| `EXMCP` | `examples/2026-04-17/examples.mcp.agentic_checkout.json` |
| `EXFEED` | `examples/2026-04-17/examples.feed.json` |
| `EXORD` | `examples/2026-04-17/orders/` |
| `MCPB` | `docs/mcp-binding.md` |
| `CL` | `changelog/2026-04-17.md` |
| `RFC-CO` | `rfcs/rfc.agentic_checkout.md` |
| `RFC-CAP` | `rfcs/rfc.capability_negotiation.md` |
| `RFC-DISC` | `rfcs/rfc.discovery.md` |
| `RFC-ORD` | `rfcs/rfc.orders.md` |
| `RFC-FEED` | `rfcs/rfc.product_feeds.md` |
| `RFC-DP` | `rfcs/rfc.delegate_payment.md` |
| `RFC-DA` | `rfcs/rfc.delegate_authentication.md` |
| `RFC-PH` | `rfcs/rfc.payment_handlers.md` |

Version facts: API version `2026-04-17`, previous `2026-01-30` deprecated (`CL:7-8`).
Maintained by OpenAI and Stripe, status beta (`README.md:10`). The OpenAPI and JSON
Schema bundles for 2026-04-17 have drifted (JSON-only fields listed in §3.13); treat
`JS` as the superset for validation, since `RPC` `$ref`s `JS` (`RPC:77`) and all `EX`
examples validate against `JS` but several do not validate against `OAS`.

---

## 1. Checkout session endpoints (merchant-implemented)

`OAS` is "Merchant-implemented REST API" exposing create, update (POST), retrieve
(GET), complete, cancel (`OAS:6-7`). Paths are relative to the server base; with
discovery, agents append resource paths to `api_base_url` (`JS:3702-3705`), so a
`/acp` prefix is legal if `api_base_url` ends in `/acp`.

| # | operationId | Method + path | Request body | Success | Other statuses |
|---|---|---|---|---|---|
| 1 | `createCheckoutSession` | `POST /checkout_sessions` (`OAS:16-21`) | `CheckoutSessionCreateRequest`, required (`OAS:38-43`) | `201` → `CheckoutSession` (`OAS:81-102`); "MUST return 201" (`OAS:24`) | `400` `IdempotencyKeyRequired`, `409` `IdempotencyInFlight`, `422` `IdempotencyConflict`, `4XX`/`5XX` → `Error` (`OAS:103-120`) |
| 2 | `updateCheckoutSession` | `POST /checkout_sessions/{checkout_session_id}` (`OAS:121,136-142`) | `CheckoutSessionUpdateRequest`, required (`OAS:145-150`) | `200` → `CheckoutSession` (`OAS:162-179`) | `400`/`409`/`422` idempotency, `4XX`/`5XX` → `Error` (`OAS:180-197`) |
| 3 | `getCheckoutSession` | `GET /checkout_sessions/{checkout_session_id}` (`OAS:198-202`) | none | `200` → `CheckoutSession` (`OAS:205-210`) | `404` → `Error` (`OAS:211-216`) |
| 4 | `completeCheckoutSession` | `POST /checkout_sessions/{checkout_session_id}/complete` (`OAS:217,234-238`) | `CheckoutSessionCompleteRequest`, required (`OAS:244-249`) | `200` → `CheckoutSessionWithOrder` (`OAS:277-294`); "MUST create an order and return completed state on success" (`OAS:240`) | `400`/`409`/`422` idempotency, `4XX`/`5XX` → `Error` (`OAS:295-312`) |
| 5 | `cancelCheckoutSession` | `POST /checkout_sessions/{checkout_session_id}/cancel` (`OAS:313,329-333`) | `CancelSessionRequest`, **optional** (`OAS:337-342`) | `200` → `CheckoutSession` (`OAS:344-361`) | `400`, `405` "Not cancelable (already completed/canceled)" → `Error`, `409`, `422` (`OAS:362-373`); no generic `4XX`/`5XX` listed for cancel |

Path param `checkout_session_id`: string, required (`OAS:130-135`, `OAS:228-233`, `OAS:323-328`).
Same lifecycle in prose: `RFC-CO:43-47`; cancel 405 rule: `RFC-CO:168`; GET 404: `RFC-CO:149`.

### 1.1 Request headers

Header definitions: `OAS:380-450`. Applicability per endpoint as listed in `OAS`:

| Header | Definition | Required (OAS) | create | update | get | complete | cancel | RFC-CO |
|---|---|---|---|---|---|---|---|---|
| `Authorization` | "Bearer token for API authentication", example `Bearer api_key_123` (`OAS:381-388`); scheme `bearerAuth` `type: http`, `scheme: bearer`, `bearerFormat: API Key` (`OAS:375-379`); applied globally (`OAS:10-11`) | yes | x | x | x | x | x | REQUIRED (`RFC-CO:63`) |
| `Content-Type` | example `application/json` (`OAS:389-395`) | yes | x (`OAS:30`) | not listed (`OAS:122-129,137-138`) | – | x (`OAS:220`) | not listed (`OAS:314-322`) | REQUIRED on requests with body (`RFC-CO:64`) |
| `Accept-Language` | example `en-US` (`OAS:396-402`) | no | x | x | x | x | x | RECOMMENDED (`RFC-CO:65`) |
| `User-Agent` | example `ChatGPT/2.0 (Mac OS X 15.0.1; arm64; build 0)` (`OAS:403-409`) | no | x | x | x | x | x | RECOMMENDED (`RFC-CO:66`) |
| `Idempotency-Key` | "MUST be present on all POST requests. Opaque string, max 255 characters. UUID v4 recommended. Scoped to authenticated identity + endpoint." `minLength: 1`, `maxLength: 255` (`OAS:410-419`) | yes | x | x (operation-level, `OAS:137-138`) | **not** (moved off path level so GET does not inherit it, `CL:336`) | x | x | REQUIRED on all POST (`RFC-CO:67`) |
| `Request-Id` | example `request_id_123` (`OAS:420-426`) | no | x | x | x | x | x | RECOMMENDED (`RFC-CO:68`) |
| `Signature` | description "HMAC signature for webhook verification", example `ZXltZX...` (`OAS:427-434`) | no | x | x | x | x | x | `Signature: <base64url>` RECOMMENDED (`RFC-CO:69`) |
| `Timestamp` | "RFC 3339 date-time string for request timing validation", `format: date-time` (`OAS:435-443`) | no | x | x | x | x | x | RECOMMENDED (`RFC-CO:70`) |
| `API-Version` | example `"2026-01-16"` (`OAS:444-450`) | yes | x | x | x | x | x | REQUIRED (`RFC-CO:71`); server MUST validate support (`RFC-CO:36`) |

**OPEN QUESTION (header description):** `OAS:430` describes the checkout `Signature`
header as "HMAC signature for webhook verification", while `RFC-CO:38` and
`RFC-CO:325` describe it as a client signature "over canonical JSON". See §2.

**OPEN QUESTION (example API-Version):** `OAS:450` example value is `"2026-01-16"`,
`RFC-CO:19,71` say `2026-01-16`, `RFC-CO:775` says `2026-01-15`; the release itself is
`2026-04-17` (`CL:7`, `OAS:4`). Implement: accept the set listed in our discovery
`protocol.supported_versions`.

### 1.2 Response headers

| Header | Where | Source |
|---|---|---|
| `Idempotency-Key` | "Echo of the request idempotency key" on 2xx of create/update/complete/cancel | `OAS:84-87`, `OAS:165-168`, `OAS:280-283`, `OAS:347-350`; "echo on all POST responses" `RFC-CO:75` |
| `Idempotent-Replayed` | `"true"` only (enum) when response is a cached replay; `required: false` | `OAS:88-94`, `OAS:169-175`, `OAS:284-290`, `OAS:351-357`; SHOULD `RFC-CO:267`; added to all POST 2xx `CL:338` |
| `Request-Id` | "Echo of the request correlation id"; declared only on create 201 in OAS | `OAS:95-98`; "echo if provided" (all endpoints) `RFC-CO:76` |
| `Retry-After` | integer seconds, `required: true` on 409 `IdempotencyInFlight` | `OAS:464-471`; RFC says SHOULD `RFC-CO:297` |

### 1.3 Idempotency rules (normative: `RFC-CO:232-318`, "Canonical reference", supersedes older rules `RFC-CO:234`)

- Required on every POST (create, update, complete, cancel) (`RFC-CO:238`); opaque,
  max 255 chars, UUID v4 RECOMMENDED (`RFC-CO:239`).
- Scope: servers MUST scope keys to the **authenticated identity + endpoint path**;
  same key on different endpoints is independent (`RFC-CO:240`).
- Missing key → HTTP `400`, `{"type":"invalid_request","code":"idempotency_key_required",...}` (`RFC-CO:241-249`; `OAS:452-463`; `EX:1558-1562`).
- Equivalence = semantic JSON equality of the **body only**, headers excluded
  (`RFC-CO:253`): key order irrelevant; `null` vs absent are **different**; `1.0` vs `1`
  equivalent; array order **significant** (`RFC-CO:254-260`). RFC 8785 (JCS) + SHA-256
  MAY be used (`RFC-CO:262`). Extension fields participate (`RFC-CO:311`).
- Same key + identical body → MUST return original response with the **same HTTP status**;
  SHOULD add `Idempotent-Replayed: true`; MUST NOT re-execute side effects (`RFC-CO:266-269`).
- Same key + different body → `422`, code `idempotency_conflict`, **not retryable** (`RFC-CO:278,281-288`; `OAS:482-493`; `EX:1563-1567`).
- Same key while original still in flight → `409`, code `idempotency_in_flight`,
  `Retry-After` seconds (`RFC-CO:279,289-297`; `OAS:464-481`; `EX:1568-1572`).
- All idempotency errors use `type: "invalid_request"` (`RFC-CO:273`); `request_not_idempotent`
  was removed from `Error.type` (`RFC-CO:791`, `CL:346`).
- `5xx` responses MUST NOT be cached; a retry after 5xx is a fresh request (`RFC-CO:301-302`).
- Retention ≥ 24 hours; after expiry, reuse is a new request (`RFC-CO:306-307`).
- Informative: idempotency in middleware, key record + business op in one ACID
  transaction, recovery points for PSP calls (`RFC-CO:315-317`).

---

## 2. Authentication and request signing

- **Platform → merchant authentication:** `Authorization: Bearer <token>` REQUIRED
  (`RFC-CO:63`, `RFC-CO:324`; `OAS:10-11,375-388`). Token format/issuance is not
  specified beyond `bearerFormat: API Key` (`OAS:379`) — keys are exchanged out of band.
- **Request signing (checkout):** client SHOULD sign requests (`Signature`) "over
  canonical JSON with an accompanying `Timestamp` (RFC 3339)"; server SHOULD publish
  acceptable signature algorithms out-of-band (`RFC-CO:38`). Header value is
  `<base64url>` (`RFC-CO:69`). Server SHOULD verify `Signature` and `Timestamp` "with a
  bounded clock-skew window" (`RFC-CO:325`). Conformance item: "signs/verifies requests
  where applicable" (`RFC-CO:781`).
- The delegate-payment RFC is more specific for its own endpoint: canonical JSON,
  detached signature with the client private key, base64url, algorithms "e.g., Ed25519,
  ES256" advertised out-of-band (`RFC-DP:31,37-39`).
- Signing keys in discovery are explicitly **deferred** "pending formalization of ACP's
  request signing specification" (`RFC-DISC:366`).
- **OPEN QUESTION (signing is not interoperable):** no source defines the canonical JSON
  scheme, what exactly is signed (body only? method/path? timestamp?), the algorithm,
  the clock-skew window, or key distribution; `OAS:430` even calls it an HMAC. A
  merchant cannot verify signatures interoperably from the frozen sources alone.
  Recommendation: Bearer is mandatory; signature verification must be an opt-in,
  per-platform configuration, never the sole credential.
- **Merchant → platform (webhooks):** HMAC-SHA256, header `Merchant-Signature` — see §6.4.
- TLS 1.3 MUST be used; do not log full PAN/CVC (`RFC-CO:326`).
- **Discovery** document requires no authentication (`RFC-DISC:41,103`).
- **MCP binding:** `Authorization` is not in `meta`; auth is at MCP server/connection
  level (server configuration or OAuth) (`MCPB:116-121`; `RPC:6`).

---

## 3. CheckoutSession object

`CheckoutSession` = `allOf CheckoutSessionBase` (`OAS:2920-2922`);
`CheckoutSessionWithOrder` = Base + required `order` (`OAS:2937-2946`). Base has
`additionalProperties: false` (`OAS:2770`).

### 3.1 Fields (`OAS:2768-2905`; JSON twin `JS:3148-3366`)

Required: `id`, `status`, `currency`, `line_items`, `totals`, `fulfillment_options`,
`messages`, `links`, `capabilities` (`OAS:2896-2905`; `JS:3340-3350`).

| Field | Type | Req | Source |
|---|---|---|---|
| `id` | string | yes | `OAS:2772-2774` |
| `protocol` | `ProtocolVersion` {`version` string `^\d{4}-\d{2}-\d{2}$`, required} | no | `OAS:2775-2776,2475-2488` |
| `capabilities` | `Capabilities` | yes | `OAS:2777-2778` |
| `buyer` | `Buyer` | no | `OAS:2779-2780` |
| `status` | enum (§3.2) | yes | `OAS:2781-2795` |
| `currency` | string, "ISO 4217 settlement currency code" | yes | `OAS:2796-2798`; lowercase recommended `RFC-CO:333` |
| `presentment_currency` | string | no | `OAS:2799-2801` |
| `exchange_rate` | number | no | `OAS:2802-2804` |
| `exchange_rate_timestamp` | date-time | no | `OAS:2805-2808` |
| `locale` | string | no | `OAS:2809-2811` |
| `timezone` | string (IANA) | no | `OAS:2812-2814` |
| `line_items` | `LineItem[]` | yes | `OAS:2815-2819` |
| `fulfillment_details` | `FulfillmentDetails` | no | `OAS:2820-2821` |
| `fulfillment_options` | `oneOf` Shipping/Digital/Pickup/LocalDelivery `[]` | yes | `OAS:2822-2830` |
| `selected_fulfillment_options` | `SelectedFulfillmentOption[]` | no | `OAS:2831-2835` |
| `fulfillment_groups` | `FulfillmentGroup[]` | no | `OAS:2836-2840` |
| `totals` | `Total[]` | yes | `OAS:2841-2845` |
| `messages` | `oneOf` MessageInfo/MessageWarning/MessageError `[]` | yes | `OAS:2846-2853` |
| `links` | `Link[]` | yes | `OAS:2854-2858` |
| `authentication_metadata` | `AuthenticationMetadata` | no (MUST when `authentication_required`, `RFC-CO:339`) | `OAS:2859-2860` |
| `created_at`, `updated_at`, `expires_at` | date-time | no | `OAS:2861-2872` |
| `continue_url` | string uri, "URL to continue or resume the checkout session" | no | `OAS:2873-2876`; `JS:3306` |
| `metadata` | object, `additionalProperties: true` | no | `OAS:2877-2880` |
| `quote_id`, `quote_expires_at` | string / date-time | no | `OAS:2881-2887` |
| `marketing_consent_options` | `MarketingConsentOption[]` {`channel`, `display_text`, `privacy_policy_url` required; `is_subscribed`} | no | `OAS:2888-2892,2714-2746` |
| `discounts` | `DiscountsResponse` (discount extension) | no | `OAS:2893-2895` |
| `order` | `Order` | **JS only** on Base | `JS:3336-3338` |

### 3.2 Status enum and state machine

Enum (`OAS:2783-2794`; `JS:3169`): `incomplete`, `not_ready_for_payment`,
`requires_escalation`, `authentication_required`, `ready_for_payment`,
`pending_approval`, `complete_in_progress`, `completed`, `canceled`, `in_progress`,
`expired`.

Normative/illustrated transitions found in sources:

| From / trigger | Result | Source |
|---|---|---|
| create | `201` with any authoritative state; examples use `ready_for_payment` | `OAS:24`; `EX:117` |
| session valid but has actionable issues (e.g. out of stock) | `not_ready_for_payment` + `MessageError` in `messages[]` | `OAS:1842-1849`; `EX:1251,1348-1355` |
| required intervention not in agent's supported set, `enforcement: always` | `not_ready_for_payment` + `MessageError` `code: intervention_required` | `RFC-CO:201`; `RFC-CAP:313-333` |
| 3DS required | server MUST set `authentication_required`; response MUST include `authentication_metadata` | `RFC-CO:159,339`; `EX:983-1143` |
| complete while `authentication_required` without `authentication_result` | 4XX `Error` `type: invalid_request`, `code: requires_3ds`, `param: $.authentication_result` | `RFC-CO:162-164,715-723`; `EX:1189-1194` |
| complete success | `completed` + `order` {`id`, `checkout_session_id`, `permalink_url`} | `RFC-CO:156`; `OAS:240`; `EX:518-677` |
| complete, payment declined | example keeps `ready_for_payment` + `MessageError` `payment_declined` (REST); MCP example instead returns a JSON-RPC error | `EX:1364-1479`; `EXMCP:406-418` |
| cancel | `canceled` (`200`); `405` if already `completed`/`canceled` | `RFC-CO:168`; `OAS:335,364-369`; `EX:831-957` |

**OPEN QUESTION (state machine):** `incomplete`, `requires_escalation`,
`pending_approval`, `complete_in_progress`, `in_progress`, `expired` have **no**
normative semantics or transitions anywhere in the frozen tree (grep of `rfcs/`,
`docs/`, `examples/`). `RFC-CO:130,335` still lists only the 5-value enum
`not_ready_for_payment | ready_for_payment | completed | canceled | in_progress`.
There is no transition table. `pending_approval` plausibly relates to
`PaymentData.approval_required` (`OAS:2046-2048`) and `MessageError` code
`approval_required` (`OAS:1872`) — inference only.

### 3.3 Capabilities (negotiation object, `OAS:870-906`; `JS:632`)

`Capabilities` {`payment`: `Payment`, `interventions`: `InterventionCapabilities`,
`extensions`: request = string identifiers / response = `ExtensionDeclaration[]`},
`additionalProperties: false` (`OAS:870-898`). Required on create request
(`OAS:3017-3020`) and on every response (`OAS:2905`); agents MUST include it in all
create requests, minimum `{"interventions": {"supported": []}}` (`RFC-CAP:489-490`);
sellers MUST return it and compute the intersection of `interventions.supported`
(`RFC-CAP:493-495,572`); request capabilities are write-only (`RFC-CAP:267`);
MUST ignore unknown capability values (`RFC-CAP:341`).

- `InterventionCapabilities` (`OAS:803-869`): `supported` ⊆ {`3ds`, `biometric`,
  `address_verification`} (response = intersection); `required` ⊆ {`3ds`, `biometric`}
  (seller only); `enforcement` ∈ {`always`, `conditional`, `optional`} (seller only);
  `display_context` ∈ {`native`, `webview`, `modal`, `redirect`}, `redirect_context` ∈
  {`in_app`, `external_browser`, `none`}, `max_redirects` ≥0, `max_interaction_depth`
  ≥1 (agent only).
- `Payment` {`handlers`: `PaymentHandler[]`, required} (`OAS:1140-1153`).
- `PaymentHandler` (`OAS:1075-1139`): required `id`, `name` (reverse-DNS, e.g.
  `dev.acp.tokenized.card`), `version` (`^\d{4}-\d{2}-\d{2}$`), `spec` (uri),
  `requires_delegate_payment` (bool), `requires_pci_compliance` (bool), `psp` (string),
  `config_schema` (uri), `instrument_schemas` (uri[]), `config` (object); optional
  `display_name`; `display_order` integer (JS `JS:946-949`; in OAS it is mis-indented
  outside `properties`, `OAS:1120-1122`, so a strict OAS validator rejects it).
  `merchant_id` is REQUIRED inside `config` for handlers using delegate_payment
  (`RFC-PH:402`). Canonical Stripe example: `id: card_tokenized`, `name:
  dev.acp.tokenized.card`, `psp: stripe`, `config.merchant_id: acct_1234567890`
  (`EX:65-88`).
- `RFC-CAP` describes `capabilities.payment_methods` (`RFC-CAP:137-170`) and a top-level
  `payment_provider` (`RFC-CAP:251-253`); **neither exists in the 2026-04-17 schema**
  (`OAS:870-898` has no `payment_methods`; Base has no `payment_provider`). They were
  replaced by `capabilities.payment.handlers[]` (`RFC-PH:529,570`). Do not emit them
  (`additionalProperties: false`).

### 3.4 Line items

Request items (`CheckoutSessionCreateRequest.line_items` / `CheckoutSessionUpdateRequest.line_items`)
are `Item` objects: `id` (required), `name`, `unit_amount` (integer minor units),
`additionalProperties: false` (`OAS:991-1010`; `JS:786`).

**OPEN QUESTION (quantity):** the request `Item` has **no `quantity` property** and
forbids additional properties (`OAS:994-1005`), yet its description says "...and
quantity" (`OAS:1010`), `RFC-CO:174` says `Item` has `quantity (int ≥ 1)`, and
`CL:164-170` claims quantity became a decimal `number`. All 2026-04-17 create examples
send only `{"id": ...}` (`EX:4-8`, `EXMCP:16-20`) or `{"id","unit_amount"}`
(`EXMI:4-13`) and the response then shows `quantity: 2` (`EXMI:44`). How an agent
requests quantity > 1 is undefined. Recommendation: accept a lenient `quantity`
(integer ≥1) on input despite the schema, default 1.

**OPEN QUESTION (client-supplied price):** request `Item.unit_amount`/`name` can be
sent by the agent (`EXMI:7,11`); the merchant must treat them as untrusted and
return its own authoritative values (`RFC-CO:20`).

Response `LineItem` (`OAS:1261-1386`): required `id`, `item` (`Item`), `quantity`
(integer, minimum 1), `totals` (`Total[]`) (`OAS:1369-1373`). Optional: `name`,
`description`, `images` (uri[]), `unit_amount` (int), `disclosures`
(`Disclosure{type: disclaimer, content_type: plain|markdown, content}` `OAS:1011-1045`),
`custom_attributes` (`{display_name, value}` `OAS:1046-1062`),
`marketplace_seller_details` (`{name}`), `product_id`, `sku`, `variant_id`, `category`,
`tags`, `weight` (`{value, unit: g|kg|oz|lb}`), `dimensions` (`{length,width,height,
unit: cm|in}`), `availability_status` ∈ {`in_stock`, `low_stock`, `out_of_stock`,
`backorder`, `pre_order`} (`OAS:1324-1332`), `available_quantity` ≥0,
`max_quantity_per_order` ≥1, `fulfillable_on`, `variant_options` (`{name,value}`),
`discount_details`, `tax_exempt`, `tax_exemption_reason`, `parent_id`.
`RFC-CO:132,175` still shows flat `base_amount/discount/subtotal/tax/total` on line
items; the 2026-04-17 schema uses `totals[]` instead (`OAS:1364-1368`; `EX:150-176`).

### 3.5 Totals (amounts are integers in minor units)

"All endpoints MUST ... Amounts MUST be integers in minor units" (`RFC-CO:59,228,334`).
`Total` (`OAS:1409-1457`): required `type`, `display_text`, `amount` (integer, minor
units, "100 cents for $1.00 or 100 for ¥100"); optional `presentment_amount` (int),
`description`, `breakdown` (`TaxBreakdownItem{jurisdiction, rate (number), amount
(int)}` `OAS:1387-1408`). `type` enum: `items_base_amount`, `items_discount`,
`subtotal`, `discount`, `fulfillment`, `tax`, `fee`, `gift_wrap`, `tip`,
`store_credit`, `total`, `amount_refunded` (`OAS:1415-1427`). At least one
`type: total` SHOULD be present when calculable (`RFC-CO:336`). Example order:
`items_base_amount`, `subtotal`, `tax`, `fulfillment`, `fee`, `total` (`EX:200-232`).

### 3.6 Fulfillment

- `FulfillmentDetails` {`name`, `phone_number`, `email` (email), `address`: `Address`},
  all optional (`OAS:639-668`). `Address` required `name`, `line_one`, `city`,
  `state`, `country` (ISO 3166-1 alpha-2), `postal_code`; optional `line_two`
  (`OAS:495-535`); JS adds optional `company` (`JS:179-182`, description text is a
  copy-paste error "Postal or ZIP code").
- Options (`oneOf`, discriminator `type` const): `FulfillmentOptionShipping`
  {required `type: shipping`, `id`, `title`, `totals`; optional `description`,
  `carrier`, `earliest_delivery_time`, `latest_delivery_time`} (`OAS:1599-1645`);
  `FulfillmentOptionDigital` {required `type: digital`, `id`, `title`, `totals`;
  optional `description`} (`OAS:1646-1679`); `FulfillmentOptionPickup` {required
  `type: pickup`, `id`, `title`, `location{name, address, phone?, instructions?}`,
  `totals`; optional `pickup_type` ∈ `in_store|curbside|locker`, `ready_by`,
  `pickup_by`} (`OAS:1458-1532`); `FulfillmentOptionLocalDelivery` {required
  `type: local_delivery`, `id`, `title`, `totals`; optional `delivery_window{start,end}`,
  `service_area{radius_miles, center_postal_code}`} (`OAS:1533-1598`).
- `SelectedFulfillmentOption` {required `type` ∈ `shipping|digital|pickup|local_delivery`,
  `option_id`, `item_ids[]`} (`OAS:1680-1711`); `option_id` MUST match an element of
  `fulfillment_options` (`RFC-CO:337`). Use the array, not a singular
  `fulfillment_option_id` (`RFC-CO:784`).
- **OPEN QUESTION:** the OAS inline update example and the MCP update example send
  `{"type":"shipping","shipping":{"option_id":...,"item_ids":[...]}}` (`OAS:155-160`;
  `EXMCP:225-233`), which fails the schema (`additionalProperties: false`, missing
  `option_id`/`item_ids`). `EX:286-292` uses the flat schema-valid shape. Accept flat
  shape; consider tolerating the nested shape.
- `FulfillmentGroup` {required `id`, `item_ids`, `destination_type` ∈
  `shipping|pickup|local_delivery|digital`; optional `fulfillment_details`,
  `location_id`, `instructions`} (`OAS:2059-2098`).

### 3.7 Messages

Three variants (`OAS:2846-2853`), each with `content_type` ∈ `plain|markdown`
(CommonMark 0.31.2, no raw HTML; servers MUST reject inbound raw HTML, `RFC-CO:203-216`),
optional `severity` ∈ `info|low|medium|high|critical`, optional `resolution` ∈
`recoverable|requires_buyer_input|requires_buyer_review`, optional `param` (RFC 9535
JSONPath).

- `MessageInfo`: required `type: info`, `content_type`, `content` (`OAS:1712-1764`).
- `MessageWarning`: required `type: warning`, `code`, `content_type`, `content`;
  `code` ∈ `low_stock`, `high_demand`, `shipping_delay`, `price_change`,
  `expiring_promotion`, `limited_availability`, `discount_code_expired`,
  `discount_code_invalid`, `discount_code_already_applied`,
  `discount_code_combination_disallowed`, `discount_code_minimum_not_met`,
  `discount_code_user_not_logged_in`, `discount_code_user_ineligible`,
  `discount_code_usage_limit_reached` (`OAS:1765-1838`).
- `MessageError`: required `type: error`, `code`, `content_type`, `content`; `code` ∈
  `missing`, `invalid`, `out_of_stock`, `payment_declined`, `requires_sign_in`,
  `requires_3ds`, `low_stock`, `quantity_exceeded`, `coupon_invalid`,
  `coupon_expired`, `minimum_not_met`, `maximum_exceeded`, `region_restricted`,
  `age_verification_required`, `approval_required`, `unsupported`, `not_found`,
  `conflict`, `rate_limited`, `expired`, `intervention_required` (`OAS:1839-1926`).
  Use `MessageError` (in a 2xx session) when a valid session can be returned; use
  `Error` (4xx/5xx) only when it cannot (`OAS:1842-1849`, `OAS:3331-3339`).

### 3.8 Links (merchant policy URLs)

`Link` {required `type`, `url` (uri); optional `title`} with `type` ∈ `terms_of_use`,
`privacy_policy`, `return_policy`, `shipping_policy`, `contact_us`, `about_us`, `faq`,
`support` (`OAS:1952-1982`). `links` is required on every session (`OAS:2904`).
Example: `terms_of_use` + `return_policy` (`EX:274-283`). Note the vocabulary differs
from the feed `Link` (§7.3): `terms_of_use` vs feed example `terms_of_service`,
`return_policy` vs feed example `refund_policy`. `EXMCP` uses `terms_of_service` in a
checkout response, which fails `JS` validation.

### 3.9 Buyer

`Buyer` (`OAS:748-802`): required `email`; optional `first_name`, `last_name`,
`full_name`, `phone_number`, `customer_id`, `account_type` ∈ `guest|registered|business`,
`authentication_status` ∈ `authenticated|guest|requires_signin`, `company`
(`CompanyInfo{name (req), tax_id, department, cost_center}`), `loyalty`
(`LoyaltyInfo`), `tax_exemption` (`TaxExemption{certificate_id, certificate_type ∈
resale|exempt_organization|government, exempt_regions, expires_at}`).

### 3.10 Requests: create / update / cancel

- `CheckoutSessionCreateRequest` (`OAS:2969-3027`; `JS:3435-3525`): required
  `line_items` (`Item[]`, minItems 1), `currency`, `capabilities`; optional `buyer`,
  `fulfillment_details`, `fulfillment_groups`, `affiliate_attribution` (write-only,
  `OAS:575-638`), `coupons` (DEPRECATED), `discounts` (`{codes: string[]}`), `locale`,
  `timezone`, `quote_id`, `metadata`; JS adds `order_notes` (maxLength 5000)
  (`JS:3504`).
- `CheckoutSessionUpdateRequest` (`OAS:3028-3063`): no required fields; `buyer`,
  `line_items`, `fulfillment_details`, `fulfillment_groups`,
  `selected_fulfillment_options`, `coupons` (DEPRECATED), `discounts`; JS adds
  `order_notes` (`JS:3572`). `null` means "clear", absent means "do not modify"
  (`RFC-CO:258,318`).
- `CancelSessionRequest` {`intent_trace`: `IntentTrace{reason_code (req) ∈
  price_sensitivity|shipping_cost|shipping_speed|product_fit|trust_security|returns_policy|payment_options|comparison|timing_deferred|other
  (extensible, treat unknown as other), trace_summary ≤500, metadata}`}
  (`OAS:3278-3327`).
- **OPEN QUESTION / DIFFERS inside sources:** the OAS inline create examples
  (`OAS:44-79`) and `RFC-CO:101-123,347-364` use `items` and omit `currency` and
  `capabilities`; they fail the 2026-04-17 schema. `EX:2-33` (`line_items`,
  `currency`, `capabilities`) is schema-valid. `EXMI:2-28` omits the required
  `capabilities`. Validate against the schema, but consider accepting `items` as a
  legacy alias.

### 3.11 Order object on completion

`Order` (`OAS:2163-2227`; `JS:2476`): required `id`, `checkout_session_id`,
`permalink_url` (uri) (`OAS:2216-2219`). Optional: `type` (const `order`, webhook
discriminator), `order_number`, `status` (open string, §6.2), `estimated_delivery`
(`{earliest, latest}` both required, `OAS:2099-2117`), `confirmation`
(`OrderConfirmation{confirmation_number, confirmation_email_sent, receipt_url,
invoice_number}` + JS `order_notes` `JS:1736`), `support`
(`SupportInfo{email, phone, hours, help_center_url}` `OAS:2140-2162`), `line_items`
(`OrderLineItem[]`), `fulfillments`, `adjustments`, `totals`; JS adds
`client_reference_id` (`JS:2498-2501`). Example: `EX:665-676`.

### 3.12 Discounts / extensions (optional)

`discounts` on the session is the discount extension output (`codes`, `applied:
AppliedDiscount[]`, `rejected: RejectedDiscount[]`) (`OAS:2663-2688`); active
extensions are declared in response `capabilities.extensions[]` as
`ExtensionDeclaration{name (req), extends, schema, spec}` (`OAS:907-942`). Not needed
for a minimal merchant.

### 3.13 OAS vs JS drift (2026-04-17)

Fields present only in `JS`: `Address.company` (`JS:179`), `CheckoutSessionBase.order`
(`JS:3336`), `order_notes` on create/update/complete requests (`JS:3504,3572,3616`),
`OrderConfirmation.order_notes` (`JS:1736`), `Order.client_reference_id`
(`JS:2498`), `PaymentHandler.display_order` (`JS:946`), `Error.supported_versions`
(`JS:3885-3893`), and the `Discovery*` definitions (`JS:3694-3858`). `EX` uses
`order_notes`, `client_reference_id`, `display_order` (`EX:32,87,669,674`), so a
merchant validating with `OAS` would reject valid agent requests. Use `JS`.

---

## 4. Complete request, payment data and 3DS

### 4.1 `CheckoutSessionCompleteRequest` (`OAS:3087-3112`; `JS:3584-3631`)

Required `payment_data`; optional `buyer`, `authentication_result`,
`affiliate_attribution`, `risk_signals` (`RiskSignals{ip_address, user_agent,
accept_language, session_id, device_fingerprint}` `OAS:3064-3086`),
`marketing_consents` (`MarketingConsent{channel, opted_in}` both required),
`order_notes` (JS only, maxLength 5000, `JS:3616`).

### 4.2 `PaymentData` (`OAS:1998-2058`; `JS:2041`)

`additionalProperties: false`; `anyOf` [required `handler_id` + `instrument`] or
[required `purchase_order_number`] (`OAS:2049-2054`).

| Field | Type | Source |
|---|---|---|
| `handler_id` | string — id of a handler from `capabilities.payment.handlers[]` | `OAS:2002-2004` |
| `instrument.type` | string, e.g. `card`, `wallet_token` (required) | `OAS:2005-2011,2025-2027` |
| `instrument.credential.type` | string, e.g. `spt`, `wallet_token` (required) | `OAS:2012-2018,2022-2024` |
| `instrument.credential.token` | string (required) | `OAS:2019-2021` |
| `billing_address` | `Address` | `OAS:2028-2029` |
| `purchase_order_number` | string | `OAS:2030-2032` |
| `payment_terms` | `immediate|net_15|net_30|net_60|net_90` | `OAS:2033-2041` |
| `due_date` | date-time | `OAS:2042-2045` |
| `approval_required` | boolean | `OAS:2046-2048` |

Canonical Stripe-SPT complete body (`EX:428-465`):
`{"payment_data":{"handler_id":"card_tokenized","instrument":{"type":"card","credential":{"type":"spt","token":"spt_123"}},"billing_address":{...}}, "buyer":{...}, "marketing_consents":[...]}`.
Seller-backed variant: `instrument.type: seller_backed_saved_card`, `credential.type:
spt`, `token: vt_01J8Z3WXYZ9ABC` (`EX:466-483`).

Provider identification: there is **no** `provider` field in `PaymentData`; the PSP is
identified by the handler's `psp` (e.g. `stripe`, `OAS:1103-1105`; `EX:73`) looked up via
`handler_id`.

**OPEN QUESTION (stale shapes):** OAS inline complete examples send
`payment_data: {token: spt_123, provider: stripe}` (`OAS:258-260,268-270`) and the
`CheckoutSessionCompleteRequest`/`PaymentData` schema examples show
`{type: vault_token, token: vt_...}` (`OAS:2055-2057,3108-3111`); the MCP complete
example sends `instrument: {token: tok_visa_4242}` (`EXMCP:300-305`). All fail the
schema. Implement the schema shape (`EX:435-453`).

**OPEN QUESTION (SPT token format):** checkout examples use `spt_...` tokens
(`EX:441`; `RFC-CO:589`), but the SPT credential schema in `RFC-PH` constrains
`token` to `^vt_[a-zA-Z0-9]+$` ("Vault token ID returned from delegate_payment")
(`RFC-PH:749-753`), and `DelegatePaymentResponse.id` is "vt_..." (`DPJS:346-348`).
Do not validate the token prefix; pass it to the PSP. The Stripe-side field that
consumes it (e.g. `shared_payment_granted_token`) is **not** in the ACP tree — see
`testdata/specs/upstream/stripe/shared-payment-tokens-seller.md`.

### 4.3 3DS / authentication / escalation in 2026-04-17

The only fully specified flow is **agent-performed 3DS**:

1. Merchant sets `status: authentication_required` and MUST include
   `authentication_metadata` (`RFC-CO:159,339`).
2. `AuthenticationMetadata` (`OAS:3113-3202`): required `acquirer_details`
   {required `acquirer_bin` (≤11), `acquirer_country` (2), `acquirer_merchant_id`
   (≤35), `merchant_name` (≤40); optional `requestor_id` (≤35)} and `directory_server`
   ∈ `american_express|mastercard|visa`; optional `flow_preference{type:
   challenge|frictionless (req), challenge{type: mandated|preferred},
   frictionless{type: low_risk}}`; `additionalProperties: true`.
3. Agent authenticates (e.g. via the Delegate Authentication API hosted by an
   authentication provider, `DAOAS:9`; `RFC-DA:7,15`) and MUST send
   `authentication_result` in the next `POST .../complete`, regardless of outcome
   (`RFC-CO:160`).
4. `AuthenticationResult` (`OAS:3203-3277`): required `outcome` ∈ `abandoned`,
   `attempt_acknowledged`, `authenticated`, `canceled`, `denied`, `informational`,
   `internal_error`, `not_supported`, `processing_error`, `rejected`;
   `outcome_details{three_ds_cryptogram, electronic_commerce_indicator ∈
   "01"|"02"|"05"|"06"|"07", transaction_id, version}` (all four required inside),
   required when outcome ∈ `authenticated|informational|attempt_acknowledged`.
5. Missing `authentication_result` while `authentication_required` → 4XX `Error`:

```json
{"type":"invalid_request","code":"requires_3ds","message":"...","param":"$.authentication_result"}
```

(`RFC-CO:162-164,713-723`; `EX:1189-1194`). Note `RFC-CO:713` heads it "400 Example"
but normative text says "a 4XX error" (`RFC-CO:163`).

Exact escalation response shape (from `EX:983-1143`): a full `CheckoutSession` with
`status: "authentication_required"`, `capabilities.payment.handlers[]` (handler
`config.supports_3ds: true`, `3ds_versions`), `messages: []`, and
`authentication_metadata: {acquirer_details:{acquirer_bin, acquirer_country,
acquirer_merchant_id, merchant_name, requestor_id}, directory_server: "visa",
flow_preference:{type:"challenge", challenge:{type:"preferred"}}}`. HTTP status for
this response is not stated; it is a `CheckoutSession` body (2xx).

Other relevant elements:

- `requires_escalation` status and `continue_url` field exist (`OAS:2786,2873-2876`)
  with **no normative semantics** (§3.2).
- `MessageError.code` `requires_3ds` and `intervention_required` (`OAS:1863,1878`);
  `intervention_required` is for an intervention the agent cannot handle
  (`RFC-CO:201`).
- `delegate_authentication` is a separate API hosted by an authentication provider,
  not the merchant (`DAOAS:8-9,17-18,153`; `RFC-DA:7`).

**OPEN QUESTION (PSP-driven 3DS, e.g. Stripe `requires_action`):** ACP 2026-04-17
does not define how a merchant whose PSP returns a redirect-style 3DS challenge
should respond. Options visible in the schema: (a) `status: requires_escalation` +
`continue_url` (no semantics); (b) `status: authentication_required` +
`authentication_metadata` (requires acquirer data the PSP may not expose, and assumes
the agent runs 3DS); (c) a `MessageError` `requires_3ds` /
`intervention_required`. Needs a decision recorded in `SPEC_LOCK_NOTES.md`.

**OPEN QUESTION (declined payment):** REST example returns a 2xx session with
`MessageError` `payment_declined` and `status: ready_for_payment` (`EX:1364-1479`);
MCP example returns JSON-RPC error with `data: {type: processing_error, code:
payment_declined}` (`EXMCP:406-418`), which maps back to a REST 4xx/5xx `Error`
(`MCPB:153-155`). The two are inconsistent.

---

## 5. Errors

- **Protocol `Error`** (4xx/5xx, flat, no envelope) (`OAS:3328-3365`; `JS:3859-3905`):
  required `type`, `code`, `message`; optional `param` (RFC 9535 JSONPath), JS-only
  `supported_versions` (`YYYY-MM-DD[]`, newest first, only in version errors);
  `additionalProperties: false`. `type` ∈ `invalid_request` (malformed, missing
  fields, invalid JSON, idempotency violations), `processing_error` (unexpected
  server failure), `service_unavailable` (temporary) (`OAS:3335-3346`). `code` is
  "Implementation-defined" (free string) (`OAS:3348-3350`).
- **Well-known codes in sources:** `idempotency_key_required` (400),
  `idempotency_in_flight` (409), `idempotency_conflict` (422) (`RFC-CO:275-279`);
  `requires_3ds` (4XX) (`RFC-CO:164`); `unsupported_api_version`,
  `missing_api_version` (MAY; SHOULD be HTTP 400 with `supported_versions`)
  (`RFC-CO:37`; `CL:69-88`); examples `invalid_item_id` (`EX:1239-1244`),
  `invalid_email` (`OAS:3363`), `missing_required_field`, `session_not_found`,
  `forbidden` (MCP, `EXMCP:399`; `MCPB:166,212`).
- **HTTP statuses defined for checkout:** 201, 200, 400, 404 (GET), 405 (cancel), 409,
  422, generic 4XX/5XX (§1). No explicit 401/403/429 in `OAS`; `MCPB:197-201` assumes
  merchant REST can return 401/403, surfaced with `data.type: invalid_request`.
- **Business errors inside a valid session** use `MessageError` (§3.7).
- **Webhook receiver errors:** 400, 401 (`code: invalid_signature`), 429, 500 (`WH:165-209`).
- **Delegate payment** `Error.type` adds `rate_limit_exceeded`; `code` is a closed enum
  `invalid_card|duplicate_request|idempotency_conflict|too_many_requests|idempotency_key_required|idempotency_in_flight`
  (`DPJS:380-393`).

---

## 6. Order lifecycle and webhooks

### 6.1 Emission duty

Order lifecycle updates (`order_create`, `order_update`) MUST be emitted to the
application's webhook receiver (`RFC-CO:51`; `RFC-CO:782`). Webhook receiver is
"hosted by OpenAI to accept merchant order lifecycle events" (`WH:6`): merchant →
platform direction.

### 6.2 Endpoint and payload

- `POST /agentic_checkout/webhooks/order_events`, operationId `postOrderEvents`
  (`WH:30-34`), example server `https://openai.example.com` (`WH:24-25`).
- Request headers: `Merchant-Signature` (required, §6.4) (`WH:43-50`); `Request-Id`
  (optional) (`WH:51-55`); `Timestamp` (optional, "ISO 8601", date-time) (`WH:56-60`);
  `Content-Type: application/json` (required) (`WH:61-65`).
- Body `WebhookEvent` {`type` (string, required; open: MUST accept unrecognized;
  defined `order_create`, `order_update`), `data`: `EventDataOrder` (required)},
  `additionalProperties: false` (`WH:221-231`).
- `EventDataOrder` = `allOf` checkout `Order`, required `type`, `checkout_session_id`,
  `permalink_url`, `status` (`WH:213-219`); with `Order`'s own required `id`
  (`OAS:2216-2219`) the effective required set is `id`, `type` (`"order"`),
  `checkout_session_id`, `permalink_url`, `status`. `data` MUST be the **full** Order,
  not deltas; optional `line_items`, `fulfillments`, `adjustments`, `totals` SHOULD be
  included (`WH:39-41`; `RFC-ORD:467-470`). `type: "order"` MUST be included
  (`RFC-ORD:476-477`).
- Responses: `200` `{received: boolean (req), request_id}`; `400`, `401`, `429`, `500`
  → `Error` (`WH:154-209`).
- Examples: create (`WH:73-93`), shipped with tracking (`WH:94-129`), refund
  (`WH:130-153`).
- **DIFFERS inside sources:** `EX:958-982` webhook examples omit `id` and use legacy
  `refunds[]`, which was removed (`WH:21-23`; `RFC-ORD:479-487`; `CL:524`). Follow `WH`.
- **OPEN QUESTION:** the receiver URL and the HMAC shared secret are not discoverable
  from any source (discovery lists "Webhook capabilities" only as future work,
  `RFC-DISC:362`). Both must be configured per platform out of band.
- **OPEN QUESTION (retries):** no retry/backoff/delivery-guarantee rules exist in any
  frozen source. `429` and `500` responses are defined (`WH:200-209`); retry policy is
  implementation-defined.

### 6.3 Order statuses, line items, fulfillments, refunds

- `Order.status` (open string; MUST accept unrecognized): `created`, `confirmed`,
  `manual_review`, `processing`, `shipped`, `completed`, `canceled`; `completed` = all
  items delivered/received (`OAS:2187-2189`; `RFC-ORD:129-136`). Derivation guidance:
  `RFC-ORD:505-514`. (`CL:503` lists `delivered` instead of `completed`; superseded by
  `RFC-ORD:531` rename `delivered`→`completed` and the schema.)
- `OrderLineItem` (`OAS:2228-2280`): required `id`, `title`, `quantity`
  (`OrderLineItemQuantity{ordered ≥1 (req), current ≥0 (req), fulfilled ≥0 default 0}`
  `OAS:2281-2305`); optional `product_id`, `description`, `image_url`, `url`,
  `unit_price` (int), `subtotal` (int = `ordered * unit_price`), `totals`, `status` ∈
  `processing|partial|fulfilled|removed` (derived: removed if current==0, fulfilled if
  fulfilled==current, partial if 0<fulfilled<current, else processing)
  (`OAS:2266-2268`). (`CL:481,532` mention `quantity.shipped`; schema says `fulfilled`.)
- `Fulfillment` (`OAS:2324-2397`): required `id`, `type` ∈ `shipping|pickup|digital`;
  `status` (open) per type — shipping: `pending, processing, shipped, in_transit,
  out_for_delivery, delivered, failed, canceled`; pickup: `pending, processing,
  ready_for_pickup, delivered, failed, canceled`; digital: `pending, processing,
  delivered, failed, canceled` (`OAS:2339-2345`); `line_items: LineItemReference[]`
  (`{id, quantity ≥1}` `OAS:2306-2323`); `carrier`, `tracking_number`,
  `tracking_url` (shipping); `destination` (`Address`); `estimated_delivery`;
  `digital_delivery{access_url, license_key, expires_at}` (digital); `description`;
  `events: FulfillmentEvent[]` (append-only).
- `FulfillmentEvent` (`OAS:2398-2426`): required `id`, `type` (open: `processing`,
  `shipped`, `in_transit`, `out_for_delivery`, `ready_for_pickup`, `delivered`,
  `failed_attempt`, `returned_to_sender`, `canceled`, `undeliverable`), `occurred_at`;
  optional `description`, `location`.
- **Refunds:** `Adjustment` (`OAS:2427-2474`): required `id`, `type` (open: `refund`,
  `credit`, `return`, `exchange`, `price_adjustment`, `cancellation`, `dispute`;
  `refund` covers full and partial), `occurred_at`, `status` (open: `pending`,
  `completed`, `failed`); optional `line_items`, `amount` (int, tax-inclusive amount
  credited), `currency` (`^[a-z]{3}$`), `description`, `reason`. Order
  `totals[type=total]` stays the original charge; cumulative refunds go in
  `totals[type=amount_refunded]`; agents SHOULD NOT subtract (`OAS:2215`;
  `RFC-ORD:303-307`). Example: `WH:130-153`; `EXORD/refunded-order.json`.
- Tracking example: `WH:111-123`; `EXORD/shipped-order.json`. Digital:
  `EXORD/digital-fulfillment.json`; minimal: `EXORD/simple-order.json:1-7`. All
  `EXORD` files validate against `JS#/$defs/Order`.

### 6.4 Webhook signing (`WH:8-13,43-50`; `CL:614-625`)

- Header `Merchant-Signature: t=<unix_seconds>,v1=<64_hex>`; pattern
  `^t=\d+,v1=[a-fA-F0-9]{64}$`; example
  `t=1709123456,v1=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`.
- `v1 = hex(HMAC-SHA256(secret, timestamp + "." + raw_body))` ("HMAC-SHA256(timestamp
  + "." + raw_body, secret)" `WH:46`; "Signed payload is `timestamp + "." + raw_body`"
  `WH:11`), shared secret.
- Receiver rejects with 401 if missing, malformed, timestamp outside window, or
  verification fails; recommended tolerance 300 s (`WH:12-13`). Error body
  `code: invalid_signature` (`WH:170-199`).
- Signing "was already mandatory" (`CL:625`); `RFC-CO:327` names the header
  `Merchant-Signature`.

---

## 7. Product feed

### 7.1 Model and direction (push, agent-hosted)

- "The Product Feed API is hosted by the agent. Merchants and seller platforms call
  these endpoints ... Agents MUST NOT call Product Feed API endpoints on merchants."
  (`RFC-FEED:157-160`; `RFC-FEED:378-380,509-512`; `CL:47-49` "push model").
- **DIFFERS inside sources:** `FOAS:13-14` lists `servers: https://merchant.example.com`;
  the RFC and changelog are explicit that the host is the agent.
- Two publication models (`RFC-FEED:224-255`; `FOAS:10-12`; `CL:56-61`):
  1. **Offline full replacement:** `metadata.json` (`FeedMetadata`) + `products.jsonl`
     (one `Product` JSON object per line); replaces the full product set; omitted
     products are removed. Transfer channel (upload URL, SFTP, etc.) is **not**
     specified.
  2. **API incremental upserts** on the agent: `POST /feeds` (`CreateFeedRequest
     {target_country?}` → `201 FeedMetadata`), `GET /feeds/{id}` (→ `FeedMetadata` |
     404), `GET /feeds/{id}/products` (→ `ProductsResponse{products}` | 404),
     `PATCH /feeds/{id}/products` (`UpsertProductsRequest{products}` →
     `200 UpsertProductsResponse{id, accepted}` | 400 | 404) (`FOAS:19-198,651-667`;
     `RFC-FEED:242-247`). Upsert by `Product.id`; omitted products unchanged; SHOULD
     send complete Product objects; deletes via full replacement or marking
     unavailable/discontinued (`RFC-FEED:249-255`).
- Format: **JSON / JSONL only**. CSV, gzip, compression: not mentioned anywhere in the
  feed sources (grep of `FJS`, `FOAS`, `RFC-FEED`, `EXFEED`).
- Signing: **no feed signing exists** in 2026-04-17 (no signature field, header, or
  rule in `FJS`, `FOAS`, `RFC-FEED`). Auth is Bearer on the agent-hosted API: "Bearer
  authorization in the `Authorization` header required unless the seller explicitly
  authorizes public read-only access" (`RFC-FEED:518-519`); management MUST require
  merchant authorization (`RFC-FEED:638-639`). `FOAS` itself declares no
  `securitySchemes`. Also `API-Version` required, idempotency SHOULD on mutations
  (`RFC-FEED:520-521`). Feeds MUST NOT contain buyer PII (`RFC-FEED:636-637`).
- Feed endpoints/feed IDs are obtained via agent onboarding or another trusted
  channel (`RFC-FEED:277-284,382-383`).
- **OPEN QUESTION (discovery):** `RFC-FEED:259-274,708` says sellers SHOULD add
  `"feeds"` to discovery `capabilities.services`, but the 2026-04-17 enum is closed
  to `checkout|orders|delegate_payment|carts` (`JS:3743`); emitting `feeds` fails
  schema validation.
- Feed `Error` {required `type`, `code`, `message`; optional `param`}; examples
  `feed_not_found`, `invalid_product_payload`, `invalid_target_country`
  (`FJS:595-624`; `EXFEED:95-106`; `FOAS:57-62`).

### 7.2 Product / Variant schema (`FJS`; identical in `FOAS` except `UpsertProductsResponse` only in `FOAS`)

`Product` (`FJS:435-490`), `additionalProperties: false`: required `id`, `variants`;
optional `title`, `description` (`Description`), `url` (uri), `media` (`Media[]`).

`Variant` (`FJS:305-434`), `additionalProperties: false`: required `id`, `title`;
optional:

| Field | Type | Source |
|---|---|---|
| `description` | `Description{plain?, html?, markdown?}`, minProperties 1 | `FJS:6-28,319-322` |
| `url` | uri | `FJS:323-327` |
| `barcodes` | `Barcode[]` {`type` (e.g. GTIN, UPC, EAN), `value`} both required | `FJS:70-89,328-334` |
| `price` | `Price{amount: integer ≥0 minor units, currency: ^[A-Z]{3}$}` | `FJS:29-50,335-338` |
| `list_price` | `Price` | `FJS:339-342` |
| `unit_price` | `UnitPrice{amount, currency, measure{value number, unit}, reference{value integer, unit}}` | `FJS:267-304,343-346` |
| `availability` | `Availability{available: boolean, status: string}` (both optional); status "Known values include in_stock, limited_stock, backorder, preorder, out_of_stock, and discontinued" (extensible) | `FJS:51-69,347-350` |
| `categories` | `Category[]` {`value` (req), `taxonomy` e.g. `google_product_category`, `shopify`, `merchant`} | `FJS:144-163,351-357` |
| `condition` | string[] (extensible, e.g. `["new"]`) | `FJS:218-226,358-361` |
| `variant_options` | `{name, value}[]` | `FJS:124-143,362-368` |
| `media` | `Media[]` {`type` (image/video/model), `url` (req), `alt_text`, `width`, `height`}; first item is primary | `FJS:90-123,369-375` |
| `seller` | `Seller{name, links: Link[]}` | `FJS:190-217,376-379` |
| `marketplace` | `Seller` | `FJS:380-383` |

Feed `Link` {required `type`, `url`; optional `title`}; `type` is extensible: "such as
privacy_policy, terms_of_service, refund_policy, shipping_policy, or faq" (`FJS:164-189`).

`FeedMetadata` {`id` (req), `target_country` `^[A-Z]{2}$`, `updated_at`}
(`FJS:491-517`).

**Not present in 2026-04-17 feed schema** (all objects are `additionalProperties:
false`): `enable_search`, `enable_checkout`, `seller_url`, `seller_name` (use
`seller.name`), `return_window`, privacy/tos fields as scalars (use `seller.links`),
shipping/shipping cost, brand, sku, stock quantity, item group id (use `Product.id`),
GTIN as scalar (use `barcodes`). The 2026-04-17 sources contain no eligibility flags.
Purchasability is expressed only by `availability.available`.

Checkout compatibility: `Variant.id` is the preferred checkout item id; if catalog and
checkout ids differ the merchant MUST provide a deterministic mapping or make
`Variant.id` accepted as the ACP checkout item id (`RFC-FEED:192,199-202`).
Conformance MUSTs: stable `Product.id`, `variants` present, `Variant.id`+`title`
(`RFC-FEED:701-703`).

### 7.3 Mapping AgentGate `offers` → feed

| `offers` column | Feed field | Notes |
|---|---|---|
| `offer_id` | `Variant.id` (`FJS:311`) | MUST also be accepted as checkout `Item.id` (`RFC-FEED:199-202`) |
| `parent_group_id` | `Product.id` (`FJS:441`) | NULL → **OPEN QUESTION**: synthesize `Product.id` (e.g. = `offer_id`) with one variant |
| `sku` | — | no feed field; checkout `LineItem.sku` exists (`OAS:1305-1307`) |
| `gtin` | `Variant.barcodes[] = {type:"GTIN", value}` (`FJS:70-89`) | |
| `title` | `Variant.title` (required) and `Product.title` | |
| `description` | `Variant.description.plain` or `.html` (`FJS:6-28`) | agents MUST sanitize html (`RFC-FEED:645-646`) |
| `brand` | — | no feed field |
| `category` | `Variant.categories[] = {value, taxonomy:"merchant"}` | |
| `price_minor` | `Variant.price.amount` (integer minor units) | |
| `currency` | `Variant.price.currency` **uppercase** `^[A-Z]{3}$` (`FJS:42`) | checkout uses lowercase recommended (`RFC-CO:333`) — convert |
| `availability` | `Variant.availability.status` (`in_stock`, `out_of_stock`, `preorder`, `backorder` are known values, `FJS:62`) + `available` | **OPEN QUESTION**: value of `available` for `preorder`/`backorder`. Checkout spells it `pre_order` (`OAS:1331`) |
| `stock_qty` | — | no feed field (checkout `LineItem.available_quantity`, `OAS:1333-1336`); `limited_stock` status exists |
| `item_condition` | `Variant.condition = [item_condition]` (`FJS:218-226`) | |
| `attributes_json` | `Variant.variant_options[] {name,value}` only for distinguishing options | other attributes have no field |
| `images_json` | `Variant.media[] {type:"image", url, alt_text?}`, first = primary (`FJS:369-375`); optionally `Product.media` | |
| `source_url` | `Variant.url` / `Product.url` | |
| `checkout_url` | — | no feed field |
| `fulfillment_kind` | — | no feed field; checkout uses `FulfillmentOptionDigital` |
| merchant `display_name` | `Variant.seller.name` (`FJS:195-198`) | |
| merchant `terms_url`, `privacy_url`, `return_policy_url` | `Variant.seller.links[]` with extensible `type` (`FJS:164-189`) | feed examples `terms_of_service`/`privacy_policy`/`refund_policy`; checkout enum `terms_of_use`/`privacy_policy`/`return_policy` |
| merchant `legal_name`, `support_email`, `return_window_days`, `shipping_countries` | — | no feed field; `FeedMetadata.target_country` is a single country (`FJS:501-505`) |

---

## 8. MCP binding

- Transport: JSON-RPC 2.0 over MCP Streamable HTTP; single endpoint (e.g. `/mcp`)
  separate from REST paths (`MCPB:23-26`). Endpoint URL communicated out of band
  (`RPC:6,8-19`); discovery `transports` may include `"mcp"` (`MCPB:30-34`;
  `JS:3707-3714`).
- Tools (all Tools, not Resources) (`MCPB:48-62`; `RPC:62-196`; `CL:439-445`):

| Tool | REST | Params | Result schema |
|---|---|---|---|
| `create_checkout_session` | `POST /checkout_sessions` | `meta` (req), `payload` = `CheckoutSessionCreateRequest` (req) | `CheckoutSession` (`RPC:63-85`) |
| `get_checkout_session` | `GET /checkout_sessions/{id}` | `meta`, `id` (req) | `CheckoutSession` (`RPC:86-108`) |
| `update_checkout_session` | `POST /checkout_sessions/{id}` | `meta`, `id`, `payload` = `CheckoutSessionUpdateRequest` (req) | `CheckoutSession` (`RPC:109-137`) |
| `complete_checkout_session` | `POST /checkout_sessions/{id}/complete` | `meta`, `id`, `payload` = `CheckoutSessionCompleteRequest` (req) | `CheckoutSessionWithOrder` (`RPC:138-166`) |
| `cancel_checkout_session` | `POST /checkout_sessions/{id}/cancel` | `meta`, `id`, `payload` = `CancelSessionRequest` (**optional**; MUST NOT require `payload: null`) | `CheckoutSession` (`RPC:167-195`; `MCPB:82-83`) |

- `meta` object (`RPC:23-58`; `MCPB:101-127`): required `api_version`; optional
  `idempotency_key`, `request_id`, `user_agent`, `accept_language`, `signature`,
  `timestamp` (date-time); `additionalProperties: true`, servers SHOULD ignore unknown
  `meta` fields. `Authorization` excluded — MCP server/connection auth (OAuth or
  server configuration) (`MCPB:116-121,255-259`). This is a tool **argument** named
  `meta`, distinct from MCP `params._meta`.
- Implementers MUST resolve and bundle all `$ref` targets before serving tool schemas
  (`MCPB:17-19`). Conformance: all 5 tools, accept `meta`/`payload`, return ACP objects
  in `result`, `Error` in `error.data`, validate inputs against ACP JSON Schemas
  (`MCPB:230-241`).
- Results: 2xx body returned "as-is" in JSON-RPC `result` (`MCPB:129-149`;
  `EXMCP:48-52`).
- Errors: JSON-RPC `error.code: -32000` uniformly, ACP `Error` in `error.data`
  (`MCPB:151-180`); `-32602` only for malformed JSON-RPC envelopes (`MCPB:182-184`);
  401/403 from merchant REST → `-32000` with `data.type: invalid_request`, e.g.
  `code: forbidden` (`MCPB:195-217`); MCP-server-level auth failures use standard
  MCP/JSON-RPC handling (`MCPB:219-221`).
- Proxy trust boundary: MCP proxies processing `payment_data` SHOULD evaluate PCI DSS
  scope; co-location with REST backend recommended (`MCPB:265-273`).
- **OPEN QUESTION (MCP result envelope):** `MCPB:131-149` and `EXMCP` put the
  CheckoutSession directly in the JSON-RPC `result` of `tools/call`, i.e. without an
  MCP `CallToolResult` (`content`/`structuredContent`) wrapper; and tool errors are
  JSON-RPC errors rather than `isError` results. An MCP SDK-based server cannot emit a
  bare `result` for `tools/call`. Decide (e.g. `structuredContent` = CheckoutSession)
  and record.
- **OPEN QUESTION (MCP idempotency):** `meta.idempotency_key` is optional
  ("Recommended for create and complete") (`MCPB:110`; `RPC:33-36`) although REST
  requires `Idempotency-Key` on every POST (`OAS:413`; `RFC-CO:238`). `MCPB:191` still
  lists `request_not_idempotent`, removed from REST (`RFC-CO:791`).
- `EXMCP` responses for get/update/complete/cancel omit required `fulfillment_options`
  and the complete request uses a non-schema instrument (`EXMCP:300-305`); do not use
  `EXMCP` as conformance fixtures without fixing them.
- The binding covers checkout only; Delegate Payment is "served by a different party
  (payment provider, not merchant)" and deferred (`MCPB:243-253`). No cart, feed or
  order MCP tools exist.

---

## 9. Discovery and capability negotiation

- **Well-known document:** `GET /.well-known/acp.json`, served at origin root (RFC
  8615), `Content-Type: application/json`, **no auth**, SHOULD send
  `Cache-Control: public, max-age=3600` minimum, SHOULD NOT change more than hourly
  (`RFC-DISC:93-105`; `CL:196-225`).
- Statuses: `200` `DiscoveryResponse`; `404` = seller does not support ACP (agents
  SHOULD NOT retry); `429`/`503` SHOULD carry `Retry-After` (`RFC-DISC:175-186`).
- `DiscoveryResponse` (`JS:3694-3733`), `additionalProperties: false`: required
  `protocol`, `api_base_url` (uri; agents append `/checkout_sessions`), `transports`
  (unique ⊆ `rest|mcp`; MUST include `rest`, `RFC-DISC:338`), `capabilities`.
  - `DiscoveryProtocol` (`JS:3793-3831`): `name` const `acp`, `version`
    (`YYYY-MM-DD`, latest), `supported_versions` (chronological, oldest first, last =
    latest), optional `documentation_url`.
  - `DiscoveryCapabilities` (`JS:3734-3792`): required `services` (unique ⊆
    `checkout|orders|delegate_payment|carts`, closed per version); optional
    `extensions` (`DiscoveryExtension{name (req), spec, schema}` `JS:3832-3858`),
    `intervention_types` (⊆ `3ds|biometric|address_verification`),
    `supported_currencies` (lowercase `^[a-z]{3}$`), `supported_locales` (BCP 47).
  - MUST NOT include merchant identifiers, payment handler/PSP details, buyer data,
    tokens/keys (`RFC-DISC:286-291,303`).
  - Examples: `EX:1487-1557`; `RFC-DISC:196-245`.
  - Discovery is optional for agents ("optional pre-flight check", `RFC-DISC:315`),
    but the RFC conformance list makes serving it a MUST for implementers
    (`RFC-DISC:332`).
- **API-Version negotiation:** client MUST send `API-Version`; server MUST validate
  (`RFC-CO:36`). On missing/unsupported version: SHOULD return `400` with
  `supported_versions` (JS `Error.supported_versions` newest-first), MAY use codes
  `unsupported_api_version` / `missing_api_version` (`RFC-CO:37`; `CL:69-88`;
  `JS:3885-3893`). Agents SHOULD pick from discovery `protocol.supported_versions`
  (`JS:3816`; `MCPB:41-44`). Response body carries `protocol.version`
  (`OAS:2775-2776`; `EX:59-61`). Note ordering mismatch: discovery list oldest-first
  (`JS:3816`), error list newest-first (`JS:3892`).
- **Session capability negotiation:** see §3.3 (inline `capabilities` on create;
  seller returns intersection; seller-only `required`/`enforcement`; handler list).

---

## 10. Delegate payment — who implements it

- `POST /agentic_commerce/delegate_payment`, operationId `delegatePayment`, Bearer
  auth, `Idempotency-Key` required, returns `201` with `DelegatePaymentResponse{id
  ("vt_..."), created, metadata}` (`DPOAS:8-30`; `DPJS:341-374`; `RFC-DP:43-60`).
  Request `DelegatePaymentRequest` required `payment_method` (card), `allowance`
  {`reason: one_time`, `max_amount` (int minor), `currency` (lowercase),
  `checkout_session_id`, `merchant_id` (≤256), `expires_at`}, `risk_signals`,
  `metadata` (`DPJS:183-233,261-340`).
- **Implementer = the PSP/vault (e.g. Stripe), not the merchant:** "Delegate Payment
  API ... served by a different party (payment provider, not merchant)"
  (`MCPB:245-249`); "Agent calls `delegate_payment` with the Seller's PSP (Stripe)
  using the merchant_id", "PSP (Stripe) creates vault token (SPT) scoped to the
  Seller's merchant account", "Agent submits SPT to Seller", "Seller unwraps and uses
  the SPT with their PSP" (`RFC-PH:422-427`). `requires_delegate_payment: true` →
  agent MUST call it before completion and submit the vault token in
  `instrument.credential` (`RFC-PH:299-303`).
- **DIFFERS inside sources:** `RFC-DP:7` calls it "a single, MUST-implement HTTP
  endpoint" and `DPOAS:8` uses `https://merchant.example.com` as server; the newer
  RFC-PH / MCPB text assigns it to the PSP. For AgentGate (Stripe merchant): do **not**
  implement it; advertise a handler with `psp: "stripe"`,
  `requires_delegate_payment: true`, `config.merchant_id` (Stripe account) and do not
  list `delegate_payment` in discovery `services`.
- What the merchant receives: `payment_data.instrument.credential = {type: "spt",
  token: <string>}` (`EX:439-442`). Token prefix: `spt_...` in checkout examples
  (`EX:441`) vs `vt_...` in delegate-payment response and SPT credential schema
  (`DPJS:348`; `RFC-PH:752`) — **OPEN QUESTION**; treat as opaque.
- Delegate authentication (3DS) is likewise hosted by an "authentication provider"
  (`DAOAS:9`; `RFC-DA:7`), not the merchant.

Other optional merchant surface: Cart API (`POST /carts`, `GET /carts/{id}`,
`PUT /carts/{id}`, `POST /carts/{id}/cancel`; `carts` discovery service)
(`CARTOAS:20,116,142,198`; `CL:122-160`). Not required for checkout.

---

## 11. SPEC.md vs frozen source

| # | SPEC.md statement (location) | Verdict | Frozen source / correct value |
|---|---|---|---|
| 1 | ACP revision `2026-04-17` (`docs/SPEC.md:14,36,579`) | MATCH | `OAS:4`; `CL:7` |
| 2 | "the 5 checkout session endpoints" (`docs/SPEC.md:35`) | MATCH | create/update/get/complete/cancel (`OAS:16-373`; `RFC-CO:43-47`). Paths are `/checkout_sessions[...]` relative to `api_base_url` |
| 3 | "a signed product feed" (`docs/SPEC.md:35`) | NOT IN SOURCE | No feed signing in `FJS`/`FOAS`/`RFC-FEED`; feed is pushed by merchant to an agent-hosted Feed API (Bearer) or as `metadata.json` + `products.jsonl` (`RFC-FEED:157-160,226-235,518-519`) |
| 4 | "the order lifecycle" (`docs/SPEC.md:35-36`) | MATCH | `Order` + `order_create`/`order_update` webhooks (`OAS:2163-2227`; `WH:30-231`; `RFC-CO:51`) |
| 5 | `/acp/*` + feed export "covers 100% of the technical protocol requirements" (`docs/SPEC.md:52-54`) | DIFFERS | Also needed: signed order webhooks (`RFC-CO:51`; `WH:43-50`); `/.well-known/acp.json` discovery is a MUST in `RFC-DISC:332` (not mentioned in SPEC); a merchant-hosted feed export is not an ACP surface (§7.1) |
| 6 | Native buy button needs "feed submission to OpenAI/Stripe" (`docs/SPEC.md:55-56`) | MATCH | Feed is merchant→agent push; feed host/IDs via agent onboarding (`RFC-FEED:157-160,277-284`) |
| 7 | Physical goods: "Stripe SPT with a restricted `rk_*` key" (`docs/SPEC.md:86`) | NOT IN SOURCE | ACP only defines credential `{type:"spt", token}` and handler `psp:"stripe"` (`EX:65-88,439-442`; `RFC-PH:731-753`); Stripe key rules are in `upstream/stripe/` |
| 8 | "browser checkout (`continue_url`)" (`docs/SPEC.md:87`; `docs/SPEC.md:574-575`) | OPEN QUESTION | `continue_url` field exists, "URL to continue or resume the checkout session" (`OAS:2873-2876`), no normative browser-handoff semantics; complete requires `payment_data` (`OAS:3106-3107`) |
| 9 | MCP "cart tools are aligned with the official ACP MCP binding" (`docs/SPEC.md:571-573`) | DIFFERS | Binding defines 5 checkout tools `create_checkout_session`, `get_checkout_session`, `update_checkout_session`, `complete_checkout_session`, `cancel_checkout_session` with args `meta`/`id`/`payload`; no cart tools (`MCPB:48-99`; `RPC:62-196`) |
| 10 | Digital goods: `x402` inside `_meta` via ACP MCP (`docs/SPEC.md:576-577`) | NOT IN SOURCE | ACP MCP has no x402; ACP `meta` is a tool argument, not `_meta` (`RPC:23-58`) |
| 11 | MCP over Streamable HTTP (`docs/SPEC.md:552`) | MATCH | `MCPB:23-26` |
| 12 | `/acp/*` require "Bearer key ... and/or a request signature per the ACP specification" (`docs/SPEC.md:582-584`) | DIFFERS | Bearer is REQUIRED on every request (`OAS:381-388`; `RFC-CO:63,324`); `Signature`+`Timestamp` only RECOMMENDED, algorithm/canonicalization unspecified (`RFC-CO:38,69-70,325`; `RFC-DISC:366`). Signature cannot replace Bearer |
| 13 | "Anonymous requests are rejected with `401`" (`docs/SPEC.md:584`) | NOT IN SOURCE | `OAS` lists no 401 (generic `4XX`); `MCPB:197-201` assumes 401/403 may occur. Compatible |
| 14 | `max_open_sessions_per_actor` 5, idle TTL 15 min (`docs/SPEC.md:588-589`) | NOT IN SOURCE | ACP offers `expires_at` (`OAS:2869-2872`) and status `expired` (`OAS:2794`); a quota rejection shape is undefined (could use `MessageError` `rate_limited` `OAS:1876` or `Error`) |
| 15 | Merchant profile "included in the ACP product feed export and in checkout responses" (`docs/SPEC.md:590-594`) | DIFFERS (partial) | Checkout: `links[]` `terms_of_use`/`privacy_policy`/`return_policy` (`OAS:1952-1977`), support via `Order.support.email` (`OAS:2140-2157`). Feed: `seller.name`, `seller.links[]` (`FJS:190-217`). No field anywhere for `legal_name`, `return_window_days`, `shipping_countries` (feed has single `target_country` per feed `FJS:501-505`) |
| 16 | On Stripe `requires_action`: "ACP: the standard escalation/action response per the `2026-04-17` schema" (`docs/SPEC.md:618-621`) | OPEN QUESTION | The only specified flow is `status: authentication_required` + `authentication_metadata`, then `complete` with `authentication_result`; missing → 4XX `requires_3ds` (`RFC-CO:158-164,339`; `EX:983-1194`). `requires_escalation` exists with no semantics (`OAS:2786`). See §4.3 |
| 17 | Stripe `payment_method_data[shared_payment_granted_token]` (`docs/SPEC.md:613-615`; `docs/SPEC.md:797-800`) | NOT IN SOURCE (ACP) | Not in `upstream/acp/`; documented in `upstream/stripe/shared-payment-tokens-seller.md` |
| 18 | Platform notification delivery "guaranteed" via `webhook_outbox` (`docs/SPEC.md:640-644`) | DIFFERS (partial) | ACP requires emitting `order_create`/`order_update` with full Order to the platform receiver, signed `Merchant-Signature` HMAC-SHA256 (`RFC-CO:51`; `WH:8-13,39-41`). Retry policy, receiver URL and secret distribution: NOT IN SOURCE. SPEC config has no ACP webhook URL/secret (`docs/SPEC.md:728-731`) |
| 19 | `orders.status` ∈ `processing|shipped|delivered|canceled|refunded` (`docs/SPEC.md:308`) | DIFFERS | `Order.status`: `created`, `confirmed`, `manual_review`, `processing`, `shipped`, `completed`, `canceled` (`OAS:2189`); refunds are `adjustments[type=refund]` + `totals[type=amount_refunded]` (`OAS:2437,2215`) |
| 20 | `webhook_outbox.event_type` ∈ `order.created|order.updated|order.shipped|order.refunded` (`docs/SPEC.md:319`) | DIFFERS | `WebhookEvent.type`: `order_create`, `order_update` (`WH:227`); shipping/refund are `order_update` with updated Order |
| 21 | `checkout_sessions.selected_fulfillment_id` singular (`docs/SPEC.md:270`) | DIFFERS | `selected_fulfillment_options[]` `{type, option_id, item_ids}` (`OAS:1680-1711,2831-2835`; `RFC-CO:784`) |
| 22 | `idempotency_keys` 24 h TTL (`docs/SPEC.md:337,340`) | MATCH | "at least 24 hours" (`RFC-CO:306`) |
| 23 | `idempotency_keys` PRIMARY KEY `(scope, idem_key)` with separate `endpoint` column (`docs/SPEC.md:330-342`) | DIFFERS unless `scope` includes endpoint | Keys MUST be scoped to identity + endpoint path; same key on different endpoints is independent (`RFC-CO:240`; `OAS:414`). Also 5xx MUST NOT be stored (`RFC-CO:301`); `request_hash` must implement §1.3 equivalence (`RFC-CO:253-262`) |
| 24 | `offers.availability` ∈ `in_stock|out_of_stock|preorder|backorder` (`docs/SPEC.md:209`) | MATCH | Subset of feed known statuses (`FJS:62`); checkout uses `pre_order` (`OAS:1331`) |
| 25 | Config `feed_export_path: "/_agentgate/feeds/acp.ndjson.gz"` + `feed_read_token_env` (`docs/SPEC.md:730-731`) | DIFFERS | ACP 2026-04-17 offline format is `metadata.json` + `products.jsonl`, no gzip, no merchant-hosted pull endpoint; "Agents MUST NOT call Product Feed API endpoints on merchants" (`RFC-FEED:159-160,226-235`) |
| 26 | Config `allowed_keys_env` Bearer keys (`docs/SPEC.md:729`) | MATCH | `OAS:375-388` |
| 27 | Serving `/acp/*` (`docs/SPEC.md:104`) | MATCH (conditional) | Base path is free; advertise it as `api_base_url` in `/.well-known/acp.json` (`JS:3702-3705`) |
| 28 | Cart-recalculation error before Stripe on total mismatch (`docs/SPEC.md:608-612`) | NOT IN SOURCE | No dedicated code; candidates: `MessageWarning` `price_change` (`OAS:1779`) in a 2xx session, or `Error` `processing_error` |
| 29 | Phase 0 frozen inputs "ACP ... product feed schema, the MCP binding" (`docs/SPEC.md:797-798`) | MATCH | `FJS`, `FOAS`, `MCPB`, `RPC` present |
| 30 | `checkout_sessions.internal_state` values (`docs/SPEC.md:262`) | NOT IN SOURCE (internal) | Must be mapped onto the 11-value ACP `status` enum (`OAS:2783-2794`) |

---

## 12. OPEN QUESTION index

1. Checkout `Signature` semantics/algorithm/canonicalization/key distribution (§2; `OAS:430` vs `RFC-CO:38`).
2. Request `Item` has no `quantity` (§3.4; `OAS:994-1005` vs `RFC-CO:174`, `CL:164-170`).
3. Semantics of `incomplete`, `requires_escalation`, `pending_approval`, `complete_in_progress`, `in_progress`, `expired`; no transition table (§3.2).
4. PSP redirect-style 3DS (Stripe `requires_action`) representation (§4.3).
5. Declined payment: 2xx session + `MessageError` vs `Error` (§4.3; `EX:1364-1479` vs `EXMCP:406-418`).
6. SPT token prefix `spt_` vs `vt_` (§4.2, §10).
7. Stale inline examples: `items`, `payment_data{token,provider}`, nested `selected_fulfillment_options` (§3.6, §3.10, §4.2).
8. Webhook receiver URL, shared-secret distribution, retry policy (§6.2).
9. `"feeds"` discovery service vs closed `services` enum (§7.1).
10. Feed `availability.available` for `preorder`/`backorder`; `Product.id` when `parent_group_id` is NULL (§7.3).
11. MCP `tools/call` result envelope and error style vs MCP SDK; optional `meta.idempotency_key` (§8).
12. Delegate payment implementer (`RFC-DP:7` vs `MCPB:245-249`, `RFC-PH:422-427`) (§10).
13. API-Version example values `2026-01-16`/`2026-01-15` in OAS/RFC vs release `2026-04-17` (§1.1).
