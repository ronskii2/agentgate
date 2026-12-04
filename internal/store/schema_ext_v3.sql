-- AgentGate storage extensions v3 (commerce; not part of SPEC §4; see docs/PHASES.md D2).

-- Payment attempt counter: a declined Stripe SPT attempt cannot reuse the
-- PaymentIntent idempotency key with a new token (SPEC_LOCK_NOTES S5).
ALTER TABLE checkout_sessions ADD COLUMN payment_attempt INTEGER NOT NULL DEFAULT 0;
-- The Shared Payment Token of the current attempt: needed by saga_reconciler to
-- replay the identical PaymentIntent create within Stripe's idempotency window
-- (SPEC_LOCK_NOTES S2). Scrubbed by pii_scrubber.
ALTER TABLE checkout_sessions ADD COLUMN spt_token TEXT;
-- Protocol-specific session data that is not PII (negotiated UCP version and
-- capabilities, platform profile URL, currency minor units, cart quote details).
ALTER TABLE checkout_sessions ADD COLUMN meta_json TEXT NOT NULL DEFAULT '{}';
-- Platform webhook target for the order of this session.
ALTER TABLE checkout_sessions ADD COLUMN webhook_target TEXT;

-- Inbound webhook deliveries already processed (WooCommerce has no replay
-- protection; deliveries are deduplicated by X-WC-Webhook-Delivery-ID).
CREATE TABLE IF NOT EXISTS inbound_webhooks (
    source      TEXT NOT NULL,
    delivery_id TEXT NOT NULL,
    received_at INTEGER NOT NULL,
    PRIMARY KEY (source, delivery_id)
);

CREATE INDEX IF NOT EXISTS idx_orders_upstream ON orders(upstream_order_id);
CREATE INDEX IF NOT EXISTS idx_reservations_session ON stock_reservations(checkout_session_id, status);
