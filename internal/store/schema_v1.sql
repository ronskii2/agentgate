-- AgentGate storage schema v1. Copied verbatim from docs/SPEC.md §4 (DDL only;
-- the PRAGMAs are applied on every connection by store.Open).
-- 1. Content pages and documentation
CREATE TABLE resources (
    id                INTEGER PRIMARY KEY, -- stable rowid for FTS5, safe across VACUUM
    path              TEXT NOT NULL UNIQUE,
    canonical_url     TEXT NOT NULL,
    is_native_md      INTEGER NOT NULL DEFAULT 0, -- 1 if the upstream really serves its own .md file
    title             TEXT NOT NULL,
    summary           TEXT NOT NULL,
    section           TEXT NOT NULL DEFAULT 'general',
    priority          INTEGER NOT NULL DEFAULT 0,
    markdown_body     TEXT NOT NULL,
    estimated_tokens  INTEGER NOT NULL, -- estimate via offline o200k_base
    html_bytes        INTEGER NOT NULL,
    md_bytes          INTEGER NOT NULL,
    content_hash      TEXT NOT NULL,
    etag              TEXT NOT NULL,
    render_status     TEXT NOT NULL DEFAULT 'ok', -- 'ok' | 'csr_empty_shell' | 'parse_error'
    access_policy     TEXT NOT NULL DEFAULT 'public', -- 'public' | 'x402' | 'excluded'
    updated_at        INTEGER NOT NULL
);

CREATE VIRTUAL TABLE resources_fts USING fts5(
    title, summary, section, markdown_body,
    content='resources', content_rowid='id'
);

CREATE TRIGGER resources_ai AFTER INSERT ON resources WHEN new.render_status = 'ok' BEGIN
    INSERT INTO resources_fts(rowid, title, summary, section, markdown_body)
    VALUES (new.id, new.title, new.summary, new.section, new.markdown_body);
END;
CREATE TRIGGER resources_ad AFTER DELETE ON resources WHEN old.render_status = 'ok' BEGIN
    INSERT INTO resources_fts(resources_fts, rowid, title, summary, section, markdown_body)
    VALUES ('delete', old.id, old.title, old.summary, old.section, old.markdown_body);
END;
CREATE TRIGGER resources_au AFTER UPDATE ON resources BEGIN
    -- Deviation from SPEC §4 (see docs/PHASES.md D1): the FTS5 'delete' command is
    -- issued only for rows that were actually indexed. Deleting a never-indexed row
    -- (render_status != 'ok') from an external-content FTS5 table corrupts the index.
    INSERT INTO resources_fts(resources_fts, rowid, title, summary, section, markdown_body)
    SELECT 'delete', old.id, old.title, old.summary, old.section, old.markdown_body
    WHERE old.render_status = 'ok';
    INSERT INTO resources_fts(rowid, title, summary, section, markdown_body)
    SELECT new.id, new.title, new.summary, new.section, new.markdown_body
    WHERE new.render_status = 'ok';
END;

