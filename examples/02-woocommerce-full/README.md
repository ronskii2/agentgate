# 02 — WooCommerce + Stripe, full agentic checkout

A local test bed: WordPress + WooCommerce + the WooCommerce Stripe gateway (test
mode) behind AgentGate in `front_proxy` mode. It exercises everything SPEC §8.2.2
asks of a real store: ACP, UCP and MCP checkout sessions, the Order-First saga
(WooCommerce order first, then the Stripe charge, then `processing` with the `ch_…`
charge id in `transaction_id`), WooCommerce order webhooks, refunds from the
WooCommerce admin, the ACP product feed and `agentgate sync`.

> This is a test bed, not a production recipe. WordPress talks plain HTTP inside the
> Compose network and the helper plugin in `wp/` relaxes WordPress's webhook URL
> checks for one internal host name. Do not copy those files to a real shop.

## Start

```sh
cp .env.example .env              # Stripe TEST keys, random secrets
docker compose up -d db wordpress
docker compose run --rm setup     # WooCommerce, Stripe gateway, products, API keys, webhooks
docker compose up -d agentgate
```

Trust Caddy's internal CA or pass `-k` to curl. Then:

```sh
curl -sk https://shop.localhost:8443/llms.txt
curl -sk https://shop.localhost:8443/.well-known/ucp | jq .
agentgate audit https://shop.localhost:8443 --profile wordpress --allow-private --insecure
docker compose exec agentgate agentgate sync --config /etc/agentgate/agentgate.yaml
```

## An ACP checkout by hand

```sh
KEY=<one of ACP_PLATFORM_BEARER_KEYS>
H=(-H "Authorization: Bearer $KEY" -H "API-Version: 2026-04-17" -H "Content-Type: application/json")
curl -sk "${H[@]}" -H "Idempotency-Key: $(uuidgen)" https://shop.localhost:8443/acp/checkout_sessions -d '{
  "currency": "usd",
  "line_items": [{"id": "<offer id from the feed>", "quantity": 1}],
  "fulfillment_details": {"name": "Ada Buyer", "email": "ada@example.com",
    "address": {"name": "Ada Buyer", "line_one": "1 Main St", "city": "San Francisco",
                "state": "CA", "country": "US", "postal_code": "94105"}}
}'
```

Complete it with a Stripe test Shared Payment Token (`spt_…`, created with Stripe's
`/v1/test_helpers/shared_payment/granted_tokens` helper). The WooCommerce order moves
to `processing`; refund it from the WooCommerce admin and the Stripe gateway refunds
the charge.

## Live conformance gate

`make conformance-live` runs the same flow automatically against this test bed:

```sh
export WOO_TEST_BASE_URL=http://localhost:8081
export WOO_TEST_CONSUMER_KEY=... WOO_TEST_CONSUMER_SECRET=...   # from .env
export STRIPE_RESTRICTED_TEST_KEY=rk_test_...
export BASE_SEPOLIA_RPC_URL=https://sepolia.base.org X402_TEST_BUYER_KEY=0x...
export X402_TEST_PAY_TO=0x...                        # optional, another wallet you own
export X402_TEST_FACILITATOR_URL=https://...         # optional, any x402 v2 facilitator for eip155:84532
make conformance-live
```

The buyer wallet needs Base Sepolia test USDC (for example from Circle's testnet
faucet); it needs no ETH, the facilitator pays the gas.

The restricted key (Stripe Dashboard → API keys → Create secret key → Custom
permissions) needs: Payment Intents — write, Charges and Refunds — write, Shared
Payment Token Test Helpers — write, Shared Payment Tokens — read.
The target refuses to start (exit 2) when any variable is missing, and a skipped live
test fails it.
