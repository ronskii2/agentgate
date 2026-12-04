# UCP engineering digest — business (merchant) side

Source: frozen files under `testdata/specs/upstream/ucp/` (repo
`Universal-Commerce-Protocol/ucp`, commit `87dd4b1fcff9105d68173120897237fa784c74ef`,
pinned in `testdata/specs/MANIFEST.lock.json`). All citations below are
`path:line` relative to `testdata/specs/upstream/ucp/`; a bare `:line` refers to the
file most recently cited in the same paragraph, list item or table (for the table in
§4.3, `source/schemas/shopping/checkout.json`). Identifiers are copied
verbatim. Nothing here comes from memory; where the sources are silent or
contradict each other the item is marked **OPEN QUESTION**.

> **OPEN QUESTION (version string).** No frozen file contains the literal
> `2026-08-25`. All docs use the template `{{ ucp_version }}` (e.g.
> `docs/specification/overview/index.md:516`), and some examples hard-code older
> dates (`2026-01-11`, `2026-01-23`: `docs/specification/overview/index.md:3498-3500`,
> `docs/specification/shopping/checkout/rest.md:216`). The format is fixed:
> `^\d{4}-\d{2}-\d{2}$` (`source/schemas/ucp.json:8-11`). That commit `87dd4b1f…`
> is tag `v2026-08-25`, and hence that we must emit `"version": "2026-08-25"`,
> cannot be verified from the frozen files. Phase 0 must record the tag→commit mapping.

---

## 1. Discovery — `/.well-known/ucp`

### 1.1 Hosting rules

- Businesses publish their profile at `/.well-known/ucp`; platforms publish at the URI
  advertised in `UCP-Agent` (`docs/specification/overview/index.md:474-476`,
  `source/schemas/profile.json:106-108`).
- Published artifacts MUST be HTTPS; profile endpoints MUST NOT redirect (3xx); MUST send
  `Cache-Control` with `public` and `max-age` ≥ 60 s and MUST NOT use `private`,
  `no-store` or `no-cache`; SHOULD send `ETag` or `Last-Modified`
  (`docs/specification/overview/index.md:1464-1470`). Profiles must not carry
  per-session config (`docs/specification/overview/index.md:1472-1475`).
- All UCP communication MUST be HTTPS (`docs/specification/overview/index.md:3304`);
  REST endpoints MUST use TLS ≥ 1.3 (`docs/specification/shopping/checkout/rest.md:76-77`,
  `docs/specification/shopping/order/rest.md:73`).

### 1.2 Document structure (`profile.json` → `ucp.json`)

Top level (`source/schemas/profile.json:88-104`):

| Field | Required | Notes |
| --- | --- | --- |
| `ucp` | yes | `ucp.json#/$defs/business_schema` for a business (`source/schemas/profile.json:106-117`) |
| `keys` | no | Array of public JWKs (RFC 7517 JWK Set). If a profile publishes signing keys they MUST be here (`source/schemas/profile.json:97-101`, `docs/specification/overview/index.md:488-491`). Additional top-level members allowed (`source/schemas/profile.json:103`). |

`ucp` member, business variant (`source/schemas/ucp.json:105-150`, `:204-241`):

| Field | Required | Type / rule |
| --- | --- | --- |
| `version` | yes | `YYYY-MM-DD` (`source/schemas/ucp.json:8-11`, `:108`). MUST be a dated release; non-date strings such as `"draft"` MUST NOT be advertised (`docs/specification/overview/index.md:3596-3598`). |
| `services` | yes (MAY be `{}`) | Object keyed by reverse-domain name → array of service entries (`source/schemas/ucp.json:122-130`, `:210`; "MUST be present even when empty" `docs/specification/overview/index.md:482-484`). |
| `payment_handlers` | yes (MAY be `{}`) | Object keyed by reverse-domain name → array of handler entries (`source/schemas/ucp.json:140-148`, `:210`). |
| `capabilities` | no | Object keyed by reverse-domain name → array of capability entries (`source/schemas/ucp.json:131-139`; optional `docs/specification/overview/index.md:484-486`). |
| `supported_versions` | no | Map older version → URI of a complete, self-contained profile for that version (`source/schemas/ucp.json:212-220`). Leaf profiles MUST NOT contain `supported_versions` (`docs/specification/overview/index.md:3531-3533`). |
| `status` | no | enum `success`, `error`, default `success` (`source/schemas/ucp.json:116-121`). |
| `map_order` | no | Preferred traversal order for `services`/`capabilities`/`payment_handlers` (`source/schemas/ucp.json:111-115`, rules `docs/specification/overview/index.md:878-906`). Business MAY use `map_order.payment_handlers` for presentation order (`docs/specification/overview/index.md:1783-1795`). |

`ucp` is open: consumers MUST ignore unrecognized members; extensions MUST NOT put data in
it (`docs/specification/overview/index.md:800-806`, `source/schemas/ucp.json:58-72`).

Reverse-domain name pattern:
`^[a-z](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9_-]*[a-z0-9_])?)+$`
(`source/schemas/common/types/reverse_domain_name.json:7`). Capability and service names
MUST follow `{reverse-domain}.{service}.{capability}` (`docs/specification/overview/index.md:52-56`).

### 1.3 Common entity fields (`ucp.json#/$defs/entity`)

`version` (required, `YYYY-MM-DD`), `spec` (uri), `schema` (uri), `id` (string),
`config` (object) — `source/schemas/ucp.json:74-103`.

### 1.4 Service entry (`service.json`)

- Each array entry = one transport binding; `version` identifies the service, not the
  transport (`source/schemas/service.json:5`, `docs/specification/overview/index.md:220-227`).
- `transport` required, enum `rest`, `mcp`, `a2a`, `embedded` (`source/schemas/service.json:13-19`);
  `endpoint` (uri) (`source/schemas/service.json:20-24`).
- Business schema: `endpoint` REQUIRED for `rest`, `mcp`, `a2a`; `embedded` takes
  `config` = `transports/embedded_config.json` (`delegate[]`, `color_scheme[]`)
  (`source/schemas/service.json:58-86`, `source/schemas/transports/embedded_config.json:7-20`).
- Service name for shopping: `dev.ucp.shopping` (`docs/specification/overview/index.md:220-222`, `:518`);
  common (locations): `dev.ucp.common` (`source/services/common/rest.openapi.json:5`).
- Endpoint resolution: OpenAPI paths are appended to `endpoint`; `endpoint` MUST be https,
  SHOULD NOT end with `/`; same for MCP JSON-RPC; for A2A it is the Agent Card URL
  (`docs/specification/overview/index.md:236-265`). Embedded is initiated via a
  `continue_url` returned by the business (`docs/specification/overview/index.md:2278`).
- Schema artifacts: REST `rest.openapi.json`, MCP `mcp.openrpc.json`, embedded
  `embedded.openrpc.json` (`docs/specification/overview/index.md:520-544`).

### 1.5 Capability entry (`capability.json`)

- Business schema: entity + `schema` REQUIRED (`source/schemas/capability.json:36-40`);
  `extends` (string or non-empty array) marks an extension
  (`source/schemas/capability.json:14-24`).
- Response schema: only `version` required (`source/schemas/capability.json:42-46`).
- Authority binding: a `schema` URL host, reversed, must equal the name or be a
  label-aligned prefix of it; https, no userinfo, ≥2 labels, no IP literals
  (`docs/specification/overview/index.md:101-131`). For `dev.ucp.*` names the schema
  must be served from `ucp.dev` (`docs/specification/overview/index.md:142-152`). Platform
  MUST NOT fetch and MUST reject entities that fail; no redirects
  (`docs/specification/overview/index.md:177-181`).
- A business selecting `ucp.version` `D` MUST declare version `D` on every `dev.ucp.*`
  service, capability and extension entry; platforms MUST reject mismatching `dev.ucp.*`
  entries (`docs/specification/overview/index.md:3711-3716`). Payment-handler versions
  are author-controlled (`docs/specification/overview/index.md:3718-3720`).

Capability names relevant to us:

| Name | Source |
| --- | --- |
| `dev.ucp.shopping.checkout` | `docs/specification/shopping/checkout/index.md:19`, `source/schemas/shopping/checkout.json:4` |
| `dev.ucp.shopping.order` | `docs/specification/shopping/order/index.md:19`, `source/schemas/shopping/order.json:4` |
| `dev.ucp.shopping.fulfillment` (extends checkout) | `docs/specification/overview/index.md:555-562`, `source/schemas/shopping/fulfillment.json` |
| `dev.ucp.shopping.discount` (extends checkout[, cart]) | `docs/specification/overview/index.md:301-310` |
| `dev.ucp.shopping.cart` | `docs/specification/overview/index.md:1359` |
| `dev.ucp.shopping.catalog.search`, `dev.ucp.shopping.catalog.lookup` | `docs/specification/shopping/catalog/index.md:33-34` |
| `dev.ucp.common.identity_linking` | `docs/specification/common/identity-linking/index.md:19` |
| `dev.ucp.common.payment.authentication` (extends checkout; 3DS) | `docs/specification/payment/extensions/authentication.md:30-36` |
| `dev.ucp.common.payment.ap2_mandate`, `dev.ucp.common.payment.split_payments` | `docs/specification/overview/index.md:1726`, `:1808` |
| `dev.ucp.shopping.buyer_consent` | `docs/specification/shopping/checkout/mcp.md:144` |

