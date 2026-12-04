# Digest: Stripe (SPT, PaymentIntents, Refunds) + WooCommerce (REST v3, Store API)

Scope: engineering digest for the AgentGate `Order-First` saga (SPEC §5.5, §6, §8.2).
Source of truth: frozen files under `testdata/specs/upstream/` only (all fetched 2026-12-04, see
`testdata/specs/MANIFEST.lock.json:224-249`). Nothing here comes from memory; anything the frozen
files do not state is marked `OPEN QUESTION` ("not in frozen sources").

Citation format: `path:line`, paths relative to `testdata/specs/upstream/`, with two prefixes:

- `wc3/` = `woocommerce-rest-v3/source/includes/wp-api-v3/` (repo `woocommerce/woocommerce-rest-api-docs@09431ca9a114289d298fd2a5d5b604ea50f6d197`)
- `wcs/` = `woocommerce-store-api/docs/apis/store-api/` (repo `woocommerce/woocommerce@55dc0b787d80d87e4e09b8b6c2b6232c32529a4a`)

Markers: `DIFFERS FROM SPEC` = frozen source contradicts `docs/SPEC.md`; `OPEN QUESTION` = gap or ambiguity.

---

## 1. Stripe Shared Payment Tokens (seller side)

Source: `stripe/shared-payment-tokens-seller.md` (fetched from
`https://docs.stripe.com/agentic-commerce/concepts/shared-payment-tokens.md?agent-seller=seller`).

### 1.1 `Stripe-Version`

- Every SPT example sends `-H "Stripe-Version: 2026-09-30.preview"`: test helper
  (`stripe/shared-payment-tokens-seller.md:72`), PaymentIntent with SPT (`:124`), recurring PaymentIntent
  with SPT (`:138`), retrieve granted token (`:153`). The resolve example (`:178-179`) and the
  `payment_records/report_payment` example (`:305-317`) send no `Stripe-Version` header.
- The current GA API version is `2026-11-18.endive` (`stripe/api-versioning.md:5`); the API reference
  pages use `Stripe-Version: 2026-11-18.endive` (`stripe/api-payment-intents-create.md:14`,
  `stripe/api-payment-intents-retrieve.md:21`, `stripe/api-payment-intents-capture.md:21`,
  `stripe/api-payment-intents-cancel.md:21`, `stripe/api-refunds-create.md:23`).
- **DIFFERS FROM SPEC:** SPEC §6 `api_version_header: "2026-03-31.basil"` (`docs/SPEC.md`, §6, line with
  `api_version_header`). That value appears in no frozen file. The value the frozen SPT doc uses is
  **`2026-09-30.preview`**.
- `OPEN QUESTION`: the SPT doc never states that the `.preview` version is *required*; it only uses it
  in every example. Whether `payment_method_data[shared_payment_granted_token]` is accepted under the GA
  `2026-11-18.endive` version is not in frozen sources. Recommendation: pin
  `Stripe-Version: 2026-09-30.preview` for the SPT PaymentIntent create call, and make the value
  configurable.

### 1.2 Flow and prerequisites

- Flow: Customer → Agent (PaymentMethod); Agent → Stripe (issues SharedPaymentToken); Agent → Seller
  (sends SPT); Seller → Stripe (creates PaymentIntent with SPT) (`stripe/shared-payment-tokens-seller.md:51-57`).
- SPTs are granted to the seller's Stripe profile, "each with usage and expiration limits"
  (`:47`). The seller must create a Stripe profile in the Dashboard (`:63`) and accept the agentic
  commerce seller terms (`:61`).
- Availability: US, Canada and select European countries (`:5`); full list
  `AT BE BG CA CH CY CZ DE DK EE ES FI FR GB GI GR HR HU IE IT LI LT LU LV MT NL NO PL PT RO SE SI SK US`
  (`:9-42`).

### 1.3 PaymentIntent create with an SPT (the call we make)

```
POST https://api.stripe.com/v1/payment_intents
Stripe-Version: 2026-09-30.preview
amount=1000
currency=usd
payment_method_data[shared_payment_granted_token]={{SHARED_PAYMENT_TOKEN_ID}}
confirm=true
```
(`stripe/shared-payment-tokens-seller.md:122-128`). Recurring variant adds `off_session=true`
(`:136-143`).

- Param name `payment_method_data[shared_payment_granted_token]` matches SPEC §5.5 step 3 (verbatim at
  `:127`). The PaymentIntent create reference lists `payment_method_data` only as an opaque object
  (`stripe/api-payment-intents-create.md:653-654`); the `shared_payment_granted_token` sub-key is documented
  only in the SPT doc.
- On confirm, Stripe sets `payment_method` to a new PaymentMethod cloned from the customer's original
  one; "Subsequent events, such as refunds and reporting, behave as if you provided the `PaymentMethod`
  directly" (`:146`). => Refunds of SPT payments use the normal Refunds API.
- Stripe rejects `setup_future_usage` and `payment_method_options[card][setup_future_usage]` with an
  SPT (including recurring SPTs) (`:131`). `off_session` is validated against the SPT's permissions
  (`:131`). Recurring reuse requires `usage_limits.recurring_interval` to be set (`:131`).
- The agent sets `usage_limits.max_amount` "to match the total amount of the transaction" (`:81`).
  => Our `amount` must equal (or not exceed) the agent-granted `max_amount`.

### 1.4 Token object, id prefix, usage limits

- Retrieve: `GET https://api.stripe.com/v1/shared_payment/granted_tokens/{{SHARED_PAYMENT_TOKEN_ID}}`
  (`stripe/shared-payment-tokens-seller.md:150-154`); returns limited payment method info
  (`payment_method_details.card.brand`, `payment_method_details.card.last4`) and `usage_limits` (`:148`).
- Object fields shown (`:156-171`): `id`, `object` = `"shared_payment.granted_token"`, `created`,
  `deactivated_at`, `deactivated_reason`, `usage_limits` { `currency` (`"usd"`), `expires_at` (unix
  seconds, e.g. `1798937745`), `max_amount` (integer minor units, e.g. `1000`), `recurring_interval`
  (e.g. `"month"`) }.
