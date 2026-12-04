# AgentGate

**Status: pre-alpha, under active development. Nothing here is usable yet.**

AgentGate is an open-source gateway for the agentic web. It is a specialized
[Caddy v2](https://caddyserver.com) build that sits in front of an existing website,
store or REST API (or next to an existing Nginx, Apache or LiteSpeed in `sidecar`
mode) and exposes five standard agent-facing interfaces without changes to the origin
backend:

1. **Content** — `/llms.txt`, `/llms-full.txt`, per-section `/llms-{section}.txt`,
   `.md` mirrors of indexed pages, safe `Accept: text/markdown`.
2. **Tools** — an MCP server (Streamable HTTP) with docs/catalog search and tools
   generated from OpenAPI 3.0/3.1.
3. **Payments** — a non-custodial x402 (v2, v1-compatible) paywall for EVM networks
   on HTTP routes and individual MCP tools.
4. **ACP** — Agentic Commerce Protocol product feed, checkout sessions and order
   lifecycle.
5. **UCP** — Universal Commerce Protocol discovery, JWKS and checkout with 3DS2
   browser escalation.

See [`docs/SPEC.md`](docs/SPEC.md) for the full specification and
[`docs/PHASES.md`](docs/PHASES.md) for implementation progress.

## Token estimates

Markdown responses carry `X-Estimated-Tokens: <n>; tokenizer="o200k_base"`. The count
uses the OpenAI `o200k_base` vocabulary embedded in the binary (no network access).
For models outside the OpenAI family it is an approximation.

## Honest boundaries

- Implementing ACP/UCP covers the technical protocol requirements. A native buy button
  inside closed storefronts (ChatGPT, Google) additionally requires merchant
  registration with those platforms.
- x402 protects configured APIs, MCP tools and exports for every client. Public HTML
  pages that stay open to humans cannot be protected with `402` against a scraper that
  perfectly imitates a browser.

## License

Apache-2.0. See [LICENSE](LICENSE).