Schema URLs follow `https://ucp.dev/{{ ucp_version }}/schemas/shopping/checkout.json`,
spec URLs `https://ucp.dev/{{ ucp_version }}/specification/shopping/checkout`
(`docs/specification/overview/index.md:548-553`).

### 1.6 Payment handler entry (`payment_handler.json`)

- Base: entity + `id` REQUIRED; optional `available_instruments[]` (minItems 1) of
  `{type, constraints?}` (`source/schemas/payment_handler.json:8-27`,
  `source/schemas/common/types/available_payment_instrument.json:7-16`). Absent ⇒ every
  instrument considered available (`source/schemas/payment_handler.json:21`).
- Business schema adds nothing required (`source/schemas/payment_handler.json:35-39`);
  `spec`/`schema` optional for businesses (platform schema requires them,
  `source/schemas/payment_handler.json:29-33`).
- Instruments reference a handler by `handler_id` = handler `id`
  (`source/schemas/common/types/payment_instrument.json:17-20`).
- Handler names are reverse-domain keys (e.g. `com.google.pay`, `dev.shopify.shop_pay`)
  (`docs/specification/overview/index.md:1771-1772`); naming convention
  `{reverse-domain}.{service}.{capability}` does not apply to handlers
  (`docs/specification/overview/index.md:133-137`).
- UCP "currently [defines] no concrete handler" (`docs/specification/overview/index.md:3719-3720`).

### 1.7 Signing keys

- Location: top-level `keys[]` of the profile itself — not a separate JWKS document
  (`source/schemas/profile.json:97-101`, `docs/specification/overview/index.md:488-500`,
  `docs/specification/signatures.md:55`). `/.well-known/jwks.json` appears in the frozen
  sources only as an unrelated third-party attestation example inside `signals`
  (`docs/specification/overview/index.md:3333`).
- JWK (`source/schemas/profile.json:9-86`, `docs/specification/signatures.md:150-171`):
  required `kid`, `kty`; EC requires `crv`, `x`, `y`; OKP requires `crv`, `x`; optional
  `alg`, `use` (`sig`). If `alg` present it MUST match the curve: `ES256`↔`P-256`,
  `ES384`↔`P-384`, `EdDSA`↔`Ed25519`. Private members (`d`, `p`, `q`, `dp`, `dq`,
  `qi`, `oth`, `k`) are forbidden.
- `kid`: any stable string, except keys used for `tag="web-bot-auth"` signatures, whose
  `kid` MUST be the RFC 7638 SHA-256 thumbprint (`source/schemas/profile.json:14-17`,
  `docs/specification/signatures.md:202-209`).
- A business not doing AP2/WBA "may publish a single ES256 key in `keys[]` (the
  universal baseline)" (`docs/specification/overview/index.md:666-667`).
- Rotation: add new key, start signing, accept old ≥ 7 days, remove; rotate every 90 days
  (SHOULD) (`docs/specification/signatures.md:219-233`). A key is revoked only when absent
  from `keys[]` (`docs/specification/overview/index.md:498-500`).

### 1.8 Minimal business profile: checkout + order over REST and MCP

Shape follows `docs/specification/overview/index.md:513-637` and
`docs/specification/shopping/checkout/rest.md:30-56`. `2026-08-25` is substituted for
`{{ ucp_version }}` (see the version OPEN QUESTION). `payment_handlers` must be present;
it is left empty here because no Stripe handler exists in the sources (§10).

```json
{
  "ucp": {
    "version": "2026-08-25",
    "services": {
      "dev.ucp.shopping": [
        {
          "version": "2026-08-25",
          "spec": "https://ucp.dev/2026-08-25/specification/overview/",
          "transport": "rest",
          "endpoint": "https://shop.example.test/ucp/v1",
          "schema": "https://ucp.dev/2026-08-25/services/shopping/rest.openapi.json"
        },
        {
          "version": "2026-08-25",
          "spec": "https://ucp.dev/2026-08-25/specification/overview/",
          "transport": "mcp",
          "endpoint": "https://shop.example.test/ucp/mcp",
          "schema": "https://ucp.dev/2026-08-25/services/shopping/mcp.openrpc.json"
        }
      ]
    },
    "capabilities": {
      "dev.ucp.shopping.checkout": [
        {
          "version": "2026-08-25",
          "spec": "https://ucp.dev/2026-08-25/specification/shopping/checkout",
          "schema": "https://ucp.dev/2026-08-25/schemas/shopping/checkout.json"
        }
      ],
      "dev.ucp.shopping.order": [
        {
          "version": "2026-08-25",
          "spec": "https://ucp.dev/2026-08-25/specification/shopping/order",
          "schema": "https://ucp.dev/2026-08-25/schemas/shopping/order.json"
        }
      ]
    },
    "payment_handlers": {}
  },
  "keys": [
    {
      "kid": "store_main_2026",
      "kty": "EC",
      "crv": "P-256",
      "x": "<base64url x>",
      "y": "<base64url y>",
      "use": "sig",
      "alg": "ES256"
    }
  ]
}
```

A handler entry, when one exists, looks like
`"com.example.processor_tokenizer": [{"id": "processor_tokenizer", "version": "…", "spec": "…", "schema": "…", "available_instruments": [{"type": "card", "constraints": {"properties": {"brand": {"enum": ["visa","mastercard"]}}}}], "config": {…}}]`
(`docs/specification/overview/index.md:590-616`).

---

## 2. Capability negotiation

### 2.1 Platform advertisement

- REST/HTTP: header `UCP-Agent`, RFC 8941 Dictionary, key `profile` with a quoted HTTPS
  URL: `UCP-Agent: profile="https://agent.example/profiles/shopping-agent.json"`
  (`docs/specification/overview/index.md:965-975`). Parsing: Dictionary, `profile`
  REQUIRED, quoted string, HTTPS only; business profile URLs MUST point to
  `/.well-known/ucp`, platform URLs are not path-constrained
  (`docs/specification/signatures.md:615-622`).
- MCP: `params.arguments.meta["ucp-agent"].profile`
  (`docs/specification/overview/index.md:977-1000`,
  `source/services/shopping/mcp.openrpc.json:46-63`).
- Required on every request (`docs/specification/overview/index.md:962-963`, `:1006-1007`;
  `docs/specification/shopping/checkout/rest.md:1304-1307`; OpenAPI `required: true`
  `source/services/shopping/rest.openapi.json:883-889`).

### 2.2 Business obligations

1. MUST fetch and validate the platform profile unless cached; SHOULD verify namespace
   binding (`docs/specification/overview/index.md:1020-1025`).
2. MUST compute the intersection; extensions whose parent is absent MUST be excluded
   (`docs/specification/overview/index.md:1026-1029`).
3. Every response MUST carry `ucp` with `version` (version used) and `capabilities`
   (active ones) (`docs/specification/overview/index.md:1030-1033`, `:3559-3560`).
   **OPEN QUESTION:** prose says "Array of active capabilities"
   (`docs/specification/overview/index.md:1033`) but the schema and every example use an
   object keyed by name (`source/schemas/ucp.json:131-139`,
   `docs/specification/overview/index.md:1323-1330`). Use the object.
4. Include only capabilities in the intersection AND relevant to the operation: checkout
   ops → `dev.ucp.shopping.checkout` + its extensions; order webhooks →
   `dev.ucp.shopping.order` (`docs/specification/overview/index.md:1346-1373`).
   Response capability entries need only `version` (`source/schemas/capability.json:42-46`).

Fetch rules for any URL dereferenced in identity resolution
(`docs/specification/overview/index.md:1509-1536`): reject non-HTTPS; no redirects;
SHOULD enforce timeouts; SHOULD cache with ≥ 60 s floor; on unknown `kid` SHOULD
force-refresh once, MUST NOT more than once per TTL floor per origin; MUST reject URLs
resolving to RFC 6890 special-use addresses (loopback, link-local incl.
`169.254.169.254`, private…), SHOULD check the resolved address (DNS rebinding);
SHOULD bound body size, not below 128 KiB. Businesses SHOULD keep a registry of
pre-approved platforms and MAY enforce additional rules; unknown platforms trigger
dynamic discovery; MAY answer `503` + `Retry-After` and resolve asynchronously
(`docs/specification/overview/index.md:1479-1507`).

### 2.3 Intersection and version selection