- Resolve response (`:182-288`) additionally shows `livemode`, `shared_metadata`,
  `payment_method_details`, `usage_details.amount_captured` { `value`, `currency` } (`:272-277`), and
  `agent_details` { `name`, `network_business_profile` } (`:283-286`).
- Test helper (sandbox only), useful for `make conformance-live`:
  `POST /v1/test_helpers/shared_payment/granted_tokens` with `payment_method=pm_card_visa`,
  `usage_limits[currency]=usd`, `usage_limits[max_amount]=1000`, `usage_limits[expires_at]=1798761600`
  (`:70-76`).
- `OPEN QUESTION`: the SPT id prefix is **not in frozen sources** (only the placeholder
  `{{SHARED_PAYMENT_TOKEN_ID}}`, `:127`, `:151`). Do not validate a prefix in code; treat it as opaque.

### 1.5 Manual capture (holds) with SPT

- The SPT doc does not mention `capture_method` at all (no match in `stripe/shared-payment-tokens-seller.md`).
- Generic rules: `capture_method` enum `automatic`, `automatic_async` (default), `manual`
  (`stripe/api-payment-intents-create.md:396-406`); manual capture "Not all payment methods support this"
  (`:406`); cards support it (`stripe/place-a-hold.md:47`). An SPT-confirmed PaymentIntent uses a cloned
  card PaymentMethod (`stripe/shared-payment-tokens-seller.md:146`, credential types are card types `:290-294`).
- `OPEN QUESTION`: whether `capture_method=manual` is accepted together with
  `payment_method_data[shared_payment_granted_token]`, and whether the SPT is consumed at authorization
  (the deactivation event lists reasons "consumed, resolved, expired, or revoked", `:363`) so that a
  canceled hold cannot be retried with the same SPT — **not in frozen sources**. SPEC §5.5 step 3 already
  makes the hold conditional ("If a two-phase hold is available for SPT"); keep it behind a feature flag
  and verify in the live gate.
- `OPEN QUESTION`: whether `usage_limits.max_amount` is checked against `amount` or against the captured
  amount is not in frozen sources.

### 1.6 SPT errors

- Resolve API returns `400` when: no credential configuration for the account; SPT previously resolved;
  SPT previously used in a PaymentIntent; payment method cannot be resolved (`stripe/shared-payment-tokens-seller.md:338-343`).
  An SPT can be resolved only once (`:334`). (Resolve is the third-party-processor path; AgentGate
  uses the PaymentIntent path.)
- A revoked SPT cannot be used to create a payment (`:357`).
- `OPEN QUESTION`: error codes/HTTP status for PaymentIntent create with an expired, revoked,
  already-used, over-`max_amount` or wrong-`currency` SPT are **not in frozen sources**.

### 1.7 SPT webhook events

- Events are sent to seller and agent when: an SPT is used to accept a payment; an SPT is resolved;
  the agent revokes an SPT (`stripe/shared-payment-tokens-seller.md:353-357`).
- Only one event name is given: `shared_payment.granted_token.deactivated` — "The SPT has been
  deactivated (consumed, resolved, expired, or revoked)" (`:361-363`).
- Verify webhook signatures (`:359`); the signature scheme itself is `OPEN QUESTION` (Stripe webhook
  signing docs are not frozen).

---

## 2. Stripe PaymentIntents, Refunds, idempotency, keys, versioning

### 2.1 PaymentIntent create — params we need (`stripe/api-payment-intents-create.md`)

| Param | Rule | Cite |
|---|---|---|
| `amount` | positive integer in smallest currency unit; min $0.50 US or equivalent; up to eight digits (`99999999`) | `:384-385` |
| `currency` | three-letter ISO code **in lowercase** | `:425-426` |
| `confirm` | boolean, default `false`; with `confirm=true` any Confirm API param may be supplied | `:7`, `:408-409` |
| `capture_method` | `automatic` / `automatic_async` (default) / `manual` | `:396-406` |
| `metadata` | map of key-value pairs; empty value unsets a key | `:628-629` |
| `payment_method_data` | hash used to create a PaymentMethod | `:653-654` |
| `return_url` | redirect target after authentication; only with `confirm=true` | `:665-666` |
| `error_on_requires_action` | `true` fails the attempt if the PI would enter `requires_action`; only with `confirm=true` | `:445-446` |
| `off_session` | boolean or `one_off`/`recurring`; only with `confirm=true` | `:631-635` |
| `use_stripe_sdk` | set when confirming server-side and using Stripe.js/iOS/Android SDKs for next actions | `:704-705` |
| `confirmation_method` | `automatic` (default) / `manual` (returns to `requires_confirmation` after `next_action`s) | `:411-418` |

- Note: WooCommerce order `currency` is upper-case ISO (`wc3/_orders.md:16`, e.g. `"USD"` at
  `wc3/_orders.md:450`); Stripe requires lower-case (`stripe/api-payment-intents-create.md:426`). Convert.
- `OPEN QUESTION`: `expand[]` (e.g. `expand[]=latest_charge`) is **not in frozen sources** (no `expand`
  in any `stripe/*.md`). It is also unnecessary for the id: `latest_charge` is returned as the plain
  charge id string, e.g. `"latest_charge": "ch_1EXUPv2eZvKYlo2CStIqOmbY"`
  (`stripe/api-payment-intents-capture.md:49`), `null` before a charge exists
  (`stripe/api-payment-intents-create.md:47`). SPEC §5.5 step 4 says "with `expand[]=latest_charge` if
  needed" — it is not needed to obtain `ch_...`.

### 2.2 Statuses observed in frozen sources

| Status | Cite |
|---|---|
| `requires_payment_method` | `stripe/api-payment-intents-create.md:76`, `stripe/api-payment-intents-cancel.md:3` |
| `requires_confirmation` | `stripe/api-payment-intents-create.md:418`, `stripe/api-payment-intents-cancel.md:3` |
| `requires_action` | `stripe/api-payment-intents-create.md:446`, `stripe/api-payment-intents-cancel.md:3` |
| `requires_capture` | `stripe/api-payment-intents-capture.md:3`, `stripe/place-a-hold.md:137` |
| `processing` | `stripe/api-payment-intents-cancel.md:3` ("in rare cases" cancelable) |
| `succeeded` | `stripe/api-payment-intents-capture.md:67`, `:116` |
| `canceled` | `stripe/api-payment-intents-cancel.md:80`; expired authorization → `canceled` (`stripe/place-a-hold.md:9`) |

