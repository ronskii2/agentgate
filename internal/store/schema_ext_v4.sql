-- AgentGate storage extensions v4 (security and concurrency hardening; see docs/PHASES.md D2).

-- Lease for atomic retry voucher redemption (prevents concurrent redemption / refund races).
ALTER TABLE retry_vouchers ADD COLUMN lease_expires_at INTEGER NOT NULL DEFAULT 0;

-- Optimistic locking version for checkout_sessions (prevents lost updates across concurrent requests).
ALTER TABLE checkout_sessions ADD COLUMN version INTEGER NOT NULL DEFAULT 1;
UPDATE checkout_sessions SET version = 1 WHERE version = 0;

-- Lease ownership token for idempotency keys (prevents an expired slow request from clobbering a newer one).
ALTER TABLE idempotency_keys ADD COLUMN lease_token TEXT;

-- Stable Webhook-Id (for UCP retry deduplication) and dispatch lease (prevents duplicate sends across reloads).
ALTER TABLE webhook_outbox ADD COLUMN webhook_id TEXT;
ALTER TABLE webhook_outbox ADD COLUMN lease_expires_at INTEGER NOT NULL DEFAULT 0;
