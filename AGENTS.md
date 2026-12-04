# AgentGate — rules for contributors and coding agents

## Source of truth
- `docs/SPEC.md` defines the v1.0 scope. `docs/PHASES.md` maps every SPEC requirement
  to a phase. Do not add features outside the SPEC without recording them in
  `docs/PHASES.md` (Deviations table).
- Protocol details (x402, ACP, UCP, Web Bot Auth, RFC 9421, Stripe SPT) come **only**
  from the frozen files in `testdata/specs/upstream/` (pinned by
  `testdata/specs/MANIFEST.lock.json`). Never reconstruct field names, schemas or error
  codes from memory. When the frozen source and `docs/SPEC.md` disagree, the frozen
  source wins and the difference goes into `testdata/specs/SPEC_LOCK_NOTES.md`.

## Phase discipline
- Phases run strictly in order: 0 → 1 → 2 → 3 → 4. No business logic before Phase 0
  is closed.
- At the end of every phase run the gate procedure from `docs/PHASES.md`: re-read the
  referenced SPEC sections, fill in evidence (implementation + test) for every item,
  record deviations explicitly, update the phase log. A phase is not closed while any
  of its items is unchecked and not listed as a deviation.

## Language
- Everything in the repository is in English: code, comments, docs, commit messages,
  log lines, CLI output.

## Engineering axioms (SPEC §2) — never violate
1. HTTP/TLS, reverse proxy and FastCGI only through Caddy v2. No hand-written servers.
2. No LLM calls inside the gateway.
3. Non-custodial: never store merchant wallet keys or raw card data.
4. `CGO_ENABLED=0`; no network access at startup; embed reference data with `go:embed`.
5. `PRAGMA secure_delete = ON` on every SQLite connection; PII never reaches logs.

## Testing
- `make test` and `make conformance-offline` must pass with the network disabled.
- Tests that need real secrets/network belong to `make conformance-live`; they call
  `t.Skip` when env vars are missing, and the Make target exits 2 instead of passing.
  Never report a skipped live check as passed.

## Toolchain
- Go 1.26.10+ (`go.mod` declares `go 1.26.10`, required by the x402 Go module). Build with `CGO_ENABLED=0 -trimpath`.