- `OPEN QUESTION`: the authoritative full `status` enum (PaymentIntent object page) is not frozen.
- `OPEN QUESTION`: the `next_action` shape for 3DS (`type`, `redirect_to_url.url`,
  `redirect_to_url.return_url`, `use_stripe_sdk`) is **not in frozen sources**; every example has
  `"next_action": null` (`stripe/api-payment-intents-create.md:50`, `-retrieve.md:54`, `-capture.md:52`,
  `-cancel.md:54`). The only related params are `return_url` (`-create.md:665-666`) and `use_stripe_sdk`
  (`-create.md:704-705`). SPEC §5.5 step 3 needs a "3DS2 URL in `continue_url`"; the field to read it from
  must be frozen before implementation. Also unknown: whether an SPT-backed PI can enter `requires_action`
  at all (SPT doc is silent).

### 2.3 Retrieve / Capture / Cancel

- Retrieve: `GET /v1/payment_intents/{{PAYMENT_INTENT_ID}}`; params `id` (required), `client_secret`
  (only with publishable key) (`stripe/api-payment-intents-retrieve.md:19-21`, `:88-92`).
- Capture: `POST /v1/payment_intents/{{PAYMENT_INTENT_ID}}/capture`, only when status is
  `requires_capture` (`stripe/api-payment-intents-capture.md:3`, `:19`). Uncaptured PIs are cancelled 7 days
  after creation by default (`:5`). `amount_to_capture` ≤ original amount, default full
  `amount_capturable` (`:81-82`); `final_capture` default `true`, multicapture only (`:87-88`); `metadata`
  (`:93-94`). Returns PI with `status="succeeded"`, error if not capturable or invalid amount (`:116`).
  Partial capture releases the remainder; only one capture for most payments (`stripe/place-a-hold.md:137`, `:147`).
- Authorization windows (CNP): Visa MIT 5 days* / CIT 7 days, Mastercard/Amex/Discover 7 days; *exact
  4 days 18 hours (`stripe/place-a-hold.md:17-24`). Event `payment_intent.amount_capturable_updated` on
  completion of a manual-capture PI (`stripe/place-a-hold.md:151`).
- Cancel: `POST /v1/payment_intents/{{PAYMENT_INTENT_ID}}/cancel`
  (`stripe/api-payment-intents-cancel.md:19`); allowed in `requires_payment_method`, `requires_capture`,
  `requires_confirmation`, `requires_action`, rarely `processing` (`:3`); for `requires_capture` the
  remaining `amount_capturable` is automatically refunded (`:5`); `cancellation_reason` ∈ `abandoned`,
  `duplicate`, `fraudulent`, `requested_by_customer` (`:91-97`); error if already canceled or not
  cancelable (`:101`).

### 2.4 Refunds create (`stripe/api-refunds-create.md`)

- `POST /v1/refunds` (`:21`); must specify a Charge or a PaymentIntent (`:3`): `charge` (`:62-63`) or
  `payment_intent` (`:84-85`).
- `amount` optional positive integer, minor units, up to remaining unrefunded amount (`:59-60`); partial
  refunds allowed multiple times (`:7`); `currency` lower-case (`:65-66`); `metadata` (`:76-77`);
  `reason` ∈ `duplicate`, `fraudulent`, `requested_by_customer` (`:87-92`).
- Error if already refunded or invalid identifier (`:107`, `:9`).
- Response example: `id` `re_...`, `object` `"refund"`, `charge`, `payment_intent`, `status`
  `"succeeded"` (`:30-54`). `OPEN QUESTION`: other refund `status` values are not in frozen sources.

### 2.5 Idempotency (`stripe/api-idempotent-requests.md`)

- Header `Idempotency-Key: <key>` (`:6`).
- Key length: "up to 255 characters" (`:16`). V4 UUIDs suggested; avoid sensitive data (`:16`).
  `agw_pi_{session.id}` (SPEC §5.5) fits as long as `session.id` ≤ 248 chars.
- v1: status code and body of the first request are saved once endpoint execution begins; retries return
  the saved response, **including `500` errors** (`:14`).
- v1: keys may be pruned once "at least 24 hours old"; reusing a key after pruning generates a **new
  request** (`:18`).
- Parameter mismatch: "The idempotency layer compares incoming parameters to those of the original
  request and errors if they're not the same" (`:18`).
- Not saved (safe to retry): parameter validation failures and conflicts with a concurrently executing
  request (`:20`).
- All `POST` requests accept keys; sending keys on `GET`/`DELETE` has no effect (`:22`).
- **DIFFERS FROM SPEC (design risk):** SPEC §5.5 step 5 says the `saga_reconciler` "queries the
  `PaymentIntent` state by `agw_pi_{session.id}`". The frozen source offers no lookup by idempotency key:
  `GET` ignores keys (`:22`), and re-`POST`ing the same key replays only within the ≥24 h retention and
  otherwise creates a **new** PaymentIntent (`:18`) — a double-charge risk for a reconciler that runs
  late. Persist `pi_...` in SQLite immediately after the create response and reconcile via
  `GET /v1/payment_intents/{id}`; never re-POST create from the reconciler after the retention window.
  A replayed `500` (`:14`) must be treated as "unknown outcome", not "failed".
- `OPEN QUESTION`: listing/searching PaymentIntents by `metadata` (fallback when the `pi_` id was lost)
  is not in frozen sources.

### 2.6 Restricted keys (`stripe/restricted-api-keys.md`)

- Prefix: "A RAK starts with `rk_live_` or `rk_test_`" (`:9`); secret keys are `sk_` (`:19`).
- Permissions per resource: **None**, **Read**, **Write** (`:9`, `:36`); Write implies Read (`:64`, `:139`).
  GET = read, POST/DELETE = write (`:66-70`).