- Intersection algorithm (`docs/specification/overview/index.md:1035-1059`): keep business
  capabilities whose name the platform also lists; select the highest version present in
  both arrays, else exclude; prune extensions with no parent present (single-parent: parent
  required; multi-parent: ≥1); repeat until stable.
- Capability compatibility is exact-version equality only
  (`docs/specification/overview/index.md:3610-3625`).
- Protocol version (`docs/specification/overview/index.md:3543-3560`): the platform's
  version is the `version` in its referenced profile; if it equals business `version` or
  is a key of `supported_versions`, proceed with that profile; otherwise MUST return
  `version_unsupported`. If no mutual version for a capability required by the operation
  → MUST return `capabilities_incompatible`.
- Extension `requires` (`protocol`/`capabilities` `{min, max?}`) is verified after
  selection; incompatible extensions are excluded
  (`docs/specification/overview/index.md:430-440`, `source/schemas/ucp.json:14-47`).

### 2.4 Negotiation / profile errors

| Code | REST | MCP | Source |
| --- | --- | --- | --- |
| `invalid_profile_url` | 400 | -32001 | `docs/specification/overview/index.md:1085` |
| `profile_unreachable` | 424 | -32001 | `docs/specification/overview/index.md:1086` |
| `profile_malformed` | 422 | -32001 | `docs/specification/overview/index.md:1087` |
| `version_unsupported` | 422 | -32001 | `docs/specification/overview/index.md:1088` |
| `capabilities_incompatible` | 200 (UCP response, `ucp.status:"error"`, message `severity:"unrecoverable"`) | JSON-RPC `result` | `docs/specification/overview/index.md:1089`, `:1167-1189`, `:1248-1276` |
| `profile_not_trusted` | 403 | — | `docs/specification/signatures.md:934` |

Discovery/version failure = transport error with optional `continue_url`; REST body
`{"code","content","continue_url"}` (`docs/specification/overview/index.md:1071-1077`,
`:1141-1165`). MCP: JSON-RPC `error` `code: -32001`, `data: {code, content, continue_url}`
(`docs/specification/overview/index.md:1210-1246`). `continue_url` should be the most
relevant page (cart/checkout, product/search, homepage)
(`docs/specification/overview/index.md:1125-1135`).

**OPEN QUESTION:** `version_unsupported` is shown both as a REST 422 protocol error with
`{code, content}` body (`docs/specification/overview/index.md:1154-1165`) and as an
`error_response` envelope with `messages[]` (`docs/specification/overview/index.md:3578-3592`).

---

## 3. Message signatures (`docs/specification/signatures.md`)

### 3.1 When signatures apply

- Requests: platforms SHOULD sign; API keys / OAuth / mTLS may be used instead
  (`docs/specification/signatures.md:863-865`; mechanisms
  `docs/specification/overview/index.md:1397-1412`). Business SHOULD authenticate
  platforms (`docs/specification/overview/index.md:1399`).
- Identity binding: with non-signature auth the business MUST confirm the principal may act
  for the `UCP-Agent` profile (`docs/specification/overview/index.md:1417-1427`).
- Webhooks (business → platform) MUST be signed (`docs/specification/signatures.md:867-868`,
  `docs/specification/overview/index.md:1414-1415`).
- Responses: RECOMMENDED for payment authorization and checkout completion responses;
  OPTIONAL for cart, catalog, and 4xx/5xx (`docs/specification/signatures.md:870-879`;
  `docs/specification/shopping/checkout/rest.md:1449-1457`). Order REST: businesses SHOULD
  sign responses (`docs/specification/shopping/order/rest.md:265-266`).

### 3.2 Algorithms and encoding

- MUST support verifying `ES256`; `ES384` and `EdDSA` OPTIONAL; unknown kty/crv/alg MUST
  NOT cause key-set rejection; signer defaults to `ES256`
  (`docs/specification/signatures.md:87-121`).
- Algorithm is derived from JWK `kty`/`crv`; `alg` is NOT a `Signature-Input` parameter
  (`docs/specification/signatures.md:124-125`).
- ECDSA signature = raw fixed-width `r||s` (64 bytes for P-256), not DER; Ed25519 per
  RFC 8032 §5.1.6 (`docs/specification/signatures.md:494-503`).

### 3.3 Headers

`Signature-Input`, `Signature` (request and response), `Content-Digest` (required when a
body is present), `Signature-Agent` (only for WBA shape)
(`docs/specification/signatures.md:400-411`). Label used in all examples: `sig1`.

`Content-Digest` per RFC 9530 over raw body bytes, MUST use `sha-256`; format
`sha-256=:<base64>:`; no JSON canonicalization; intermediaries MUST NOT re-serialize JSON
(`docs/specification/signatures.md:413-422`, `:456-457`).

**OPEN QUESTION:** the OpenAPI response header says `Content-Digest` is a
"JCS-canonicalized body digest per RFC 8785" (`source/services/shopping/rest.openapi.json:967`),
contradicting raw-bytes hashing in `docs/specification/signatures.md:413-416`. Prose
(raw bytes) is the more specific normative text.

### 3.4 Covered components

Requests (`docs/specification/signatures.md:426-448`; enforced by verifier in every regime
`docs/specification/overview/index.md:1656-1670`):

| Component | Required when |
| --- | --- |
| `@method`, `@authority`, `@path` | always |
| `@query` | query string present |
| `ucp-agent` | `UCP-Agent` header present |
| `signature-agent` | `Signature-Agent` header present |
| `idempotency-key` | header present (table text: "Required for POST, PUT, DELETE, PATCH", `:446`; verifier rule: present ⇒ covered, `:714`) |
| `content-digest`, `content-type` | body present |

Responses: `@status` always; `content-digest`, `content-type` when body present
(`docs/specification/signatures.md:539-549`, `:770-776`).

Signature parameters: `keyid` (always). `created` OPTIONAL for default UCP signatures
(`docs/specification/signatures.md:850-852`); response example includes `created`
(`:563`). `created`, `expires` (≤24 h SHOULD), `nonce` (SHOULD, base64url, 64 bytes
RECOMMENDED) and `tag="web-bot-auth"` are WBA-shape only
(`docs/specification/signatures.md:329-339`). UCP defines no `tag` of its own
(`docs/specification/signatures.md:382-384`).

Example (`docs/specification/signatures.md:509-516`):
`Signature-Input: sig1=("@method" "@authority" "@path" "ucp-agent" "idempotency-key" "content-digest" "content-type");keyid="platform-2026"`.

**OPEN QUESTION (examples contradict coverage rule):** two normative-looking examples
carry `UCP-Agent` but omit `"ucp-agent"` from the covered set:
`docs/specification/shopping/checkout/rest.md:1437-1440` and the order webhook
`docs/specification/shopping/order/index.md:745-751`. Per
`docs/specification/signatures.md:442` and `docs/specification/overview/index.md:1656-1666`
such signatures are skipped (rejected). As signer we always cover `ucp-agent`; as verifier
follow the algorithm (strict).

### 3.5 Key resolution (verifier)

Identity Resolution Algorithm (`docs/specification/overview/index.md:1586-1694`):
1. Default: resolve the `UCP-Agent` profile URL and read `keys[]`; applies to untagged
   signatures and `tag="web-bot-auth"` ones; other tags are skipped. Optional WBA path via
   `Signature-Agent` (`type=jwks_uri` | `cimd` | `directory`, default `directory`)
   (`docs/specification/overview/index.md:1601-1631`, `:1553-1584`).
2. Fetch per §2.2 rules; on failure skip the signature.
3. Match `keyid` to `kid`, skipping `use:"enc"` keys and keys whose `key_ops` lacks
   `"verify"`; WBA-shape needs `keyid` = RFC 7638 thumbprint.
4. Enforce coverage (table above), else skip.
5. Verify; unsupported algorithm ⇒ skip (`algorithm_unsupported`).
Reject only when every signature is skipped or fails. Authenticated identity = the URL that
supplied the verifying key (`docs/specification/overview/index.md:1681-1694`).
Pseudocode: `docs/specification/signatures.md:676-743` (request),
`:750-796` (response).

Webhooks: platform resolves the business profile from the webhook's `UCP-Agent` header
(`docs/specification/signatures.md:665-666`), i.e. the business's `/.well-known/ucp`.

### 3.6 Replay protection

Business-layer via signed `Idempotency-Key`, not signature timestamps
(`docs/specification/signatures.md:798-813`, `:850-859`). Requirements
(`docs/specification/signatures.md:828-848`): ≥128-bit entropy; unique per client and
operation type; store ≥ 24 h (48 h recommended); duplicate with matching payload → cached
response, no re-execution; mismatched payload → `409 Conflict` (REST) / `-32000` (MCP);
storage failure → fail closed with `503`. Payload match = SHA-256 of raw body bytes (same
as `Content-Digest`). Duplicate requests return cached responses, not signature errors
(`docs/specification/signatures.md:936-938`).

