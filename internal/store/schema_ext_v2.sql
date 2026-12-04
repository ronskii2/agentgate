-- AgentGate storage extensions v2 (not part of SPEC §4; see docs/PHASES.md D2/D4).

-- Signed x402 payment payloads kept while a receipt is not terminal, so that a
-- settlement that came back as settlement_pending (or whose /settle call failed in
-- transit) can be reconciled with the facilitator. The payload is a signed EIP-3009
-- authorization (public on-chain data once settled, no PII). Deleted when the receipt
-- reaches a terminal state.
CREATE TABLE IF NOT EXISTS receipt_payloads (
    receipt_id        INTEGER PRIMARY KEY REFERENCES payment_receipts(id),
    x402_version      INTEGER NOT NULL,
    payload_json      TEXT NOT NULL,
    requirements_json TEXT NOT NULL,
    req_body_hash     TEXT NOT NULL DEFAULT '',
    settle_attempts   INTEGER NOT NULL DEFAULT 0,
    created_at        INTEGER NOT NULL
);