- Permission name for PaymentIntents: `PaymentIntent.create(...)` → **Payment Intents: Write** (`:129`).
  SPEC writes `PaymentIntents: write`; the Dashboard label is "Payment Intents" (cosmetic, docs only).
- Missing permission → permission error (`:5`), visible as `403 ERR` in request logs (`:82`); the error
  body names the permission to add (`:88`).
- `OPEN QUESTION`: the exact permission name for Refunds write is **not in frozen sources** (only the
  pattern "Resource: Write"). Also unknown: which permission covers `GET /v1/shared_payment/granted_tokens/{id}`,
  and whether confirming with `payment_method_data` additionally needs PaymentMethods write. Determine via
  the sandbox request-log procedure (`:57-88`) in the live gate.

### 2.7 API versioning (`stripe/api-versioning.md`)

- Since `2024-09-30.acacia`: monthly releases with no breaking changes; twice-yearly major releases start
  with a breaking version (`:3`).
- Current version: `2026-11-18.endive` (`:5`).
- Requests use the account default version unless overridden with the `Stripe-Version` header (`:7`).
- Webhook events use the version set at endpoint creation, otherwise the account default (`:9`, `:22`).
  => Create the AgentGate webhook endpoint with an explicit version equal to the pinned header.
- `stripe-go` is pinned to the API version current at its release (`:55`) — relevant only if the SDK is
  used instead of a raw HTTP client.

---

## 3. WooCommerce REST API v3

### 3.1 Basics

- Base path `/wp-json/wc/v3/...` (e.g. `wc3/_authentication.md:167`); v3 requires WC 3.5+ / WP 4.4+
  (`wc3/_introduction.md:11`, `:25-28`) and pretty permalinks (`:29`). HTTP or HTTPS, HTTPS recommended (`:30`).
- Errors: JSON `{ "code", "message", "data": { "status" } }` (`wc3/_introduction.md:105-129`); `400`,
  `401` (auth/permission), `404`, `500` (`:98-103`). A read-only API key receives HTTP 401 on writes
  (`wc3/_order-refunds.md:472`).
- Pagination: default 10 per page, `per_page`, `page` (1-based), `offset` (`wc3/_introduction.md:137-149`);
  totals in `X-WP-Total` / `X-WP-TotalPages` (`:151`); `Link` header with `rel="next"`/`rel="last"` (`:155-159`).

### 3.2 Authentication (`wc3/_authentication.md`)

- Keys are per WordPress user, access level _Read_ / _Write_ / _Read/Write_ (`:17-19`); key stops
  working if the user is deleted (`:27`). Example key formats `ck_xxxxxxxxxxxxxxxx` /
  `cs_xxxxxxxxxxxxxxxx` (`:142-143`).
- **Over HTTPS:** HTTP Basic Auth, consumer key = username, consumer secret = password (`:160-169`).
  If the server does not parse the `Authorization` header ("Consumer key is missing"), pass
  `consumer_key` / `consumer_secret` as query-string params (`:227-233`).
- **Over HTTP:** OAuth 1.0a "one-legged" (`:295-297`). Required params `oauth_consumer_key`,
  `oauth_timestamp`, `oauth_nonce`, `oauth_signature`, `oauth_signature_method`; omit `oauth_version`
  (`:365`). HMAC-SHA1 or HMAC-SHA256 only (`:357`); key = consumer secret followed by `&` (`:353`);
  base string = `METHOD&enc(URL)&enc(params)` (`:337-349`); timestamps outside a 15-minute window are
  rejected (`:367`); body is not signed (`:369`); use the store URL from the index (`:368`).
- Recommendation (not from source): AgentGate should require HTTPS + Basic Auth and refuse plain HTTP.

### 3.3 Orders (`wc3/_orders.md`)

Endpoints: create `POST /wp-json/wc/v3/orders` (`:173-174`); retrieve `GET /wp-json/wc/v3/orders/<id>`
(`:612-613`, param `dp` `:813`); list `GET /wp-json/wc/v3/orders` (`:823-824`); update
`PUT /wp-json/wc/v3/orders/<id>` (`:1221-1222`); delete `DELETE .../orders/<id>` with `force` (`:1453-1454`,
`:1661`); batch `POST .../orders/batch`, max 100 objects by default (`:1668`, `:1675-1676`).

Fields we need:

| Field | Type / rule | Cite |
|---|---|---|
| `status` | `pending`, `processing`, `on-hold`, `completed`, `cancelled`, `refunded`, `failed`, `trash`; default `pending` | `:15` |
| `currency` | ISO code (upper case list); default `USD` | `:16` |
| `total` | string, **read-only** grand total | `:26` |
| `set_paid` | boolean, **write-only**, default `false`; `true` sets status to processing **and reduces stock** | `:50` |
| `transaction_id` | string "Unique transaction ID." | `:37` |
| `payment_method` / `payment_method_title` | string gateway ID / title | `:35-36` |
| `meta_data` | array of { `id` (read-only int), `key` string, `value` string } | `:43`, `:86-88` |
| `line_items[]` | `product_id` int, `variation_id` int, `quantity` int, `subtotal`/`total` strings (writable), `sku`/`price` read-only | `:94-107` |
| `shipping_lines[]` | `method_title`, `method_id`, `total` (string) | `:126-132` |
| `coupon_lines[]` | `code` | `:151-155` |
| `billing` | `first_name`, `last_name`, `company`, `address_1`, `address_2`, `city`, `state`, `postcode`, `country` (ISO 3166-1 alpha-2), `email`, `phone` | `:56-66` |
| `shipping` | same as billing without `email`/`phone` | `:72-80` |
| `created_via` | string; settable **only at creation**, immutable afterward | `:13` |
| `customer_id` | 0 for guests (default) | `:29` |
| `date_paid` | read-only | `:38` |

- Example create (`:181-228`): `payment_method`, `payment_method_title`, `set_paid`, `billing`,
  `shipping`, `line_items` with `product_id`/`variation_id`/`quantity`, `shipping_lines` with
  `"total": "10.00"`. Response shows computed `"total": "29.35"`, `"cart_tax": "1.35"`,
  `"created_via": "rest-api"`, `"transaction_id": ""` (`:443-493`).