### 3.7 Signature error codes

| Code | REST | MCP | Source |
| --- | --- | --- | --- |
| `signature_missing` | 401 | -32000 | `docs/specification/overview/index.md:1095` |
| `signature_invalid` | 401 | -32000 | `:1096` |
| `key_not_found` | 401 | -32000 | `:1097` |
| `digest_mismatch` | 400 | -32600 | `:1098` |
| `algorithm_unsupported` | 400 | -32600 | `:1099` |

REST body `{"code":"signature_invalid","content":"…"}`; MCP `error.code -32000`,
`error.data {code, content}` (`docs/specification/signatures.md:940-968`).

**OPEN QUESTION:** pseudocode emits `coverage_insufficient`
(`docs/specification/signatures.md:721`), which is not in the error registry; the response
verifier uses `signature_invalid` for the same condition (`:776`). Proposed wire code:
`signature_invalid`.

---

## 4. Checkout capability — REST binding

### 4.1 Endpoints (relative to the REST `endpoint`)

| Operation | Method + path | operationId | Success | Source |
| --- | --- | --- | --- | --- |
| Create | `POST /checkout-sessions` | `create_checkout` | `201` | `docs/specification/shopping/checkout/rest.md:83`, `source/services/shopping/rest.openapi.json:20-75` |
| Get | `GET /checkout-sessions/{id}` | `get_checkout` | `200` | `docs/specification/shopping/checkout/rest.md:84`, `source/services/shopping/rest.openapi.json:99-143` |
| Update | `PUT /checkout-sessions/{id}` | `update_checkout` | `200` | `docs/specification/shopping/checkout/rest.md:85`, `source/services/shopping/rest.openapi.json:166-220` |
| Complete | `POST /checkout-sessions/{id}/complete` | `complete_checkout` | `200` | `docs/specification/shopping/checkout/rest.md:86`, `source/services/shopping/rest.openapi.json:244-302` |
| Cancel | `POST /checkout-sessions/{id}/cancel` | `cancel_checkout` | `200` | `docs/specification/shopping/checkout/rest.md:87`, `source/services/shopping/rest.openapi.json:324-374` |

Request body schema: `checkout.json` for create/update/complete (cancel has none)
(`source/services/shopping/rest.openapi.json:67-71`, `:212-216`, `:294-298`). Response:
`oneOf` `checkout.json` | `error_response.json` (`source/services/shopping/rest.openapi.json:974-979`).
Content type `application/json` both ways (`docs/specification/shopping/checkout/rest.md:66-72`).
Response headers `Signature`, `Signature-Input`, `Content-Digest` (optional)
(`source/services/shopping/rest.openapi.json:77-87`).

### 4.2 Headers

From `source/services/shopping/rest.openapi.json:807-944`: `Authorization` (OAuth),
`X-API-Key`, `Signature`, `Signature-Input`, `Content-Digest` (all optional);
`Idempotency-Key` (`required: true`, `format: uuid`, on create/update/complete/cancel);
`Request-Id` (`required: true`, `format: uuid`); `UCP-Agent` (`required: true`);
`User-Agent`, `Content-Type`, `Accept`, `Accept-Language`, `Accept-Encoding` (optional).

Idempotency server rules (`docs/specification/shopping/checkout/rest.md:1308-1314`): store key +
result ≥ 24 h; cached result for matching body; `409 Conflict` on mismatched body.

**OPEN QUESTION (Idempotency-Key obligation):** OpenAPI marks it required on all mutating
checkout operations (`source/services/shopping/rest.openapi.json:854-861`), the quickstart says
"UCP requires `Idempotency-Key` and `UCP-Agent` headers"
(`docs/specification/getting-started.md:172`), but the REST binding prose says operations
"SHOULD support idempotency. When provided…" (`docs/specification/shopping/checkout/rest.md:1308-1309`),
REST examples omit it (`docs/specification/shopping/checkout/rest.md:97-99`), and MCP requires it only for `complete_checkout` and
`cancel_checkout` (`docs/specification/shopping/checkout/mcp.md:106-110`). Also `format: uuid`
(`source/services/shopping/rest.openapi.json:859`) vs "UUID v4, 22+ char alphanumeric"
(`docs/specification/signatures.md:830`).

**OPEN QUESTION (`Request-Id`):** `required: true` in OpenAPI
(`source/services/shopping/rest.openapi.json:864-871`) but never mentioned in prose or examples.

**OPEN QUESTION (`UCP-Agent` path):** OpenAPI says "The URL MUST point to /.well-known/ucp"
(`source/services/shopping/rest.openapi.json:889`); `docs/specification/signatures.md:620-621`
says platform profile URLs are not path-constrained, and examples use
`https://platform.example/profile` (`docs/specification/shopping/checkout/rest.md:98`).

### 4.3 Checkout object (`source/schemas/shopping/checkout.json`)

Required in responses: `ucp`, `id`, `line_items`, `status`, `currency`, `totals`, `links`
(`source/schemas/shopping/checkout.json:8-16`); `additionalProperties: true` (`source/schemas/shopping/checkout.json:17`).

| Field | Request rule (`ucp_request`) | Notes |
| --- | --- | --- |
| `ucp` | omit | `ucp.json#/$defs/response_checkout_schema`: `version` + `payment_handlers` required (`source/schemas/ucp.json:243-271`) |
| `id` | omit | (`:23-27`) |
| `line_items[]` | create: required, update: required, complete: omit | `types/line_item.json` (`:28-39`) |
| `buyer` | create/update optional, complete omit | `first_name`, `last_name`, `email`, `phone_number` (E.164) (`source/schemas/shopping/types/buyer.json:7-23`) |
| `context` | create/update optional, complete omit | (`:49-56`) |
| `signals` | optional | well-known `dev.ucp.buyer_ip`, `dev.ucp.user_agent` (`source/schemas/common/types/signals.json:12-16`) |
| `attribution` | optional | (`:61-64`) |
| `status` | omit | enum below (`:65-77`) |
| `currency` | omit | ISO 4217, business-determined (`:78-82`) |
| `totals` | omit | `common/types/totals.json` |
| `actions` | omit | `common/types/actions.json` (`:88-92`) |
| `messages[]` | omit | `common/types/message.json` (`:93-100`) |
| `links[]` | omit | `{type, url, title?}` (`source/schemas/common/types/link.json:6-23`); well-known types `privacy_policy`, `terms_of_service`, `refund_policy`, `shipping_policy`, `faq` (`docs/specification/shopping/checkout/index.md:1224-1230`) |
| `policies[]` | omit | (`:109-116`) |
| `expires_at` | omit | RFC 3339; default TTL 6 h (`:117-122`) |
| `continue_url` | omit | uri (`:123-128`) |
| `payment` | create/update optional, complete **required** | (`:129-136`) |
| `order` | omit | `{id, permalink_url, label?}` (`source/schemas/shopping/types/order_confirmation.json:7-25`) |

Update is a full replacement; the platform MUST resend all retained fields
(`docs/specification/shopping/checkout/index.md:1078-1084`,
`docs/specification/shopping/checkout/rest.md:231-245`). During `complete_in_progress` a new
Update MUST leave the checkout unchanged and return it with a recoverable error message
(`docs/specification/shopping/checkout/rest.md:233-238`).

### 4.4 Line items and amounts

- `line_item`: required `id`, `item`, `quantity`, `totals`; `id` omitted on create, optional on
  update; `quantity` integer 1…2^53-1; `parent_id` optional
  (`source/schemas/shopping/types/line_item.json:7-45`).
- `item`: required `id`, `title`, `price`; request sends only `id` (and optional
  `quantity_unit`); `price` = unit price in ISO 4217 minor units; `unit_price`, `image_url`
  response-only (`source/schemas/shopping/types/item.json:6-41`).
- Amounts are integers in minor units (`source/schemas/common/types/amount.json:5-8`,
  `docs/specification/overview/index.md:32`); totals use `signed_amount`
  (`source/schemas/common/types/signed_amount.json:5-8`).
- `totals[]`: entries `{type, amount, display_text?, lines?}`; exactly one `subtotal` and
  one `total`; `discount`/`items_discount` < 0; `subtotal`/`fulfillment`/`tax`/`fee` ≥ 0;
  unknown types require `display_text`; `sum(lines)` = parent
  (`source/schemas/common/types/totals.json:5-61`, `source/schemas/common/types/total.json:7-36`,
  `docs/specification/shopping/checkout/index.md:1316-1378`). Platforms MUST NOT autonomously
  complete with mismatched totals (`docs/specification/shopping/checkout/index.md:1335-1339`).
- Line total = `price × quantity × 10^-scale`, rounded once
  (`docs/specification/shopping/checkout/index.md:285-289`). `quantity_unit` must be echoed
  for non-`each` items (`docs/specification/shopping/checkout/index.md:274-279`).

### 4.5 Status enum and state machine

