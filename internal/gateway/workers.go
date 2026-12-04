package gateway

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
)

// System workers of SPEC §5.6. They run every WorkerInterval and immediately at
// process start, in this order. Modules contribute their parts with AddWorker.
const (
	WorkerStaleLeaseReaper = "stale_lease_reaper"
	WorkerSessionVoucherGC = "session_and_voucher_gc"
	WorkerPIIScrubber      = "pii_scrubber"
)

// WorkerInterval is the SPEC §5.6 period.
const WorkerInterval = 60 * time.Second

// Redacted replaces PII in scrubbed records.
const Redacted = "[REDACTED]"

var workerOrder = []string{WorkerStaleLeaseReaper, WorkerSessionVoucherGC, WorkerPIIScrubber}

// WorkerFunc is one part of a system worker.
type WorkerFunc func(ctx context.Context) error

type workerSet struct {
	mu    sync.Mutex
	parts map[string][]namedWorker
	run   sync.Mutex
}

type namedWorker struct {
	module string
	fn     WorkerFunc
}

// AddWorker registers fn as part of the system worker name (one of the Worker*
// constants). module names the contributor in logs.
func (s *Site) AddWorker(name, module string, fn WorkerFunc) {
	s.workers.mu.Lock()
	defer s.workers.mu.Unlock()
	if s.workers.parts == nil {
		s.workers.parts = map[string][]namedWorker{}
	}
	s.workers.parts[name] = append(s.workers.parts[name], namedWorker{module, fn})
}

// RunWorkers runs every registered system worker once, in SPEC order. Runs never
// overlap.
func (s *Site) RunWorkers(ctx context.Context) {
	s.workers.run.Lock()
	defer s.workers.run.Unlock()
	s.workers.mu.Lock()
	parts := map[string][]namedWorker{}
	for k, v := range s.workers.parts {
		parts[k] = append([]namedWorker(nil), v...)
	}
	s.workers.mu.Unlock()
	for _, name := range workerOrder {
		for _, w := range parts[name] {
			if err := w.fn(ctx); err != nil && ctx.Err() == nil {
				s.Log.Warn("worker failed", zap.String("worker", name), zap.String("module", w.module), zap.Error(err))
			}
		}
	}
}

func (s *Site) registerCoreWorkers() {
	s.AddWorker(WorkerStaleLeaseReaper, "idempotency", s.reapIdempotencyLeases)
	s.AddWorker(WorkerPIIScrubber, "core", s.scrubPII)
}

// reapIdempotencyLeases deletes idempotency records left in flight by a crash
// (SPEC §5.6.1).
func (s *Site) reapIdempotencyLeases(ctx context.Context) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM idempotency_keys WHERE status_code IS NULL AND lease_expires_at < ?`, store.Now())
	return err
}

// PIIRetention is the scrub delay for completed records (SPEC §2.5, §5.6.3).
func (s *Site) PIIRetention() time.Duration {
	h := s.Cfg.Commerce.PIIRetentionHours
	if h <= 0 || h > 24 {
		h = 24
	}
	return time.Duration(h) * time.Hour
}

// scrubPII implements pii_scrubber (SPEC §5.6.3): PII of records finished more than
// pii_retention_hours ago is replaced with "[REDACTED]", expired idempotency rows
// (which may contain buyer data in cached responses) are deleted, and the WAL is
// truncated so that the old page images leave the disk. secure_delete is on for
// every connection, so freed cells are zeroed.
func (s *Site) scrubPII(ctx context.Context) error {
	now := store.Now()
	cutoff := now - int64(s.PIIRetention()/time.Second)
	retentionDays := s.Cfg.Telemetry.RetentionDays
	if retentionDays <= 0 {
		retentionDays = 30
	}
	if retentionDays < 7 {
		retentionDays = 7
	}
	retentionCutoff := now - int64(retentionDays)*86400
	err := s.DB.Tx(ctx, func(tx *sql.Tx) error {
		stmts := []struct {
			q    string
			args []any
		}{
			{`UPDATE checkout_sessions SET buyer_json = CASE WHEN buyer_json IS NULL THEN NULL ELSE ? END,
				shipping_address_json = CASE WHEN shipping_address_json IS NULL THEN NULL ELSE ? END,
				messages_json = '[]', upstream_cart_token = NULL, spt_token = NULL, pii_redacted = 1, updated_at = ?
				WHERE pii_redacted = 0 AND (
					(internal_state IN ('completed', 'canceled') AND updated_at < ?)
					OR (internal_state = 'escalated' AND payment_intent_id IS NULL AND expires_at < ?)
				)`,
				[]any{jsonString(Redacted), jsonString(Redacted), now, cutoff, cutoff}},
			{`UPDATE webhook_outbox SET status = CASE WHEN status = 'pending' THEN 'dead_letter' ELSE status END,
				payload_json = ?, pii_redacted = 1
				WHERE pii_redacted = 0 AND (
					(status IN ('delivered', 'dead_letter') AND coalesce(delivered_at, created_at) < ?)
					OR (status = 'pending' AND created_at < ?)
				)`,
				[]any{jsonString(Redacted), cutoff, cutoff}},
			{`UPDATE failed_fulfillments SET payload_json = ?, pii_redacted = 1
				WHERE pii_redacted = 0 AND (
					(resolved = 1 AND coalesce(resolved_at, created_at) < ?)
					OR (created_at < ?)
				)`,
				[]any{jsonString(Redacted), cutoff, cutoff}},
			{`DELETE FROM idempotency_keys WHERE expires_at < ?`, []any{now}},
			// Retention pruning for closed, PII-redacted operational tables so SQLite
			// does not grow without bound over long uptimes.
			{`DELETE FROM receipt_payloads WHERE receipt_id IN (
				SELECT id FROM payment_receipts WHERE state IN ('aborted', 'failed_settle') AND updated_at < ?
			)`, []any{retentionCutoff}},
			{`DELETE FROM payment_receipts WHERE state IN ('aborted', 'failed_settle') AND updated_at < ?
				AND id NOT IN (SELECT receipt_id FROM retry_vouchers)
				AND id NOT IN (SELECT receipt_id FROM refund_ledger)
				AND id NOT IN (SELECT receipt_id FROM receipt_payloads)`, []any{retentionCutoff}},
			{`DELETE FROM inbound_webhooks WHERE received_at < ?`, []any{retentionCutoff}},
			{`DELETE FROM webhook_outbox WHERE status IN ('delivered', 'dead_letter') AND pii_redacted = 1
				AND coalesce(delivered_at, created_at) < ?`, []any{retentionCutoff}},
			{`DELETE FROM checkout_sessions WHERE internal_state = 'canceled' AND pii_redacted = 1 AND updated_at < ?
				AND id NOT IN (SELECT checkout_session_id FROM orders WHERE checkout_session_id IS NOT NULL)
				AND id NOT IN (SELECT checkout_session_id FROM failed_fulfillments WHERE resolved = 0)`, []any{retentionCutoff}},
		}
		for _, st := range stmts {
			if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.DB.CheckpointTruncate(ctx)
}

func jsonString(s string) string { return `"` + s + `"` }
