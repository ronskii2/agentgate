# 04 — Digital store: Stripe SPT and x402

Digital goods listed in `catalog.json` are sold through ACP (Stripe Shared Payment
Token) and through the MCP checkout tools, where an agent can pay with x402 USDC.
AgentGate keeps stock for limited items (`stock_qty`) with per-session reservations
and hands out the delivery URL from `delivery_url_template` once the order is paid.

```sh
export ACP_PLATFORM_BEARER_KEYS=... ACP_FEED_TOKEN=... STRIPE_RESTRICTED_KEY=rk_test_...
agentgate validate --config agentgate.yaml
agentgate run --config agentgate.yaml
agentgate sync --config agentgate.yaml --catalog      # reload catalog.json now
```

## MCP checkout with x402

An agent calls `create_checkout_session`, then `complete_checkout_session` without
payment and gets the x402 `PaymentRequired` result for the session total. It signs
the payment and repeats the call with `_meta["x402/payment"]`; the result carries the
completed session with the order and `_meta["x402/payment-response"]`.

Orders are paid only with `dry_run: false` and your own `pay_to` address. Settlement
happens before the order is marked paid (`settle_first`), so a failed settlement
never produces a paid order.

## The catalog file

| Field | Meaning |
| --- | --- |
| `offer_id` | Stable id used in checkout line items |
| `title`, `description` | Shown to agents and in the ACP feed |
| `price_minor`, `currency` | Price in minor units (cents) |
| `availability` | `in_stock` or `out_of_stock` |
| `stock_qty` | Optional: limited copies; omitted means unlimited |
| `source_url` | Product page for buyers |
| `images` | Optional image URLs |
| `sku`, `brand`, `category`, `attributes` | Optional, passed to the ACP feed |