Enum: `incomplete`, `requires_escalation`, `ready_for_complete`, `complete_in_progress`,
`completed`, `canceled` (`source/schemas/shopping/checkout.json:67-74`). Diagram and meanings:
`docs/specification/shopping/checkout/index.md:346-406`.

- `incomplete` ↔ `requires_escalation`; `incomplete` → `ready_for_complete` (all info);
  `ready_for_complete` → (Complete) → `complete_in_progress` → `completed`;
  `requires_escalation` → (`continue_url`) → `completed`; `canceled` from any state
  (`docs/specification/shopping/checkout/index.md:346-377`).
- `ready_for_complete`: no Action outstanding (`:393-395`).
- `complete_in_progress`: response MUST NOT contain `order`; Actions may be outstanding
  (`:397-400`). Platform MUST NOT start new Update/Complete; Get allowed with bounded
  backoff until `expires_at` (`:448-453`).
- `completed`: `order` present, no Action (`:402-403`); immutable afterwards (`:1028-1029`).
- `canceled`: invalid/expired (`:405-406`).
- Complete response: sync → `completed` + `order`; async → `complete_in_progress`, no `order`;
  otherwise `incomplete` / `requires_escalation` (`:1094-1107`). Lost response: platform uses
  Get, may resend identical request with the same idempotency key; a new completion attempt
  MUST use a fresh key (`:1109-1118`).
- If an Action prevents Complete from being accepted: return `status: incomplete` with a
  `severity: "recoverable"` error whose `path` selects the Action (`:435-440`).
- Cancel: any status other than `completed`/`canceled` SHOULD be cancelable; otherwise
  SHOULD return an error (`:1131-1135`). **OPEN QUESTION:** no error code or HTTP status is
  defined for "not cancelable".
- Business MUST send a confirmation email after completion (`:1019`).

### 4.6 `requires_escalation` and `continue_url`

- Business MUST provide `continue_url` with `requires_escalation`, SHOULD for other
  non-terminal statuses, SHOULD omit for `completed`/`canceled`
  (`docs/specification/shopping/checkout/index.md:949-953`).
- `requires_escalation` MUST include at least one message with severity
  `requires_buyer_input` or `requires_buyer_review` (`:1024-1026`).
- Format: absolute HTTPS URL, SHOULD preserve state; recommended server-side form
  `https://business.example.com/checkout-sessions/{checkout_id}`; lifetime typically tied
  to `expires_at`; permalink form optional (`:955-982`).
- Semantics: handoff from platform to the business UI to continue and finalize
  (`:944-945`); platform MUST use it when status is `requires_escalation` (`:1012`).

### 4.7 Messages

`messages[]` is `oneOf` error | warning | info (`source/schemas/common/types/message.json:7-17`):

| Type | Required | Extra fields | Source |
| --- | --- | --- | --- |
| `error` | `type`, `code`, `content`, `severity` | `path` (RFC 9535 JSONPath), `content_type` (`plain`/`markdown`) | `source/schemas/common/types/message_error.json:6-47` |
| `warning` | `type`, `code`, `content` | `path`, `content_type`, `presentation` (`notice` default / `disclosure`), `image_url`, `url` | `source/schemas/common/types/message_warning.json:6-51` |
| `info` | `type`, `content` | `path`, `code`, `content_type` | `source/schemas/common/types/message_info.json:6-35` |

Severity enum: `recoverable`, `requires_buyer_input`, `requires_buyer_review`,
`unrecoverable`; `requires_*` contribute to `requires_escalation`
(`source/schemas/common/types/message_error.json:38-46`,
`docs/specification/shopping/checkout/index.md:499-513`). `path` relative to the response
root (`docs/specification/shopping/checkout/index.md:643-645`).

Standard error codes: `out_of_stock`, `item_unavailable`, `address_undeliverable`,
`payment_failed`, `eligibility_invalid` (SHOULD be `recoverable`)
(`docs/specification/shopping/checkout/index.md:619-630`); schema examples add `not_found`,
`identity_required`, `insufficient_scope` (`source/schemas/common/types/error_code.json:7-16`);
codes are open/freeform (`:5`). Other codes seen: `signal` (`docs/specification/overview/index.md:3346-3367`),
`missing` (`docs/specification/shopping/checkout/rest.md:148`), `field_required`
(`docs/specification/shopping/checkout/index.md:918`), `quantity_adjusted`
(`docs/specification/shopping/checkout/rest.md:1382`), `requires_3ds` (§5),
eligibility codes `eligibility_not_accepted`/`eligibility_accepted`/`eligibility_invalid`
(`docs/specification/shopping/checkout/index.md:693-697`).

### 4.8 Errors and HTTP status codes

- Status codes: 200, 201, 400, 401, 403, 409, 422, 424, 429, 500, 503
  (`docs/specification/shopping/checkout/rest.md:1323-1335`); protocol-error map
  (`docs/specification/overview/index.md:1103-1117`): 401/403/409/429/503 → MCP `-32000`,
  500 → `-32603`; SHOULD send `Retry-After` (REST) / `error.data.retry_after` (MCP) on
  429/503.
- Protocol errors: HTTP status + JSON `{code, content}`; bodies optional
  (`docs/specification/shopping/checkout/rest.md:1342-1343`,
  `docs/specification/overview/index.md:1205-1206`).
- Business outcomes: HTTP 200 + UCP envelope + `messages`
  (`docs/specification/shopping/checkout/rest.md:1344-1389`).
- No resource (e.g. all items out of stock on create): HTTP 200 with `error_response`
  `{ucp:{version,status:"error"}, messages[≥1], continue_url?}`, `additionalProperties: false`
  (`docs/specification/shopping/checkout/rest.md:206-227`, `:1391-1408`;
  `source/schemas/common/types/error_response.json:6-27`); messages SHOULD use
  `severity: "unrecoverable"` (`docs/specification/shopping/checkout/index.md:515-519`).
- **OPEN QUESTION:** HTTP status for Get on an unknown/expired checkout id is not given
  ("resulting in a 'not found' error", `docs/specification/shopping/checkout/index.md:1065-1069`);
  by the business-outcome rule it would be 200 + `error_response` with `not_found`.

### 4.9 Payment in checkout

- `payment.instruments[]` of `selected_payment_instrument`
  (`source/schemas/common/types/payment.json:7-15`): required `id`, `handler_id`, `type`;
  optional `billing_address`, `credential`, `display`, `selected`
  (`source/schemas/common/types/payment_instrument.json:7-55`).
- `credential`: `{type, …}` handler-defined (`source/schemas/common/types/payment_credential.json:7-14`);
  token form `{type, token}`, `token` has `ucp_response: omit`
  (`source/schemas/common/types/token_credential.json:12-22`).
- Exactly one instrument unless `dev.ucp.common.payment.split_payments` is active; else reject
  with `payment_failed` in `messages[]` (`docs/specification/overview/index.md:1807-1812`).
- Business MUST NOT echo credentials (`docs/specification/overview/index.md:1737`); SHOULD
  validate `handler_id` against the advertised set (`:2129`); MUST filter handlers by cart
  context (`:1779-1781`); the response's `available_instruments` is authoritative
  (`:1796-1805`).
- Complete request example: `payment.instruments[{id, handler_id, type, selected, display,
  billing_address, credential:{type, token}}]` + `signals`
  (`docs/specification/shopping/checkout/rest.md:787-823`).

### 4.10 Fulfillment (extension, optional)

`dev.ucp.shopping.fulfillment` extends checkout; checkout fulfillment is optional, enabling
digital goods without fulfillment details (`docs/specification/shopping/checkout/index.md:64-70`).
Shape: `fulfillment.methods[]` (`type` well-known `shipping`/`pickup`, `line_item_ids`,
`destinations[]`, `selected_destination_id`, `groups[]` with `options[]` and
`selected_option_id`) (`docs/specification/shopping/checkout/rest.md:907-958`,
`source/schemas/shopping/types/fulfillment_method.json:21-24`,
`source/schemas/shopping/types/fulfillment_group.json:7`).

---

## 5. 3DS2 / escalation

Two mechanisms exist in the sources:

**(a) Payment Authentication extension (normative, Action-based).**
- Extension `dev.ucp.common.payment.authentication`, extends `dev.ucp.shopping.checkout`;
  schema `https://ucp.dev/{{ ucp_version }}/schemas/common/payment_authentication.json`
  (`docs/specification/payment/extensions/authentication.md:30-67`). Business MUST NOT emit
  its Action types unless negotiated (`:36-38`).
- Action types `dev.ucp.common.payment.device_data_collection` and
  `dev.ucp.common.payment.three_ds_challenge` (`docs/specification/payment/extensions/authentication.md:25-28`), each instance
  `{id, config:{payment_instrument_id, url}}`, both required
  (`source/schemas/common/payment_authentication.json:20-81`,
  `source/schemas/common/types/actions.json:7-39`).
