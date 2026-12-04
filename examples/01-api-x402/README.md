# 01 — JSON API with x402 pay-per-call

AgentGate terminates TLS for `api.example.com`, proxies to the API on
`127.0.0.1:8080`, turns `openapi.json` into MCP tools at `/mcp`, and charges for two
endpoints with x402 on Base Sepolia.

```sh
export INTERNAL_UPSTREAM_API_KEY="Bearer <origin-api-key>"   # only if the origin needs it
agentgate validate --config agentgate.yaml
agentgate run --config agentgate.yaml
```

## Dry run first

With `dry_run: true` every matched request gets the price advertised but nothing is
charged; `agentgate top` shows how many requests would have paid. Check what agents
see:

```sh
curl -si https://api.example.com/v1/forecast?lat=1&lon=2 | grep -i payment-required
```

## Going live (testnet)

1. Set `pay_to` to an address you control (validate refuses placeholders and well-known
   example addresses when `dry_run: false`).
2. `agentgate validate --config agentgate.yaml --online --rpc https://sepolia.base.org`
   checks the USDC contract's `name()`, `version()` and `decimals()`.
3. Set `dry_run: false`, reload: `agentgate reload --config agentgate.yaml`.

For Base mainnet use `preset: "base-mainnet-usdc"` with the `cdp` or
`http_facilitator` facilitator driver; the public `x402_testnet` facilitator is for
testnets only.

## Refunds

A payment that settled but whose upstream call failed lands in the refund ledger:

```sh
agentgate refunds list --config agentgate.yaml
agentgate refunds mark <id> --tx 0x<transaction hash> --config agentgate.yaml
```

AgentGate is non-custodial: it never holds keys, so refunds are sent by you from your
wallet and recorded here.
