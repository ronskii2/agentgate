-- AgentGate storage extensions v1 (not part of SPEC §4; see docs/PHASES.md D2).

-- Small key/value state: sync cursors, generated secrets fingerprints, schema notes.
CREATE TABLE IF NOT EXISTS kv (
    k          TEXT PRIMARY KEY,
    v          TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);

-- Webhook targets registered by platforms for order events (ACP/UCP).
CREATE TABLE IF NOT EXISTS webhook_targets (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    protocol    TEXT NOT NULL,
    actor_key_hash TEXT NOT NULL,
    target_url  TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    UNIQUE (protocol, actor_key_hash, target_url)
);

-- Link from checkout sessions to the platform webhook target to notify.
CREATE INDEX IF NOT EXISTS idx_outbox_pending ON webhook_outbox(status, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_vouchers_status ON retry_vouchers(status, expires_at);
CREATE INDEX IF NOT EXISTS idx_failed_ff_open ON failed_fulfillments(resolved, next_retry_at);
CREATE INDEX IF NOT EXISTS idx_idem_expiry ON idempotency_keys(expires_at);
CREATE INDEX IF NOT EXISTS idx_receipts_state_lease ON payment_receipts(state, lease_expires_at);