- Underscore-prefixed meta is returned in responses: `"key": "_download_permissions_granted"` (`:499-505`).
- Spelling: WooCommerce `cancelled` (`:15`) vs Stripe `canceled` (`stripe/api-payment-intents-cancel.md:80`).
- Money format: decimal strings (`"29.35"`), decimals controlled by `dp` (list default `2`, `:1210`;
  retrieve `dp` string, no default stated, `:813`). Store API uses minor-unit strings (§4.4) — convert
  with `currency_minor_unit`.
- SPEC §5.5 step 1 (`status: pending`, `set_paid: false`) matches defaults (`:15`, `:50`).
- `OPEN QUESTION`: when step 4 sets `status: "processing"` via `PUT` **without** `set_paid`, whether
  stock is reduced and `date_paid` is set is not in frozen sources (only `set_paid` documents stock
  reduction, `:50`). Consider `set_paid: true` in the step-4 `PUT` and verify in the live gate.
- `OPEN QUESTION`: whether `total` is recalculated on create from product prices + `shipping_lines` +
  `coupon_lines` + taxes, and whether `line_items[].total` overrides product price, is not stated
  (example output `:455-461` implies computed totals). This determines whether Store-API and REST-v3
  totals can drift (SPEC step 2).
- `OPEN QUESTION`: whether creating a `pending` order via REST reserves or reduces stock is not in frozen sources.

**List filters — can we search by meta key/value? NO.** The list endpoint's documented parameters
(`:1187-1211`) are: `context`, `page`, `per_page`, `search`, `after`, `before`, `modified_after`,
`modified_before`, `dates_are_gmt`, `exclude`, `include`, `offset`, `order`, `orderby` (`date`,
`modified`, `id`, `include`, `title`, `slug`), `parent`, `parent_exclude`, `status` (array incl. `any`),
`customer`, `product`, `dp`, `created_via` (comma-separated list, e.g. `checkout`, `store-api`). There is
no `meta_key` / `meta_value` / `meta_query` parameter in any frozen WooCommerce file.

- **DIFFERS FROM SPEC:** SPEC §5.5 step 1 "looks up a WooCommerce order by the unique meta field
  `_agentgate_session_id == session.id`". REST v3 has no documented meta filter.
- Closest available filters: `created_via` (set once at create, `:13`, filter `:1211`) to narrow to
  AgentGate orders; `after`/`modified_after` with `dates_are_gmt` (`:1195-1199`) to narrow to the session
  window; `status=pending` (`:1207`); `product` (`:1209`); `search` (`:1194`) — `OPEN QUESTION`: which
  fields `search` matches is not specified. Then match `meta_data[].key == "_agentgate_session_id"`
  client-side. Better: persist `upstream_order_id` before/after create and treat lookup as a fallback.
- `OPEN QUESTION`: whether `created_via` accepts an arbitrary value such as `agentgate` on create is
  not specified (only examples `checkout`, `store-api`, `rest-api`).

### 3.4 Order refunds (`wc3/_order-refunds.md`)

- `POST /wp-json/wc/v3/orders/<id>/refunds` (`:106-107`).
- Fields: `amount` string, optional, takes precedence over line-item totals (`:12`); `reason` string
  (`:13`); `refunded_by` (`:14`); `refunded_payment` boolean read-only — whether the payment was refunded
  via the API (`:15`); `meta_data` (`:16`); `line_items` (`:17`); `shipping_lines`, `fee_lines`
  (`:19-20`); **`api_refund` boolean, write-only, default `true`** — "the payment gateway API is used to
  generate the refund" (`:21`); **`api_restock` boolean, write-only, default `true`** (`:22`);
  `compute_totals` (WC 11.1.0+) (`:23`, `:268-334`).
- Classic `line_items[]`: `id` (order line item id), `refund_total` number (excl. tax), `refund_tax[]`
  { `id` tax rate id, `refund_total` } (`:253-266`).
- With `compute_totals`: line items need `id` + `quantity`; `amount` must be ≥ computed line total and
  ≤ remaining refundable (`:313-318`). Errors: `woocommerce_rest_invalid_quantity` 400,
  `woocommerce_rest_duplicate_line_item` 400, `woocommerce_rest_duplicate_tax_id` 400,
  `woocommerce_rest_invalid_refund_amount` 400, `woocommerce_rest_quantity_exceeds_refundable` 422,
  `woocommerce_rest_refund_total_exceeds_remaining` 422, `woocommerce_rest_refund_exceeds_remaining` 422
  (`:322-330`). Stores below 11.1.0 silently ignore `compute_totals` and create a `0.00` refund for
  quantity-only requests (`:333`); probe via `OPTIONS` or `POST .../refunds/preview` → `rest_no_route` 404 (`:333`).
- Preview: `POST /wp-json/wc/v3/orders/<id>/refunds/preview` (WC 11.1.0+) (`:338`, `:349`), response
  `subtotal`, `tax`, `total`, `max_refundable` strings (`:445-449`); errors (`:455-470`).
- Response example (`:223-250`): `"amount": "10.00"`, `"refunded_payment": false`.
- **Note on default:** because `api_refund` defaults to `true` (`:21`), *any* REST refund AgentGate or an
  admin creates will invoke the order's payment gateway. For orders charged directly by AgentGate via
  Stripe, a gateway-side refund plus an AgentGate `POST /v1/refunds` would double-refund. Send
  `api_refund: false` when AgentGate itself refunds in Stripe.