- Business SHOULD accept Complete, start the payment attempt and return
  `complete_in_progress` with the challenge Action
  (`docs/specification/payment/extensions/actions/three-ds-challenge.md:48-52`,
  `docs/specification/payment/extensions/authentication.md:167-170`). If it cannot accept first: `incomplete` + recoverable error
  with `path` to the Action (`docs/specification/payment/extensions/actions/three-ds-challenge.md:49-52`, `docs/specification/payment/extensions/authentication.md:171-173`).
- SHOULD keep at most one authentication Action per attempt; DDC first, challenge only in a
  later response (`docs/specification/payment/extensions/authentication.md:137-142`). Occurrences are single-use; retry needs a new
  `id` (`docs/specification/payment/extensions/authentication.md:179-183`). After a terminal provider outcome the business MUST
  remove/replace the occurrence or advance the checkout (`docs/specification/payment/extensions/authentication.md:193-197`).
- `config.url`: absolute HTTPS, no userinfo, origin within handler-declared allowed origins;
  SHOULD be business- or provider-operated and own provider POSTs (CReq) — platform does not
  relay 3DS data (`docs/specification/payment/extensions/actions/three-ds-challenge.md:83-86`, `docs/specification/payment/extensions/authentication.md:230-238`, `:345-347`).
- Surface protocol: `action.ready` (params `id`, `version`) → empty result; then
  `action.done` or `action.error` notifications; surface error codes `action_unavailable`,
  `action_expired`, `action_failed` (`docs/specification/payment/extensions/authentication.md:258-323`,
  `docs/specification/payment/extensions/actions/three-ds-challenge.md:124-177`). `action.done` is not a payment outcome; the business
  decides from server-side PSP state (`docs/specification/payment/extensions/authentication.md:203-205`,
  `docs/specification/payment/extensions/actions/three-ds-challenge.md:140-146`). Platform reconciles via Get Checkout ≤ 30 s after
  `action.done` (`docs/specification/payment/extensions/authentication.md:188-191`).
- Deadlines: ACS 600 s per challenge interface; the business MUST choose `expires_at`
  accommodating the handler window (`docs/specification/payment/extensions/actions/three-ds-challenge.md:201-213`). DDC 5 s 3DS Method
  timer is provider-owned (`docs/specification/payment/extensions/actions/device-data-collection.md:174-180`).
  If DDC is only an optimization the business MUST NOT emit it (`docs/specification/payment/extensions/actions/device-data-collection.md:52-53`).
- Fallback: if the platform cannot process the Action it SHOULD use `continue_url`
  (`docs/specification/payment/extensions/authentication.md:209-211`; checkout `docs/specification/shopping/checkout/index.md:474-480`).

**(b) `requires_escalation` + `continue_url` (example only).** Overview Scenario B shows a soft
decline returned as HTTP 200 with `"status": "requires_escalation"`, message
`{"type":"error","code":"requires_3ds","content":"bank requires verification.","severity":"requires_buyer_input"}`
and `"continue_url": "https://psp.com/challenge/123"`; the platform MUST open `continue_url`
and then retry completion (`docs/specification/overview/index.md:1998-2020`).

**OPEN QUESTION:** `requires_3ds` appears only in that example; it is not in the standard
error list (`docs/specification/shopping/checkout/index.md:619-625`). Normative
`continue_url` semantics are "handoff … to business UI" (`docs/specification/shopping/checkout/index.md:944-945`),
while the example points it at a PSP challenge page. Without the authentication extension
negotiated, the safe merchant-side choice is `requires_escalation` + `continue_url` to our
own checkout page that runs 3DS. When the extension is negotiated, use (a).

---

## 6. Checkout — MCP binding

- Transport: JSON-RPC `tools/call`, tool name in `params.name`, payload in `params.arguments`
  (`docs/specification/overview/index.md:2211-2230`; OpenRPC→MCP mapping `method`→`params.name`,
  `params`→`params.arguments`, `docs/specification/shopping/checkout/mcp.md:820-875`).
  Streamable HTTP (`docs/specification/signatures.md:73-75`, `:883-892`).
- `meta` REQUIRED in every request with `ucp-agent.profile` (uri); optional
  `idempotency-key` (uuid); additional fields allowed
  (`source/services/shopping/mcp.openrpc.json:46-70`, `docs/specification/shopping/checkout/mcp.md:80-110`).

| Tool | Params (all `required`) | Result | Source |
| --- | --- | --- | --- |
| `create_checkout` | `meta`, `checkout` | `checkout_result` (`checkout.json` \| `error_response.json`) | `source/services/shopping/mcp.openrpc.json:74-94`, `:22-27` |
| `get_checkout` | `meta`, `id` | same | `:95-114` |
| `update_checkout` | `meta`, `id`, `checkout` | same | `:115-140` |
| `complete_checkout` | `meta` (+ `idempotency-key` required), `id`, `checkout` | same | `:141-170` |
| `cancel_checkout` | `meta` (+ `idempotency-key` required), `id` | same | `:171-195` |

- For get/update/complete/cancel the `checkout` payload MUST NOT contain `id`
  (`docs/specification/shopping/checkout/mcp.md:116-126`).
- Results: MUST return payload in `structuredContent`; SHOULD declare `outputSchema`; SHOULD
  also return serialized JSON in `content[]`
  (`docs/specification/overview/index.md:2234-2265`,
  `source/schemas/transports/mcp_tool_call.json:81-106`).
- Errors: protocol errors → JSON-RPC `error` `-32000` (`-32001` for discovery); business
  outcomes (incl. `error_response`) → JSON-RPC `result.structuredContent`
  (`docs/specification/shopping/checkout/mcp.md:640-733`). Signature errors `-32000` /
  `-32600` (§3.7). Over Streamable HTTP the server MUST also set the matching HTTP status
  (`docs/specification/overview/index.md:1309-1312`).
- Signing: same RFC 9421 at HTTP layer; `Content-Digest` covers the JSON-RPC body; headers
  `UCP-Agent` (listed Required) and `Idempotency-Key` (required for complete/cancel)
  (`docs/specification/shopping/checkout/mcp.md:741-775`).
- Conformance MUST: JSON-RPC 2.0, all core checkout tools, validate inputs against UCP
  schemas, HTTP transport with streaming (`docs/specification/shopping/checkout/mcp.md:802-812`).

**OPEN QUESTION:** for MCP the profile is carried both in `meta["ucp-agent"]` (required) and
in the HTTP `UCP-Agent` header (required for signed requests,
`docs/specification/shopping/checkout/mcp.md:751`); precedence when they differ is undefined.

---

## 7. Order capability

- Name `dev.ucp.shopping.order` (`docs/specification/shopping/order/index.md:19`).
- Order object required: `ucp`, `id`, `checkout_id`, `permalink_url`, `line_items`,
  `fulfillment`, `currency`, `totals`; optional `label`, `adjustments`, `policies`,
  `messages`, `attribution` (`source/schemas/shopping/order.json:24-119`). `ucp` =
  `response_order_schema` (no payment handlers) (`source/schemas/ucp.json:273-288`).
- **There is no order-level status field.** Line item `status` enum `processing`, `partial`,
  `fulfilled`, `removed`, derived from `quantity.total`/`fulfilled`
  (`source/schemas/shopping/types/order_line_item.json:54-63`,
  `docs/specification/shopping/order/index.md:159-167`). Line item requires `id`, `item`,
  `quantity{total, fulfilled, original?}`, `totals`, `status` (`source/schemas/shopping/types/order_line_item.json:6-46`).
- `fulfillment.expectations[]` (required `id`, `line_items`, `method_type`, `destination`;
  `method_type` well-known `shipping`/`pickup`/`digital`) and `fulfillment.events[]`
  (append-only; required `id`, `occurred_at`, `type`, `line_items`; `tracking_number` /
  `tracking_url` "required if type != processing"; open `type` e.g. `processing`, `shipped`,
  `in_transit`, `delivered`, `failed_attempt`, `canceled`, `undeliverable`,
  `returned_to_sender`) (`source/schemas/shopping/order.json:63-82`,
  `source/schemas/shopping/types/expectation.json:7`, `source/schemas/shopping/types/fulfillment_event.json:7`,
  `docs/specification/shopping/order/index.md:93-101`).
- `adjustments[]`: required `id`, `type` (open: `refund`, `return`, `credit`,
  `price_adjustment`, `dispute`, `cancellation`), `occurred_at`, `status`
  (`pending`/`completed`/`failed`); signed quantities/amounts
  (`source/schemas/shopping/types/adjustment.json:7`, `docs/specification/shopping/order/index.md:115-128`).
- Line items MUST include all items that ever existed (`docs/specification/shopping/order/index.md:34-36`).
  Full entity on every response (`:554-557`).

