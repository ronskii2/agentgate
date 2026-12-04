# Generic `webhook` commerce driver

The `webhook` driver connects AgentGate's checkout (ACP, UCP, MCP) to any merchant
backend that implements the small signed JSON protocol below. AgentGate runs the
Order-First saga (SPEC §4.4): it asks your backend for quotes, creates a pending
order **before** charging the Stripe Shared Payment Token, charges, then marks the
order paid. Your backend stays the source of truth for prices, stock, shipping and
taxes.

```yaml
commerce:
  driver: "webhook"
  webhook:
    order_url: "https://backend.example.com/agentgate/orders"     # required
    catalog_url: "https://backend.example.com/agentgate/catalog"  # optional
    secret_env: "MERCHANT_WEBHOOK_SECRET"                         # required
  stripe:
    enabled: true
    restricted_key_env: "STRIPE_RESTRICTED_KEY"
```

## Signatures

Every request in both directions carries

```
AgentGate-Signature: t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "." + raw body)>
```

where `secret` is the value of the environment variable named by `secret_env`. The
receiver recomputes the HMAC over the exact raw body bytes, compares in constant time
and rejects timestamps more than 5 minutes away from its clock. For `GET` requests
the body is empty, so the signed string is `t + "."`.

```python
import hmac, hashlib, time

def verify(secret: bytes, header: str, body: bytes, tolerance=300) -> bool:
    parts = dict(p.split("=", 1) for p in header.split(","))
    t, sig = int(parts["t"]), parts["v1"]
    if abs(time.time() - t) > tolerance:
        return False
    want = hmac.new(secret, f"{t}.".encode() + body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(want, sig.lower())
```

## Catalog: `GET catalog_url`

Returns a JSON array of offers, read on every catalog sync
(`catalog_sync_interval`, and `agentgate sync --catalog`). The array replaces the
previous catalog.

```json
[
  {
    "offer_id": "lamp_1",
    "sku": "LAMP-1",
    "gtin": "0012345678905",
    "title": "Desk Lamp",
    "description": "Adjustable LED desk lamp.",
    "brand": "Example",
    "category": "Home > Lighting",
    "price_minor": 4900,
    "currency": "USD",
    "availability": "in_stock",
    "stock_qty": 12,
    "item_condition": "new",
    "fulfillment_kind": "physical",
    "attributes": {"color": "black"},
    "images": ["https://shop.example.com/img/lamp.jpg"],
    "source_url": "https://shop.example.com/products/lamp"
  }
]
```

`offer_id`, `title`, `price_minor`, `currency`, `availability` and `source_url` are
required; `fulfillment_kind` is `physical` or `digital`; `availability` is `in_stock`,
`out_of_stock`, `backorder` or `preorder` (the last two can be bought). Prices are
integers in the currency's minor unit.

## Orders: `POST order_url`

One endpoint, one `action` field. Respond `200`/`201` with JSON (or `204` where no body
is needed), `404` when the order does not exist, any other status for a failure (the
saga treats it as retryable or compensates, see below).

### Shared shapes

`Session` (sent by AgentGate):

```json
{
  "id": "cs_5f0c…",
  "currency": "USD",
  "line_items": [
    {"id": "li_lamp_1", "offer_id": "lamp_1", "title": "Desk Lamp", "quantity": 2,
     "unit_minor": 4900, "total_minor": 9800, "tax_minor": 0, "kind": "physical",
     "sku": "LAMP-1", "url": "https://shop.example.com/products/lamp", "available": true}
  ],
  "buyer": {"email": "jane@example.com", "first_name": "Jane", "last_name": "Doe", "phone": "15551234567"},
  "shipping_address": {"name": "Jane Doe", "line1": "1 Main St", "line2": "", "city": "San Francisco",
                       "state": "CA", "country": "US", "postal_code": "94131", "phone": ""},
  "selected_fulfillment_options": ["std"],
  "totals": {"subtotal": 9800, "discount": 0, "fulfillment": 700, "tax": 0, "total": 10500, "exact": true}
}
```

`buyer` and `shipping_address` are absent until the agent supplies them. They are
personal data: do not log them, and keep them only as long as your own order needs
them. AgentGate scrubs its copy after `pii_retention_hours`.

`Order` (returned by your backend):

```json
{"order_id": "M-1001", "order_number": "1001", "status": "pending", "currency": "USD",
 "total_minor": 10500, "permalink_url": "https://shop.example.com/account/orders/1001"}
```

`status` is your order state: `pending` (created, unpaid), `processing` (paid),
`shipped`, `delivered`, `canceled`, `refunded`.

### `quote`

```json
{"action": "quote", "session": { …Session… }}
```

Response:

```json
{
  "currency": "USD",
  "line_items": [
    {"offer_id": "lamp_1", "unit_minor": 4900, "total_minor": 9800, "tax_minor": 0, "available": true}
  ],
  "fulfillment_options": [
    {"id": "std", "type": "shipping", "title": "Standard", "description": "3–5 business days",
     "amount_minor": 700, "tax_minor": 0, "carrier": "USPS"}
  ],
  "selected_fulfillment_options": ["std"],
  "totals": {"subtotal": 9800, "discount": 0, "fulfillment": 700, "tax": 0, "total": 10500},
  "messages": [
    {"type": "error", "code": "out_of_stock", "content": "Only 1 left.", "param": "$.line_items[0]"}
  ]
}
```

- Lines are matched by `offer_id`; a session line missing from the response is
  treated as unavailable.
- Return shipping options only once `shipping_address` is present, and echo back in
  `selected_fulfillment_options` only ids that are valid for that address.
- `messages[].type` is `error`, `warning` or `info`. Any `error` keeps the session out
  of `ready_for_payment`. Codes the protocols know: `missing`, `invalid`,
  `out_of_stock`, `payment_declined`, `requires_sign_in`, `requires_3ds`,
  `region_restricted`.
- `totals.total` must equal `subtotal - discount + fulfillment + tax`; AgentGate charges
  exactly this amount.

### `find_order`

```json
{"action": "find_order", "session_id": "cs_5f0c…"}
```

Return the non-canceled order created for this session, or `404`. AgentGate calls it
before `create_order` so that a lost `create_order` response never produces a second
order. Store the session id with the order to answer it.

### `create_order`

```json
{"action": "create_order", "session": { …Session… }}
```

Create an **unpaid** order (`pending`) with exactly the session's lines, address,
shipping option and totals, reserve stock, and return the `Order`. Must be idempotent
per `session.id`: if an order for the session already exists, return it.

If `total_minor` differs from the session total, AgentGate cancels the order before
any payment and returns the session to `ready_for_payment` with a `price_change`
warning, so the agent reviews the new totals; the old amount is never charged.
A `4xx` response is a definitive rejection: the session returns to
`ready_for_payment` with an `invalid` message. A `5xx` or a timeout is retried.

### `mark_paid`

```json
{"action": "mark_paid", "order_id": "M-1001", "session_id": "cs_5f0c…",
 "payment_intent_id": "pi_3P…", "charge_id": "ch_3P…"}
```

Record the payment (keep `charge_id`: you need it for refunds in Stripe) and move the
order to `processing`. Must be idempotent: after a failure the reconciler repeats
it every minute until it succeeds. If the order no longer exists (`404`), the charge
is refunded in Stripe and the session is canceled.

### `cancel_order`

```json
{"action": "cancel_order", "order_id": "M-1001", "session_id": "cs_5f0c…"}
```

Cancel an unpaid order and release its stock. Sent when the payment is declined, the
totals changed, or the session is canceled. Idempotent; `404` is accepted.

### `get_order`

```json
{"action": "get_order", "order_id": "M-1001"}
```

Return the current `Order`, or `404`. Used by crash recovery and by the reconciliation
of orders whose saga was interrupted.

## Order events: `POST /_agentgate/webhooks/merchant`

Tell AgentGate when an order changes after payment, so that it can notify the agent
platform (ACP `order_update`, UCP order webhooks). Send to your AgentGate site, signed
with the same secret:

```json
{
  "event_id": "evt_000123",
  "order_id": "M-1001",
  "status": "shipped",
  "tracking": {"carrier": "USPS", "tracking_number": "9400 1000 0000 0000 0000 00",
               "tracking_url": "https://tools.usps.com/go/TrackConfirmAction?tLabels=9400100000000000000000"},
  "refund": {"refund_id": "re_3P…", "amount_minor": 4900}
}
```

- `event_id` (required, unique per event): repeated deliveries of the same id are
  acknowledged and ignored.
- `order_id` (required): your order id, as returned by `create_order`.
- `status`: `processing`, `shipped`, `delivered`, `canceled` or `refunded`; may be
  omitted when the event only adds tracking or a refund.
- `tracking`: optional shipment details.
- `refund`: optional; `amount_minor` of a refund you issued (AgentGate does not issue
  card refunds for you outside the saga's own compensation).

Responses: `200 {"received": true}`; `401` for a bad signature; `400` for a malformed
event; `500` means AgentGate could not store it, retry later.

## Failure handling summary

| Step fails | What AgentGate does |
| --- | --- |
| `quote` | Session stays `not_ready_for_payment` with a retryable error |
| `create_order` | Nothing is charged; the agent may retry `complete` |
| `create_order` response lost | Next attempt finds the order with `find_order` |
| Totals differ from the session | `cancel_order`, session back to `ready_for_payment` (`price_change`) |
| Card declined | `cancel_order`, session back to `ready_for_payment` (`payment_declined`) |
| 3DS required | The pending order is kept; the session moves to `requires_escalation` with a `continue_url` for the buyer |
| `mark_paid` fails | Retried by the reconciler every minute; the charge is never lost |
| Order deleted after the charge | The charge is refunded in Stripe, the session is canceled |
| AgentGate crashes mid-saga | On restart the reconciler resumes each session from its saga step, using `find_order` / `get_order` |