- `OPEN QUESTION`: SPEC §8.2 expects `api_refund: true` to refund in Stripe "without the `Transaction ID
  is missing` error". That error string, and which gateway (by `payment_method` id) performs the refund
  and which meta/`transaction_id` it reads (SPEC uses `_stripe_intent_id`, `_stripe_charge_captured`),
  are **not in frozen sources** (gateway plugin internals). Needs a frozen copy of the WooCommerce Stripe
  Gateway behaviour before relying on it.

### 3.5 Webhooks (`wc3/_webhooks.md`)

- Topics: `coupon.created|updated|deleted`, `customer.created|updated|deleted`,
  `order.created`, `order.updated`, `order.deleted`, `product.created|updated|deleted` (`:19-24`); custom
  `action.<hook>` topics (`:26`).
- Delivery: HTTP POST via `wp_remote_post()`, in the background via wp-cron by default (`:30`). Payload is
  JSON and, for API resources, "exactly the same as if requested via the REST API" (`:40`).
- Delivery headers (`:32-38`):
  - `X-WC-Webhook-Source`: e.g. `http://example.com/`
  - `X-WC-Webhook-Topic`: e.g. `order.updated`
  - `X-WC-Webhook-Resource`: e.g. `order`
  - `X-WC-Webhook-Event`: e.g. `updated`
  - `X-WC-Webhook-Signature`: "a base64 encoded HMAC-SHA256 hash of the payload"
  - `X-WC-Webhook-ID`: webhook's post ID
  - `X-WC-Webhook-Delivery-ID`: delivery log ID (a comment)
- **Signature algorithm:** `X-WC-Webhook-Signature = base64( HMAC-SHA256( key = webhook secret,
  message = raw request body ) )` — secret "used to generate a HMAC-SHA256 hash of the request body"
  (`:12`), header value base64 (`:36`). Verify over the raw body bytes before JSON parsing; compare in
  constant time (implementation note).
- `secret`: described as optional (`:12`) but marked write-only + mandatory in the property table,
  defaulting to "a MD5 hash from the current user's ID|username if not provided" (`:70`). `OPEN QUESTION`
  (contradiction): always set an explicit high-entropy secret.
- Status `active` / `paused` / `disabled` (`:9`, `:64`); after 5 consecutive non-2xx deliveries the
  webhook is disabled and must be re-enabled via the REST API (`:50`).
- Create: `POST /wp-json/wc/v3/webhooks` with `name`, `topic`, `delivery_url` (`:84-96`).
- `OPEN QUESTION`: no timestamp/nonce header exists among the documented headers (`:32-38`) → no
  built-in replay protection; dedupe on `X-WC-Webhook-Delivery-ID` (`:38`). Retry policy (beyond
  disabling) and any non-JSON ping delivery on webhook creation are not in frozen sources — the handler
  should answer 2xx to an unparseable but correctly signed body rather than accumulate failures.

### 3.6 Products & variations (offer building)

Products `wc3/_products.md` (`GET /wp-json/wc/v3/products` `:1138-1139`):

| Field | Rule | Cite |
|---|---|---|
| `id` | int, read-only | `:9` |
| `name` / `slug` | string | `:10-11` |
| `permalink` | product URL, read-only | `:12` |
| `type` | `simple`, `grouped`, `external`, `variable`; default `simple` | `:17` |
| `status` | `draft`, `pending`, `private`, `publish` | `:18` |
| `catalog_visibility` | `visible`, `catalog`, `search`, `hidden` | `:20` |
| `description` / `short_description` | string (HTML) | `:21-22` |
| `sku` | string | `:23` |
| `global_unique_id` | "GTIN, UPC, EAN or ISBN" | `:24` |
| `price` | string, read-only, current price | `:25` |
| `regular_price` / `sale_price` | string | `:26-27` |
| `on_sale` / `purchasable` | boolean, read-only | `:33-34` |
| `virtual` / `downloadable` | boolean, default `false` | `:36-37` |
| `manage_stock` | boolean | `:45` |
| `stock_quantity` | integer | `:46` |
| `stock_status` | `instock`, `outofstock`, `onbackorder`; default `instock` | `:47` |
| `backorders` | `no`, `notify`, `yes` | `:48` |
| `categories` | [{ `id`, `name`, `slug` }] | `:66`, `:97-99` |
| `tags` / `brands` | [{ `id`, `name`, `slug` }] | `:67-68`, `:105-107`, `:126-128` |
| `images` | [{ `id`, `src`, `name`, `alt`, dates }] | `:69`, `:113-120` |
| `attributes` | [{ `id`, `name`, `position`, `visible`, `variation`, `options[]` }] | `:70`, `:135-140` |
| `default_attributes` | [{ `id`, `name`, `option` }] | `:71`, `:146-148` |
| `variations` | array of variation IDs, read-only | `:72` |
| `meta_data` | [{ `id`, `key`, `value` }] | `:75`, `:154-156` |

Product list filters (`:1475-1514`) include `search`, `search_fields` (`name`, `sku`,
`global_unique_id`, `description`, `short_description`) (`:1481`), `modified_after` (`:1484`),
`include` (`:1488`), `status` (`:1495`), `type` (`:1498`), `sku` (`:1501`), `category` (`:1503`),
`stock_status` (`:1512`), `virtual` / `downloadable` (`:1513-1514`).

Variations `wc3/_product-variations.md` (`GET /wp-json/wc/v3/products/<product_id>/variations` `:416-417`,
single `:294-295`): `id` (`:9`), `description` (`:14`), `permalink` (`:15`, example with
`?attribute_pa_color=black` at `wc3/_product-variations.md:336`), `sku` (`:16`), `global_unique_id`
(`:17`), `price` read-only / `regular_price` / `sale_price` (`:18-20`), `status` (`:26`), `purchasable`
(`:27`), `virtual` / `downloadable` (`:28-29`), `manage_stock` boolean **or `parent`** (`:35`),
`stock_quantity` (`:36`), `stock_status` (`:37`), `image` — a single object (`:45`, `:70-77`),
`attributes` [{ `id`, `name`, `option` }] (`:46`, `:83-85`), `meta_data` (`:48`). Variations have **no**
`name`, `type`, `short_description`, `categories` or `images[]` fields (`:9-48`) → inherit from the parent
product. List filters (`:611-638`) include `sku`, `stock_status`, `include`, `status`.

---

## 4. WooCommerce Store API

### 4.1 General (`wcs/README.md`)

- Unauthenticated, customer-facing (`:11`, `:28`). WooCommerce REST API keys do **not** authenticate
  Store API requests; since WC 11.3.1 such a request is not run as the key's user — use the session cookie
  or `Cart-Token` (`:29`). Data reflects the current customer; sessions are cookie-based (`:31`).