-- 2. Product offers
-- offer_id derivation rule:
--   WooCommerce: 'wc_' || product_id || '_' || coalesce(variation_id, 0) (does not change when the URL slug changes!)
--   JSON-LD:     'gtin_' || gtin, else 'sku_' || sku, else 'id_' || @id, and only as a last resort a hash of the URL
CREATE TABLE offers (
    id               INTEGER PRIMARY KEY, -- stable rowid for FTS5
    offer_id         TEXT NOT NULL UNIQUE,
    sku              TEXT,
    gtin             TEXT,
    parent_group_id  TEXT,
    title            TEXT NOT NULL,
    description      TEXT NOT NULL,
    brand            TEXT,
    category         TEXT,
    price_minor      INTEGER NOT NULL,
    currency         TEXT NOT NULL,
    availability     TEXT NOT NULL, -- 'in_stock' | 'out_of_stock' | 'preorder' | 'backorder'
    stock_qty        INTEGER,
    item_condition   TEXT NOT NULL DEFAULT 'new',
    fulfillment_kind TEXT NOT NULL DEFAULT 'physical', -- 'physical' | 'digital'
    attributes_json  TEXT NOT NULL DEFAULT '{}',
    images_json      TEXT NOT NULL DEFAULT '[]',
    source_url       TEXT NOT NULL,
    checkout_url     TEXT,
    updated_at       INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_offers_sku_nonempty ON offers(sku) WHERE sku IS NOT NULL AND sku != '';

CREATE VIRTUAL TABLE offers_fts USING fts5(
    sku, title, description, brand, category, attributes_json,
    content='offers', content_rowid='id'
);

CREATE TRIGGER offers_ai AFTER INSERT ON offers BEGIN
    INSERT INTO offers_fts(rowid, sku, title, description, brand, category, attributes_json)
    VALUES (new.id, coalesce(new.sku, ''), new.title, new.description, coalesce(new.brand, ''), coalesce(new.category, ''), new.attributes_json);
END;
CREATE TRIGGER offers_ad AFTER DELETE ON offers BEGIN
    INSERT INTO offers_fts(offers_fts, rowid, sku, title, description, brand, category, attributes_json)
    VALUES ('delete', old.id, coalesce(old.sku, ''), old.title, old.description, coalesce(old.brand, ''), coalesce(old.category, ''), old.attributes_json);
END;
CREATE TRIGGER offers_au AFTER UPDATE ON offers BEGIN
    INSERT INTO offers_fts(offers_fts, rowid, sku, title, description, brand, category, attributes_json)
    VALUES ('delete', old.id, coalesce(old.sku, ''), old.title, old.description, coalesce(old.brand, ''), coalesce(old.category, ''), old.attributes_json);
    INSERT INTO offers_fts(rowid, sku, title, description, brand, category, attributes_json)
    VALUES (new.id, coalesce(new.sku, ''), new.title, new.description, coalesce(new.brand, ''), coalesce(new.category, ''), new.attributes_json);
END;

-- 3. Operations from OpenAPI 3.0/3.1
CREATE TABLE operations (
    op_id               TEXT PRIMARY KEY,
    http_method         TEXT NOT NULL,
    upstream_path       TEXT NOT NULL,
    summary             TEXT NOT NULL,
    description         TEXT NOT NULL,
    input_schema_json   TEXT NOT NULL,
    output_schema_json  TEXT,
    safety_class        TEXT NOT NULL, -- 'read' | 'write' | 'destructive'
    mcp_exposed         INTEGER NOT NULL DEFAULT 0,
    auth_mode           TEXT NOT NULL, -- 'none' | 'static_key' | 'passthrough_bearer'
    x402_rule_id        TEXT,
    updated_at          INTEGER NOT NULL
);

-- 4. Checkout sessions and distributed saga step
CREATE TABLE checkout_sessions (
    id                       TEXT PRIMARY KEY,
    protocol                 TEXT NOT NULL, -- 'acp' | 'ucp' | 'mcp'
    actor_key_hash           TEXT NOT NULL, -- for per-client open-session quotas
    internal_state           TEXT NOT NULL, -- 'incomplete' | 'ready' | 'escalated' | 'processing' | 'completed' | 'canceled'
    saga_step                TEXT NOT NULL DEFAULT 'none',
    -- 'none' | 'creating_pending_order' | 'verifying_totals' | 'charging_payment' | 'capturing_payment' | 'marking_order_paid' | 'compensating' | 'done'
    currency                 TEXT NOT NULL,
    line_items_json          TEXT NOT NULL,
    buyer_json               TEXT,          -- wiped after 24h
    shipping_address_json    TEXT,          -- wiped after 24h
    fulfillment_options_json TEXT NOT NULL DEFAULT '[]',
    selected_fulfillment_id  TEXT,
    totals_json              TEXT NOT NULL,
    messages_json            TEXT NOT NULL DEFAULT '[]',
    continue_url             TEXT,
    upstream_cart_token      TEXT,
    upstream_order_id        TEXT,
    payment_provider         TEXT,          -- 'stripe_spt' | 'x402' | 'browser_handoff'
    payment_intent_id        TEXT,
    stripe_charge_id         TEXT,          -- ch_... for a regular refund in WooCommerce
    pii_redacted             INTEGER NOT NULL DEFAULT 0,
    lease_expires_at         INTEGER,       -- to recover stuck sagas after a process crash
    expires_at               INTEGER NOT NULL,
    completed_at             INTEGER,
    created_at               INTEGER NOT NULL,
    updated_at               INTEGER NOT NULL
);
CREATE INDEX idx_sessions_actor_open ON checkout_sessions(actor_key_hash, internal_state);
CREATE INDEX idx_sessions_saga_recovery ON checkout_sessions(internal_state, lease_expires_at);
CREATE INDEX idx_sessions_pii_gc ON checkout_sessions(pii_redacted, internal_state, updated_at);

-- 5. Local stock reservations (for the digital driver and limits)
CREATE TABLE stock_reservations (
    reservation_id      TEXT PRIMARY KEY,
    checkout_session_id TEXT NOT NULL REFERENCES checkout_sessions(id) ON DELETE CASCADE,
    offer_id            TEXT NOT NULL REFERENCES offers(offer_id) ON DELETE CASCADE,
    qty                 INTEGER NOT NULL,
    status              TEXT NOT NULL, -- 'active' | 'committed' | 'released'
    expires_at          INTEGER NOT NULL,
    created_at          INTEGER NOT NULL
);
CREATE INDEX idx_reservations_active ON stock_reservations(offer_id, status, expires_at);

-- 6. Order lifecycle and outgoing webhook queue (Transactional Outbox)
CREATE TABLE orders (
    order_id            TEXT PRIMARY KEY,
    checkout_session_id TEXT UNIQUE REFERENCES checkout_sessions(id),
    upstream_order_id   TEXT NOT NULL UNIQUE,
    protocol            TEXT NOT NULL,
    status              TEXT NOT NULL, -- 'processing' | 'shipped' | 'delivered' | 'canceled' | 'refunded'
    tracking_json       TEXT NOT NULL DEFAULT '[]',
    totals_json         TEXT NOT NULL,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL
);

CREATE TABLE webhook_outbox (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    order_id        TEXT NOT NULL REFERENCES orders(order_id),
    target_url      TEXT NOT NULL,
    event_type      TEXT NOT NULL, -- 'order.created' | 'order.updated' | 'order.shipped' | 'order.refunded'
    payload_json    TEXT NOT NULL, -- wiped 24h after delivery
    pii_redacted    INTEGER NOT NULL DEFAULT 0,
    status          TEXT NOT NULL DEFAULT 'pending', -- 'pending' | 'delivered' | 'dead_letter'
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at INTEGER NOT NULL,
    delivered_at    INTEGER,
    created_at      INTEGER NOT NULL
);

-- 7. Idempotency keys (with a lease against hanging forever after a crash)
CREATE TABLE idempotency_keys (
    scope            TEXT NOT NULL,
    idem_key         TEXT NOT NULL,
    endpoint         TEXT NOT NULL,
    request_hash     TEXT NOT NULL,
    status_code      INTEGER,       -- NULL while the request is in flight
    response_headers TEXT,
    response_body    TEXT,          -- deleted entirely when the TTL (24h) expires
    lease_expires_at INTEGER NOT NULL,
    created_at       INTEGER NOT NULL,
    expires_at       INTEGER NOT NULL,
    PRIMARY KEY (scope, idem_key)
);

-- 8. x402 payment register
CREATE TABLE payment_receipts (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    network          TEXT NOT NULL, -- CAIP-2: 'eip155:8453' | 'eip155:84532'
    asset            TEXT NOT NULL, -- ERC-20 contract address, lowercase
    payer_address    TEXT NOT NULL,
    client_nonce     TEXT NOT NULL, -- 32-byte hex EIP-3009 nonce
    pay_to           TEXT NOT NULL,
    amount_atomic    TEXT NOT NULL,
    state            TEXT NOT NULL, -- 'verifying' | 'verified_inflight' | 'settling' | 'settled' | 'aborted' | 'failed_settle'
    tx_hash          TEXT,
    route_target     TEXT NOT NULL,
    lease_expires_at INTEGER NOT NULL,
    error_detail     TEXT,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    UNIQUE (network, asset, payer_address, client_nonce)
);
CREATE INDEX idx_receipts_payer_state ON payment_receipts(network, asset, payer_address, state);

-- 9. Long-lived retry credits and the x402 refund ledger
CREATE TABLE retry_vouchers (
    voucher_id    TEXT PRIMARY KEY,
    receipt_id    INTEGER NOT NULL UNIQUE REFERENCES payment_receipts(id),
    payer_address TEXT NOT NULL,
    route_target  TEXT NOT NULL,
    req_body_hash TEXT NOT NULL,
    status        TEXT NOT NULL DEFAULT 'active', -- 'active' | 'redeemed' | 'moved_to_refund'
    expires_at    INTEGER NOT NULL, -- +7 days by default
    created_at    INTEGER NOT NULL
);

CREATE TABLE refund_ledger (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    receipt_id    INTEGER NOT NULL UNIQUE REFERENCES payment_receipts(id),
    network       TEXT NOT NULL,
    asset         TEXT NOT NULL,
    payer_address TEXT NOT NULL,
    amount_atomic TEXT NOT NULL,
    original_tx   TEXT,
    reason        TEXT NOT NULL, -- 'upstream_5xx_voucher_expired' | 'client_requested_refund'
    status        TEXT NOT NULL DEFAULT 'refund_due', -- 'refund_due' | 'refunded_manually'
    refund_tx     TEXT,
    created_at    INTEGER NOT NULL,
    resolved_at   INTEGER
);

-- 10. Emergency reconciliation queue for payments and orders
CREATE TABLE failed_fulfillments (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    checkout_session_id TEXT NOT NULL,
    upstream_order_id   TEXT,
    payment_intent_id   TEXT NOT NULL,
    stage               TEXT NOT NULL, -- 'mark_paid_failed' | 'auto_refund_failed' | 'cancel_hold_failed'
    payload_json        TEXT NOT NULL, -- wiped 24h after resolved = 1
    pii_redacted        INTEGER NOT NULL DEFAULT 0,
    retry_count         INTEGER NOT NULL DEFAULT 0,
    next_retry_at       INTEGER NOT NULL,
    resolved            INTEGER NOT NULL DEFAULT 0,
    last_error          TEXT,
    resolved_at         INTEGER,
    created_at          INTEGER NOT NULL
);

-- 11. Local agent-traffic telemetry
CREATE TABLE agent_events (
    id                 INTEGER PRIMARY KEY AUTOINCREMENT,
    ts                 INTEGER NOT NULL,
    agent_id           TEXT NOT NULL,
    auth_tier          TEXT NOT NULL,
    protocol           TEXT NOT NULL,
    method             TEXT NOT NULL,
    path               TEXT NOT NULL,
    status_code        INTEGER NOT NULL,
    bytes_sent         INTEGER NOT NULL,
    estimated_tokens   INTEGER NOT NULL DEFAULT 0,
    html_bytes_saved   INTEGER NOT NULL DEFAULT 0,
    revenue_usd_micros INTEGER NOT NULL DEFAULT 0,
    shadow_usd_micros  INTEGER NOT NULL DEFAULT 0,
    error_code         TEXT,
    latency_us         INTEGER NOT NULL
);
CREATE INDEX idx_agent_events_ts ON agent_events(ts);
