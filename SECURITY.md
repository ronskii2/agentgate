# Security Policy

## Reporting a Vulnerability

AgentGate handles payment authorizations (x402), commerce checkout flows (ACP, UCP,
Stripe Shared Payment Tokens), cryptographic HTTP signatures (RFC 9421, Web Bot Auth),
and short-lived buyer PII. Please report security issues privately rather than opening
a public GitHub issue.

- **Private reporting:** Use GitHub Security Advisories on this repository
  (`Security` -> `Report a vulnerability`) or contact the maintainer privately via the
  repository's security contact.
- **What to include:** Affected component/file, reproduction steps or PoC, impact
  assessment (payment bypass, SSRF, signature forgery, PII leak, etc.), and suggested
  remediation if known.
- **Response timeline:** We aim to acknowledge reports within 48 hours and provide a
  fix or mitigation plan within 7 days for Critical/High issues.

## Security Model and Guarantees

AgentGate enforces five engineering axioms (`docs/SPEC.md` §2):

1. **Caddy v2 transport:** TLS, HTTP/3, reverse proxying and FastCGI are delegated to
   Caddy v2. Dotfiles (`.env`, `.git`, `.user.ini`) are denied on `upstream_fastcgi`
   origins, and the Caddy Admin API is disabled (`admin off`) unless `global.admin_socket`
   is explicitly configured.
2. **Non-custodial:** AgentGate never stores merchant wallet private keys or raw card
   numbers. x402 payments settle directly to `pay_to` through a facilitator; card payments
   use Stripe Shared Payment Tokens with restricted keys (`rk_*` only; `sk_*` refused).
3. **Zero SSRF on untrusted URLs:** All client-influenced outbound fetches (Web Bot Auth
   directories, UCP platform profiles, platform webhooks) run through `internal/netguard`,
   checking resolved IP addresses at `connect(2)` time with IPv6 zone-ID rejection and
   redirects disabled where required by protocol specs.
4. **Short-lived PII:** SQLite databases and `-wal`/`-shm` files are created with mode
   `0600` and `PRAGMA secure_delete = ON` on every connection. Buyer PII is redacted
   within `commerce.pii_retention_hours` (max 24h) and never written to access logs.
5. **Deterministic and offline:** Zero LLM calls in the gateway; `CGO_ENABLED=0`; no
   network access required at startup.

## Out of Scope

- Paywalling public HTML pages left open to anonymous browsers without authentication
  (see Honest Boundaries in `README.md`).
- Issues requiring root/local filesystem write access to `agentgate.yaml` or the
  configured Unix admin socket.