- Namespace `wc/store/v1` under `/wp-json/`; only version `v1` (`:39`).
- Cart endpoints (`:56-65`): `GET /wc/store/v1/cart`; `POST /wc/store/v1/cart/add-item`,
  `/cart/remove-item`, `/cart/update-item`, `/cart/apply-coupon`, `/cart/remove-coupon`,
  `/cart/update-customer`, `/cart/select-shipping-rate`; `/wc/store/v1/cart/items` (`GET`, `POST`,
  `DELETE`), `/wc/store/v1/cart/items/:key` (`GET`, `POST`, `PUT`, `DELETE`). Checkout:
  `/wc/store/v1/checkout` (`GET`, `POST`, `PUT`) (`:68`), `POST /wc/store/v1/checkout/:id` (`:69`).
- Pagination `per_page` default 10, max 100 (`:89`); `X-WP-Total`, `X-WP-TotalPages`, `Link` (`:99-103`).
- Status codes: `200`, `201`, `204`, `400`, `403`, `404`, `405`, `409` (conflict, may return current
  state), `500` (`:118-128`).

### 4.2 `Cart-Token` (`wcs/cart-tokens.md`)

- Alternative to cookie sessions for headless carts; "When using a `Cart-Token` a Nonce Token is not
  required" (`:8`).
- Obtained from the `Cart-Token` response header of successful `/cart` requests (quickest:
  `GET /wp-json/wc/store/v1/cart`) (`:12`, `:14`). Error responses caused by a cart session loading failure
  carry neither `Cart-Token` nor `Cart-Hash` (`:12`).
- Sent as request header `Cart-Token: <token>`; identifies the cart for Cart and Checkout endpoints
  (`:12`, `:18`, `:23`, `:26`).
- The Store API `Nonce` and `Cart-Token` headers only work on Store API routes (`wcs/README.md:224`).
- `OPEN QUESTION`: token format, lifetime/expiry, whether it rotates per response, and the semantics of
  the `Cart-Hash` header are **not in frozen sources**. Store the latest `Cart-Token` returned per
  session and treat a missing header on error as "session load failure".

### 4.3 `Nonce` (`wcs/nonce-tokens.md`)

- Required for `POST` to `/cart` endpoints and **all** requests to `/checkout` endpoints, unless using
  Cart Tokens (`:11`; also `wcs/resources-endpoints/cart.md:5`, `wcs/resources-endpoints/checkout.md:5`).
- Request header named `Nonce` (`:15`); a successful response returns an updated `Nonce` header that must
  be stored and used next (`:23`).
- Nonces can only be created server-side with `wp_create_nonce( 'wc_store_api' )`; "There is no other
  mechanism in place for creating nonces" (`:27-33`). => A headless gateway cannot mint nonces; use
  `Cart-Token`.
- Dev-only bypass filter `woocommerce_store_api_disable_nonce_check` (`:83-88`); must not be relied on.

### 4.4 Cart response, totals, shipping rates (`wcs/resources-endpoints/cart.md`)

- All `/cart` endpoints return the same full cart object (`:23`); all `POST` endpoints need Nonce or
  Cart-Token and return the full cart (`:5`).
- Cart-level `totals` (`:185-210`): `total_items`, `total_items_tax`, `total_fees`, `total_fees_tax`,
  `total_discount`, `total_discount_tax`, `total_shipping`, `total_shipping_tax`, `total_price`,
  `total_tax`, `tax_lines[]` { `name`, `price`, `rate` }, `currency_code`, `currency_symbol`,
  `currency_minor_unit` (e.g. `2`), `currency_decimal_separator`, `currency_thousand_separator`,
  `currency_prefix`, `currency_suffix`.
- Money values are **strings in minor units**: e.g. `"total_price": "8256"` with `"currency_minor_unit": 2`
  (`:194`, `:205`); explicitly, `expected_total` "is a string in the smallest unit of the store currency
  (e.g. cents), matching the cart `totals.total_price` format" (`wcs/resources-endpoints/checkout.md:162`).
- Item level: `prices` { `price`, `regular_price`, `sale_price`, `price_range`, currency fields,
  `raw_prices` { `precision` (6), `price`, ... } } (`:63-81`); `totals` { `line_subtotal`,
  `line_subtotal_tax`, `line_total`, `line_total_tax`, currency fields } (`:82-94`); item `key` (`:31`),
  `id` (`:33`), `quantity` (`:34`), `quantity_limits` (`:35-40`), `sku` (`:44`), `variation` (`:61`).
- Shipping (`:236-339`): `needs_payment`, `needs_shipping`, `has_calculated_shipping`; `shipping_rates[]`
  is a list of packages { `package_id`, `name`, `destination` {address}, `items[]` { `key`, `name`,
  `quantity` }, `shipping_rates[]` { `rate_id` (e.g. `"flat_rate:10"`), `name`, `description`,
  `delivery_time`, `price` (minor units string), `taxes`, `instance_id`, `method_id`, `meta_data[]`,
  `selected` (bool), currency fields } }.
- Also: `coupons[]` (`:167-183`), `fees` (`:184`), `shipping_address` / `billing_address` (`:211-235`),
  `items_count`, `errors`, `payment_methods` (`:340-345`).
- `OPEN QUESTION` (rounding): the example's components do not sum to `total_price`
  (7300 + 730 − 1095 − 110 + 1300 + 130 = 8255 vs `"total_price": "8256"`, `:186-194`). Never recompute
  `total_price` from components; compare only `total_price`. Whether REST v3 `orders.total` for the same
  basket always rounds identically to Store API `total_price` is not in frozen sources — this is exactly
  the SPEC §5.5 step 2 "mismatch of even 1 minor unit" risk.
- Errors: `{ code, message, data: { status } }`, e.g. `woocommerce_rest_cart_invalid_product` 400
  (`:349-360`); 409 conflicts (e.g. `woocommerce_rest_cart_invalid_key`) include the current cart in
  `data.cart` (`:363-374`).

Cart mutations:

