package pay402

import (
	"context"
	"database/sql"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
)

// RunCollectors runs the x402 parts of the SPEC §5.6 workers once (the site's
// worker scheduler runs them through gateway.Site.AddWorker).
func (e *Engine) RunCollectors(ctx context.Context) {
	_ = e.ReapLeases(ctx)
	e.ReconcilePending(ctx)
	_, _ = e.ExpireVouchers(ctx)
}

// ReapLeases aborts receipts whose verification lease expired (a crash between
// /verify and /settle: nothing was settled), and marks expired settling receipts as
// settlement_pending so that they are reconciled.
func (e *Engine) ReapLeases(ctx context.Context) error {
	now := store.Now()
	if _, err := e.DB.ExecContext(ctx, `UPDATE payment_receipts SET state=?, error_detail='lease expired', updated_at=?
		WHERE state IN (?, ?) AND lease_expires_at < ?`, StateAborted, now, StateVerifying, StateVerifiedInflight, now); err != nil {
		return err
	}
	if _, err := e.DB.ExecContext(ctx, `DELETE FROM receipt_payloads WHERE receipt_id IN (SELECT id FROM payment_receipts WHERE state = ?)`, StateAborted); err != nil {
		return err
	}
	if _, err := e.DB.ExecContext(ctx, `UPDATE payment_receipts SET state=?, error_detail='settle lease expired', updated_at=?
		WHERE state = ? AND lease_expires_at < ?`, StateSettlementPending, now, StateSettling, now); err != nil {
		return err
	}
	// Release retry vouchers whose in-flight redemption lease expired after a crash.
	_, err := e.DB.ExecContext(ctx, `UPDATE retry_vouchers SET status='active', lease_expires_at=0
		WHERE status='redeeming' AND lease_expires_at <= ?`, now)
	return err
}

type pendingReceipt struct {
	id       int64
	payer    string
	route    string
	payload  string
	reqs     string
	bodyHash string
	attempts int
}

// ReconcilePending repeats /settle with the stored payload for receipts whose
// settlement outcome is unknown. A confirmed settlement gets a retry voucher, so the
// payer can redeem the response that was withheld (or have it refunded when the
// voucher expires). After maxReconciles unresolved attempts, the receipt is moved
// to refund_ledger so it is never stranded forever.
func (e *Engine) ReconcilePending(ctx context.Context) {
	rows, err := e.DB.QueryContext(ctx, `SELECT r.id, r.payer_address, r.route_target, p.payload_json, p.requirements_json, p.req_body_hash, p.settle_attempts
		FROM payment_receipts r JOIN receipt_payloads p ON p.receipt_id = r.id
		WHERE r.state = ? ORDER BY r.id LIMIT 100`, StateSettlementPending)
	if err != nil {
		return
	}
	var list []pendingReceipt
	for rows.Next() {
		var pr pendingReceipt
		if rows.Scan(&pr.id, &pr.payer, &pr.route, &pr.payload, &pr.reqs, &pr.bodyHash, &pr.attempts) == nil {
			list = append(list, pr)
		}
	}
	rows.Close()
	for _, pr := range list {
		if ctx.Err() != nil {
			return
		}
		if pr.attempts >= maxReconciles {
			if _, err := e.MoveReceiptToRefund(ctx, pr.id, "settlement_unconfirmed"); err != nil {
				e.Log.Error("x402: failed to move exhausted pending settlement to refund ledger", zap.Int64("receipt", pr.id), zap.Error(err))
			} else {
				e.Log.Warn("x402: pending settlement exceeded max reconciles; moved to refund ledger", zap.Int64("receipt", pr.id))
			}
			continue
		}
		_, _ = e.DB.ExecContext(ctx, `UPDATE receipt_payloads SET settle_attempts = settle_attempts + 1 WHERE receipt_id=?`, pr.id)
		sr, err := e.settle(ctx, []byte(pr.payload), []byte(pr.reqs))
		c := &Charge{ReceiptID: pr.id}
		switch {
		case err != nil || isPending(sr):
			if pr.attempts+1 >= maxReconciles {
				if _, rerr := e.MoveReceiptToRefund(ctx, pr.id, "settlement_unconfirmed"); rerr != nil {
					e.Log.Error("x402: failed to move exhausted pending settlement to refund ledger", zap.Int64("receipt", pr.id), zap.Error(rerr))
				} else {
					e.Log.Warn("x402: pending settlement exceeded max reconciles; moved to refund ledger", zap.Int64("receipt", pr.id))
				}
			}
			continue
		case sr.Success:
			e.finish(c, StateSettled, sr.Transaction, "reconciled")
			if _, err := e.IssueVoucher(ctx, pr.id, pr.payer, pr.route, pr.bodyHash); err != nil {
				e.Log.Error("x402: voucher for reconciled payment failed", zap.Int64("receipt", pr.id), zap.Error(err))
			}
			e.Log.Info("x402: pending settlement confirmed; retry voucher active", zap.Int64("receipt", pr.id))
		default:
			e.finish(c, StateFailedSettle, sr.Transaction, "settle: "+sr.ErrorReason)
			_, _ = e.DB.ExecContext(ctx, `DELETE FROM retry_vouchers WHERE receipt_id=? AND status='active'`, pr.id)
		}
	}
}

// ExpireVouchers moves expired active vouchers of settled payments into the refund
// ledger (reason upstream_5xx_voucher_expired). Vouchers of payments that never
// settled are dropped.
func (e *Engine) ExpireVouchers(ctx context.Context) (int, error) {
	now := store.Now()
	n := 0
	err := e.DB.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT v.voucher_id, r.state FROM retry_vouchers v JOIN payment_receipts r ON r.id = v.receipt_id
			WHERE v.status = 'active' AND v.expires_at <= ?`, now)
		if err != nil {
			return err
		}
		type item struct{ id, state string }
		var items []item
		for rows.Next() {
			var it item
			if rows.Scan(&it.id, &it.state) == nil {
				items = append(items, it)
			}
		}
		rows.Close()
		for _, it := range items {
			switch it.state {
			case StateSettled:
				if _, ok, err := moveToRefund(ctx, tx, it.id, "upstream_5xx_voucher_expired"); err != nil {
					return err
				} else if ok {
					n++
				}
			case StateSettlementPending, StateSettling:
				// Outcome still unknown; decide after reconciliation.
			default:
				if _, err := tx.ExecContext(ctx, `DELETE FROM retry_vouchers WHERE voucher_id=?`, it.id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return n, err
}