Operations:
- REST `GET /orders/{id}` (`get_order`) (`docs/specification/shopping/order/rest.md:77-79`,
  `source/services/shopping/rest.openapi.json:652-683`); MCP `get_order` with `meta`, `id`
  (`source/services/shopping/mcp.openrpc.json:330-349`, `docs/specification/shopping/order/mcp.md:96-108`).
- Business MUST authenticate order reads (API key, OAuth, mTLS or signatures); platform
  credentials MAY access orders that platform originated
  (`docs/specification/shopping/order/index.md:576-600`, `:670-671`). Errors: `error_response`
  with `not_found` or `unauthorized`, `severity: "unrecoverable"`
  (`docs/specification/shopping/order/index.md:607-656`).

Webhooks (business → platform):
- `POST` to platform URL; payload = full order entity (`docs/specification/shopping/order/index.md:673-686`;
  OpenAPI `webhooks.orderEvent`, `operationId: order_event_webhook`, body `order.json`,
  `source/services/shopping/rest.openapi.json:735-777`). Platform acks with 2xx + `{ucp}`
  (`source/services/shopping/rest.openapi.json:758-773`, `docs/specification/shopping/order/index.md:801-802`).
- URL discovery: platform profile `capabilities["dev.ucp.shopping.order"][].config.webhook_url`
  (required in `order.json#/$defs/platform_schema`) (`docs/specification/shopping/order/index.md:701-725`,
  `source/schemas/shopping/order.json:8-22`).
- Headers: Standard Webhooks `Webhook-Timestamp` (integer unix), `Webhook-Id` (uuid), both
  required (`docs/specification/shopping/order/index.md:688-697`,
  `source/services/shopping/rest.openapi.json:928-944`); signing via RFC 9421 with
  `UCP-Agent` (business profile URL), `Signature-Input`, `Signature`, `Content-Digest`
  (`docs/specification/shopping/order/index.md:727-765`). Platform verifies against the
  business's `/.well-known/ucp` `keys` and checks order ownership (`:767-790`).
- Business MUST: include `UCP-Agent`; sign all webhooks; send "Order created" with the full
  entity; send full entity on updates (no deltas); retry failed deliveries
  (`docs/specification/shopping/order/index.md:806-812`).

**OPEN QUESTION (webhook URL):** also stated as "provided … during partner onboarding"
(`docs/specification/shopping/order/index.md:685-686`, `source/services/shopping/rest.openapi.json:740`).
**OPEN QUESTION (event fields):** the example body contains `event_id`, `created_time`
(`docs/specification/shopping/order/index.md:754`) which `order.json` does not define. No
event-type field exists; no retry schedule is specified.

---

## 8. Catalog (brief)

- Capabilities `dev.ucp.shopping.catalog.search`, `dev.ucp.shopping.catalog.lookup`
  (`docs/specification/shopping/catalog/index.md:33-34`).
- REST: `POST /catalog/search` (`search_catalog`), `POST /catalog/lookup` (`lookup_catalog`),
  `POST /catalog/product` (`get_product`) (`docs/specification/shopping/catalog/rest.md:66-68`,
  `source/services/shopping/rest.openapi.json:564-727`). MCP tools `search_catalog`,
  `lookup_catalog`, `get_product` with params `meta`, `catalog`
  (`docs/specification/shopping/catalog/mcp.md:100-102`,
  `source/services/shopping/mcp.openrpc.json:288-370`).
- Search request: no required fields (`query`, `context`, `signals`, `attribution`,
  `filters`, `pagination`) (`source/schemas/shopping/catalog_search.json:9-31`); response
  requires `ucp`, `products` (`:33-38`). Lookup request requires `ids[]` (minItems 1; MUST
  support product ID and variant ID) (`source/schemas/shopping/catalog_lookup.json:25-35`).
  `get_product` request requires `id` (`source/schemas/shopping/catalog_lookup.json:102`).
- Product requires `id`, `title`, `description`, `price_range`, `variants`
  (`source/schemas/shopping/types/product.json:7-13`); variant requires `id`, `title`,
  `description`, `price` (`source/schemas/shopping/types/variant.json:7-12`); price
  `{amount (minor units), currency (^[A-Z]{3}$)}` (`source/schemas/common/types/price.json:7-21`).
- Catalog response signatures OPTIONAL (`docs/specification/signatures.md:878`).

## 9. Identity linking (brief)

Not required for guest checkout. Capabilities without identity linking operate at public or
agent-authenticated level — "identity linking upgrades the experience, it does not gate it"
(`docs/specification/common/identity-linking/index.md:29-32`); capabilities are never excluded
because identity linking is absent (`:65-73`). Guest checkout is listed under
"Agent-authenticated" (`:58`). A B2C profile that lists only order scopes leaves checkout
ungated (`:1112-1149`, `:1181`); gating checkout requires listing
`dev.ucp.shopping.checkout:manage` (`:1151-1185`). If we do not advertise
`dev.ucp.common.identity_linking`, nothing is gated by user scopes. Checkout REST
authentication is optional and may be open (`docs/specification/shopping/checkout/rest.md:1478-1491`).

## 10. Payment handlers relevant to us

- Business declares handlers in `ucp.payment_handlers` (profile) and returns resolved runtime
  config in each checkout response (`response_schema`, authoritative)
  (`docs/specification/payment/guide.md:148-187`, `:273-283`, `:356-389`).
- `available_instruments[].constraints` describes the instrument (e.g. `brand`);
  `ucp.request_constraints` (with explicit `path`) describes required submitted fields
  (`docs/specification/payment/guide.md:189-269`).
- Handler specs MUST define accepted credential types; token credentials MUST carry an
  expiry field (`docs/specification/payment/guide.md:697-702`); MUST map processor failures
  to UCP errors (`:849-854`); 3DS via the standard authentication extension or
  handler-specific Actions (`:796-823`).
- Tokenization pattern: tokenizer `POST /tokenize` and `POST /detokenize` with `binding`
  `{type, id}` (e.g. `{"type":"dev.ucp.shopping.checkout","id":…}`) and optional `identity`;
  business/PSP detokenizes or processes the token
  (`docs/specification/payment/tokenization.md:98-233`,
  `source/handlers/tokenization/openapi.json:9`, `:129`; spec `version: "draft"`).
- What the business receives at complete: `payment.instruments[]` with `handler_id` (= our
  handler `id`), `type`, and `credential` (`{type, token, …}` as defined by the handler),
  optional `billing_address`/`display` (`docs/specification/overview/index.md:1886-1928`,
  `:1974-1996`; `docs/specification/shopping/checkout/rest.md:787-823`).
- **Stripe / Shared Payment Token: NOT IN SOURCE.** No frozen UCP file mentions Stripe, SPT
  or `shared_payment_granted_token`; UCP "currently [defines] no concrete handler"
  (`docs/specification/overview/index.md:3719-3720`). Handler examples are
  `com.google.pay`, `dev.shopify.shop_pay`, `com.example.*`
  (`docs/specification/overview/index.md:736-765`). **OPEN QUESTION:** which handler name /
  schema / credential `type` to advertise for Stripe SPT. Authority binding means a handler
  whose `schema` we host must be named under our own reversed domain
  (`docs/specification/overview/index.md:101-131`); a `com.stripe.*` name requires a schema
  served by Stripe.

---

## 11. SPEC.md vs frozen source