- `POST /cart/add-item`: `id` (product or variation ID), `quantity`, `variation` [{ `attribute`, `value` }]
  (`:385-392`); global attributes use `pa_` slug, product attributes use name or `attribute_...` slug,
  case-sensitive (`:411-420`). `OPEN QUESTION`: `variation` is marked Required "Yes" (`:392`) but the
  examples omit it for simple products (`:395`, `:464-467`).
- Batch: `POST /wc/store/v1/batch` with `requests[]` { `path`, `method`, `cache`, `body`, `headers` }
  (`:451-485`); a failed cart session load in a batch returns `500 woocommerce_rest_unknown_server_error`
  for that and later cart subrequests, without `Cart-Token`/`Cart-Hash` (`:488`).
- `POST /cart/remove-item` `key` (`:497-502`); `POST /cart/update-item` `key`, `quantity` (`:517-523`);
  `POST /cart/apply-coupon/` / `remove-coupon/` `code` (`:538-563`).
- `POST /cart/update-customer`: `billing_address.{first_name,last_name,address_1,address_2,city,state,postcode,country,email,phone}`,
  `shipping_address.{first_name,last_name,address_1,address_2,city,state,postcode,country}` (`:578-602`);
  JSON body; only included fields update, except that if the cart does not need shipping and
  `shipping_address` is omitted, shipping is set to billing (`:604`).
- `POST /cart/select-shipping-rate`: `package_id` (integer), `rate_id` (string) (`:640-646`).

### 4.5 Checkout — avoid

- `GET /wc/store/v1/checkout` "includes a draft order (created from the current cart)"
  (`wcs/resources-endpoints/checkout.md:9`), example `"status": "checkout-draft"` (`:26`).
- `PUT /wc/store/v1/checkout?__experimental_calc_totals=true` persists `additional_fields`,
  `payment_method`, `order_notes` (`:68-77`).
- `POST /wc/store/v1/checkout` "attempts payment and returns the result" with required
  `billing_address`, `shipping_address`, `payment_method`, optional `payment_data`, `expected_total`
  (`:145-160`). `expected_total` mismatch → `409` `woocommerce_rest_checkout_total_mismatch` with the
  refreshed cart (`:162`). Response has `order_id`, `status`, `order_key`, `payment_result`
  { `payment_status`, `payment_details`, `redirect_url` } (`:211-247`).
- `POST /wc/store/v1/checkout/{ORDER_ID}` pays an existing order with `key`, `billing_email`,
  addresses, `payment_method`, `payment_data` (`wcs/resources-endpoints/checkout-order.md:12-23`).
- Recommendation: AgentGate should **not** call any `/checkout` route. Even `GET` creates a
  `checkout-draft` order (`checkout.md:9`, `:26`) and `POST` processes payment through WooCommerce's own
  gateway (`:145-146`), which would conflict with the SPEC `Order-First` saga (order via REST v3, charge
  via Stripe directly). Use Store API only for `cart*` pricing/shipping quotes. (Design inference, not a
  source statement.)

### 4.6 Rate limiting

- `OPEN QUESTION`: **not in frozen sources.** The frozen file
  `woocommerce-store-api/plugins/woocommerce/src/StoreApi/docs/rate-limiting.md:1` contains only a pointer
  ("The docs for this file have been moved here", to `docs/apis/store-api/rate-limiting.md` on `trunk`).
  The moved document was not frozen. Phase 0 must freeze it before AgentGate depends on Store API
  rate-limit headers or defaults. Until then, treat `429` (not in the README status table,
  `wcs/README.md:118-128`) as possible and back off.

---

## 5. Consolidated DIFFERS FROM SPEC / OPEN QUESTION list

DIFFERS FROM SPEC

1. `Stripe-Version`: SPEC `2026-03-31.basil` → the frozen SPT doc uses **`2026-09-30.preview`**
   (`stripe/shared-payment-tokens-seller.md:72,124,138,153`); GA current is `2026-11-18.endive`
   (`stripe/api-versioning.md:5`).
2. Order lookup by meta `_agentgate_session_id`: REST v3 list has **no meta filter**
   (`wc3/_orders.md:1187-1211`); use `created_via` / date / status filters + client-side `meta_data` match.
3. Reconciler "queries PaymentIntent by `agw_pi_{session.id}`": impossible by GET (`stripe/api-idempotent-requests.md:22`);
   re-POST after ≥24 h key pruning creates a new PaymentIntent (`:18`). Persist `pi_...` id instead.

OPEN QUESTION

1. Whether SPT works under GA version `2026-11-18.endive` (only `.preview` shown).
2. SPT id prefix (not in frozen sources).
3. `capture_method=manual` with SPT; SPT consumed at authorization or capture.
4. `max_amount` checked against `amount` vs captured amount.
5. PaymentIntent errors for expired/revoked/used/over-limit SPT.
6. Stripe webhook signature scheme (not frozen); SPT events other than `shared_payment.granted_token.deactivated`.
7. `expand[]` param (not frozen; not needed for `latest_charge` id).
8. Full PaymentIntent `status` enum and `next_action` shape (`redirect_to_url` / `use_stripe_sdk`); whether SPT PIs can reach `requires_action`.
9. Refund `status` values other than `succeeded`.
10. Listing/searching PaymentIntents by metadata.
11. Restricted-key permission name for Refunds write; permissions for SPT retrieve and `payment_method_data`.
12. WooCommerce: stock reduction / `date_paid` when setting `processing` via PUT without `set_paid`.
13. WooCommerce: REST v3 order total computation vs Store API `total_price` rounding (cart example itself is off by 1).
14. WooCommerce: stock reservation on `pending` REST order creation.
15. WooCommerce order `search` semantics; arbitrary `created_via` values.
16. WooCommerce `api_refund: true` behaviour, gateway selection, the "Transaction ID is missing" error and `_stripe_*` meta keys (gateway plugin internals, not frozen); note `api_refund` defaults to `true`.
17. WooCommerce webhook `secret` optional vs mandatory/default-MD5 contradiction; no replay protection; retry policy; ping deliveries.
18. Store API `Cart-Token` format/lifetime/rotation and `Cart-Hash` semantics.
19. Store API `add-item` `variation` marked required but omitted in examples.
20. Store API rate limiting (frozen file is only a pointer).