| # | SPEC.md statement | Frozen source | Verdict |
| --- | --- | --- | --- |
| 1 | Discovery profile at `/.well-known/ucp` (`docs/SPEC.md:37`, `:52`, `:104`) | `docs/specification/overview/index.md:475`, `:510`; `source/schemas/profile.json:108` | MATCH |
| 2 | `ES256` public keys at `/.well-known/jwks.json` (`docs/SPEC.md:37-38`, `:595-596`) | Keys go in the profile's top-level `keys[]` (JWK Set) at `/.well-known/ucp` (`source/schemas/profile.json:97-101`, `docs/specification/overview/index.md:488-491`, `docs/specification/signatures.md:55`). `/.well-known/jwks.json` only appears as a third-party attestation example (`docs/specification/overview/index.md:3333`). | DIFFERS — publish in `keys[]` of `/.well-known/ucp` |
| 3 | Algorithm `ES256` (`docs/SPEC.md:38`, `:688`) | MUST verify `ES256`; single ES256 key is the baseline (`docs/specification/signatures.md:95-96`, `docs/specification/overview/index.md:666-667`); JWK `kty:"EC"`, `crv:"P-256"`, `alg:"ES256"`; signature raw `r||s` (`docs/specification/signatures.md:494-499`) | MATCH |
| 4 | UCP version `2026-08-25` (`docs/SPEC.md:39`, `:579`, `:801`) | Format `YYYY-MM-DD` (`source/schemas/ucp.json:8-11`); literal not present (templated `{{ ucp_version }}`) | OPEN QUESTION (tag↔commit) |
| 5 | Mutating `/ucp/*` require a valid RFC 9421 signature from a key in the trusted registry (`docs/SPEC.md:585-587`, `:444`) | Signing is SHOULD; API keys/OAuth/mTLS are alternatives (`docs/specification/signatures.md:863-865`); keys come from the platform profile named by `UCP-Agent` (`docs/specification/overview/index.md:1601-1610`); a pre-approved registry is SHOULD and additional rules are allowed (`docs/specification/overview/index.md:1482-1490`); rejection code `profile_not_trusted` 403 (`docs/specification/signatures.md:934`) | MATCH as a stricter business policy. Note: "registry" must hold platform **profile URLs**; keys are still read from those profiles' `keys[]`, which requires outbound fetches of allowlisted URLs under the §2.2 fetch rules |
| 6 | Only mutating `/ucp/*` are authenticated (`docs/SPEC.md:444`, `:585`) | Get Order MUST be authenticated (`docs/specification/shopping/order/index.md:578-580`, `:670-671`); `UCP-Agent` required on all requests incl. GET (`docs/specification/shopping/order/rest.md:232-242`, `docs/specification/getting-started.md:420`) | DIFFERS — `GET {endpoint}/orders/{id}` needs authentication too |
| 7 | `/ucp/*` as our endpoint prefix (`docs/SPEC.md:104`, `:444`) | Business chooses base URLs via `services[...].endpoint`; operation paths (`/checkout-sessions`, `/orders/{id}`, …) are appended (`docs/specification/overview/index.md:236-264`, `docs/specification/shopping/checkout/rest.md:59-64`); examples use `https://business.example.com/ucp/v1` and `/ucp/mcp` (`docs/specification/overview/index.md:523`, `:530`) | MATCH (paths under the prefix are fixed by UCP: e.g. `/ucp/v1/checkout-sessions/{id}/complete`) |
| 8 | 3DS2 support (`docs/SPEC.md:39`, `:596`) | Standardized as extension `dev.ucp.common.payment.authentication` with Actions `dev.ucp.common.payment.three_ds_challenge` / `dev.ucp.common.payment.device_data_collection`, normally under `complete_in_progress` (`docs/specification/payment/extensions/authentication.md:25-38`, `docs/specification/payment/extensions/actions/three-ds-challenge.md:48-52`) | DIFFERS in mechanism — implement the Action flow when negotiated |
| 9 | Browser escalation `requires_escalation` → `continue_url`; on Stripe `requires_action` put the 3DS2 URL in `continue_url` (`docs/SPEC.md:39-40`, `:618-620`) | `requires_escalation` MUST carry `continue_url` and a `requires_buyer_input`/`requires_buyer_review` message (`docs/specification/shopping/checkout/index.md:949-950`, `:1024-1026`); 3DS via `continue_url` only in Scenario B example with code `requires_3ds` (`docs/specification/overview/index.md:1998-2020`); normative `continue_url` = handoff to business UI (`docs/specification/shopping/checkout/index.md:944-945`) | MATCH for the escalation rule; OPEN QUESTION for putting a PSP 3DS URL directly in `continue_url` |
| 10 | Internal states `incomplete`/`ready`/`escalated`/`processing`/`completed`/`canceled` (`docs/SPEC.md:262`) | Wire enum `incomplete`, `requires_escalation`, `ready_for_complete`, `complete_in_progress`, `completed`, `canceled` (`source/schemas/shopping/checkout.json:67-74`) | MATCH if mapped 1:1 (`ready`→`ready_for_complete`, `escalated`→`requires_escalation`, `processing`→`complete_in_progress`) |
| 11 | Idle session TTL 15 min (`docs/SPEC.md:588-589`) | `expires_at` default 6 h if not sent (`source/schemas/shopping/checkout.json:117-122`); 3DS needs `expires_at` covering the 600 s ACS window (`docs/specification/payment/extensions/actions/three-ds-challenge.md:209-213`) | NOT IN SOURCE (own policy) — must be surfaced as `expires_at` and leave room for 3DS |
| 12 | Merchant details (`legal_name`, `terms_url`, `privacy_url`, `return_policy_url`, …) in checkout responses (`docs/SPEC.md:590-594`) | Checkout has no merchant-detail fields; required `links[]` with `terms_of_service`, `privacy_policy`, `refund_policy`, `shipping_policy`, `faq` (`source/schemas/shopping/checkout.json:15`, `:101-108`; `docs/specification/shopping/checkout/index.md:1224-1230`) and optional `policies[]` | DIFFERS — map to `links[]`/`policies[]` |
| 13 | Order statuses `processing`/`shipped`/`delivered`/`canceled`/`refunded` (`docs/SPEC.md:309`) | No order status; line-item `status` (`processing`,`partial`,`fulfilled`,`removed`), `fulfillment.events[].type` (open), `adjustments[]` (`source/schemas/shopping/types/order_line_item.json:54-63`, `source/schemas/shopping/order.json:63-89`) | DIFFERS — internal only; wire form is the full order snapshot |
| 14 | Webhook outbox with `event_type` `order.created`/`order.updated`/`order.shipped`/`order.refunded`, guaranteed delivery (`docs/SPEC.md:315-327`, `:640-644`) | Webhook body = full order entity, no event-type field; `Webhook-Id`, `Webhook-Timestamp`, RFC 9421 signature + `UCP-Agent`; MUST retry; URL from platform `config.webhook_url` (`docs/specification/shopping/order/index.md:683-812`) | MATCH on retry/signing; `event_type` NOT IN SOURCE (internal only) |
| 15 | Order webhooks from WooCommerce verified with `X-WC-Webhook-Signature` (`docs/SPEC.md:640-643`) | Not UCP | NOT IN SOURCE (WooCommerce side) |
| 16 | `Stripe SPT` payment, `payment_method_data[shared_payment_granted_token]` (`docs/SPEC.md:601`, `:609-612`, `:275`) | No Stripe/SPT handler in UCP; no concrete handler defined (`docs/specification/overview/index.md:3719-3720`) | NOT IN SOURCE |
| 17 | Commerce idempotency table (`docs/SPEC.md:330-335`) | Store ≥24 h (48 h rec.), SHA-256 of raw body, 409 on mismatch, 503 on storage failure (`docs/specification/signatures.md:828-848`) | MATCH in concept; retention/fail-closed rules must be added |
| 18 | `Signature-Agent` verified against `trusted_key_directories` (`docs/SPEC.md:453-459`) | For UCP, `Signature-Agent` (WBA) is optional; default key lookup is `UCP-Agent` → `keys[]` (`docs/specification/overview/index.md:1601-1616`) | MATCH for WBA; UCP verification must also implement `UCP-Agent` lookup |
| 19 | Native buy button requires "linking Google Merchant Center for UCP" (`docs/SPEC.md:55-56`) | Not mentioned; UCP claims permissionless onboarding (`docs/specification/overview/index.md:1386-1388`) | NOT IN SOURCE |
| 20 | Stateless `driver: "json_ld"` exempt from signature (`docs/SPEC.md:586-587`) | — | NOT IN SOURCE (own policy) |
| 21 | Signing key from `ucp_signing_key_file` PEM (`docs/SPEC.md:688`) | Business signs webhooks (MUST) and should sign complete responses with a key listed in its `keys[]` (`docs/specification/shopping/order/index.md:757-762`, `docs/specification/signatures.md:870-873`) | MATCH (PEM must be exported as a public JWK into `keys[]`) |

---

## 12. OPEN QUESTION summary

1. Literal `ucp.version` value; commit `87dd4b1f…` ↔ tag `v2026-08-25` unverifiable (header).
2. `ucp.capabilities` "Array" in prose vs object in schema (§2.2).
3. `version_unsupported` body shape: `{code, content}` vs `error_response` (§2.4).
4. `Content-Digest`: raw bytes (signatures.md) vs JCS (OpenAPI header) (§3.3).
5. Examples omit `ucp-agent` from covered components (checkout REST, order webhook) (§3.4).
6. `coverage_insufficient` not a registered error code (§3.7).
7. `Idempotency-Key`: required vs SHOULD vs complete/cancel-only; uuid vs any ≥128-bit string (§4.2).
8. `Request-Id` required in OpenAPI only (§4.2).
9. `UCP-Agent` URL must be `/.well-known/ucp` (OpenAPI) vs unconstrained (signatures.md) (§4.2).
10. No error code / status for non-cancelable checkout (§4.5).
11. HTTP status for Get of unknown/expired checkout (§4.8).
12. 3DS: Action flow vs `requires_escalation` + PSP URL in `continue_url`; `requires_3ds` code only in an example (§5).
13. MCP: `meta["ucp-agent"]` vs HTTP `UCP-Agent` precedence (§6).
14. Order webhook URL: profile `config.webhook_url` vs partner onboarding; `event_id`/`created_time` fields; no retry schedule (§7).
15. No Stripe SPT handler: handler name, schema host, credential `type` undefined (§10).
