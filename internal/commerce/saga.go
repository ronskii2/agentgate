package commerce

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
)

// Order-First saga (SPEC §5.5 steps 1-5). Every step is recorded in
// checkout_sessions.saga_step under a lease before the external call, so that a
// crash at any point is resumed by saga_reconciler without duplicate orders or
// charges.

// EventFunc enqueues an order event inside the transaction that changes the order.
type EventFunc func(ctx context.Context, tx *sql.Tx, s *Session, o *Order, event string) error

func (c *Core) persist(ctx context.Context, s *Session) error {
	if s.State == StateProcessing {
		s.LeaseExpiresAt = store.Now() + sagaLease
	}
	return saveSession(context.WithoutCancel(ctx), c.DB, s)
}

func (c *Core) step(ctx context.Context, s *Session, step string) error {
	s.SagaStep = step
	return c.persist(ctx, s)
}

// runSaga drives the session from its current saga step. resume is true for the
// reconciler: it never starts a new payment attempt.
func (c *Core) runSaga(ctx context.Context, s *Session, pay *PaymentInput, resume bool) (*Session, *Problem) {
	ob := c.Backend.Orders()
	if !resume {
		s.State = StateProcessing
		s.PaymentProvider = pay.Provider
		s.Messages = nil
		if s.PaymentIntentID == "" { // a new attempt (not a 3DS resumption)
			s.PaymentAttempt++
			s.SPTToken = pay.SPTToken
			s.SagaStep = StepCreateOrder
		}
		if err := c.persist(ctx, s); err != nil {
			return nil, internalError("session store unavailable")
		}
	}
	// Step 1: creating_pending_order.
	if s.SagaStep == StepCreateOrder {
		if s.UpstreamOrderID == "" {
			cctx, cancel := context.WithTimeout(ctx, callTimeout)
			o, err := ob.FindPendingOrder(cctx, s)
			if err == nil && o == nil {
				o, err = ob.CreatePendingOrder(cctx, s)
			}
			cancel()
			if err != nil {
				return c.stall(ctx, s, "create pending order", err)
			}
			s.UpstreamOrderID = o.ID
			s.Meta.OrderNumber = o.Number
			if err := c.persist(ctx, s); err != nil {
				return nil, internalError("session store unavailable")
			}
			// Step 2: verifying_totals (against the frozen session total).
			if err := c.step(ctx, s, StepVerifyTotals); err != nil {
				return nil, internalError("session store unavailable")
			}
			if o.TotalMinor != s.Totals.Total || (o.Currency != "" && !strings.EqualFold(o.Currency, s.Currency)) {
				return c.totalsMismatch(ctx, s, o)
			}
		}
		if err := c.step(ctx, s, StepCharge); err != nil {
			return nil, internalError("session store unavailable")
		}
	}
	if s.SagaStep == StepVerifyTotals {
		// Crashed between the order and the check: re-read the order.
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		o, err := ob.GetOrder(cctx, s.UpstreamOrderID)
		cancel()
		if err != nil {
			return c.stall(ctx, s, "read pending order", err)
		}
		if o == nil || (o.TotalMinor != 0 && o.TotalMinor != s.Totals.Total) {
			return c.totalsMismatch(ctx, s, o)
		}
		if err := c.step(ctx, s, StepCharge); err != nil {
			return nil, internalError("session store unavailable")
		}
	}
	// Step 3: charging_payment.
	if s.SagaStep == StepCharge || s.SagaStep == StepCapture {
		if s.PaymentProvider == "x402" {
			return c.chargeX402(ctx, s, pay, resume)
		}
		return c.chargeStripe(ctx, s, resume)
	}
	if s.SagaStep == StepMarkPaid {
		return c.markPaid(ctx, s)
	}
	if s.SagaStep == StepDone {
		return s, nil
	}
	return c.stall(ctx, s, "unknown saga step "+s.SagaStep, fmt.Errorf("unexpected step"))
}

// stall leaves the session in processing with an expiring lease: saga_reconciler
// resumes it. The client sees complete_in_progress.
func (c *Core) stall(ctx context.Context, s *Session, what string, err error) (*Session, *Problem) {
	c.Log.Warn("commerce: saga step deferred to the reconciler", zap.String("session", s.ID), zap.String("step", s.SagaStep),
		zap.String("action", what), zap.Error(err))
	if s.SagaStep == StepCreateOrder && s.UpstreamOrderID == "" && !strings.Contains(err.Error(), "timeout") {
		var we *wooError
		var se *StripeError
		if errorsAs(err, &we) && we.Status < 500 || errorsAs(err, &se) && se.Status < 500 {
			// A definitive rejection before any money moved: back to ready.
			return c.backToReady(ctx, s, Message{Type: MsgError, Code: "invalid", Content: "The store rejected the order: " + err.Error(), Severity: SevRecoverable})
		}
	}
	_ = c.persist(ctx, s)
	return s, nil
}

func (c *Core) backToReady(ctx context.Context, s *Session, m Message) (*Session, *Problem) {
	s.State = StateIncomplete
	s.SagaStep = StepNone
	s.LeaseExpiresAt = 0
	s.UpstreamOrderID = ""
	s.PaymentIntentID = ""
	s.SPTToken = ""
	if p := c.refresh(ctx, s); p != nil {
		return nil, p
	}
	s.Messages = append(s.Messages, m)
	if err := saveSession(ctx, c.DB, s); err != nil {
		return nil, internalError("session store unavailable")
	}
	return s, nil
}

// totalsMismatch cancels the pending order before any payment (SPEC §5.5 step 2).
func (c *Core) totalsMismatch(ctx context.Context, s *Session, o *UpstreamOrder) (*Session, *Problem) {
	if o != nil {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		if err := c.Backend.Orders().CancelOrder(cctx, s, o.ID); err != nil {
			c.Log.Warn("commerce: cancel mismatched order failed", zap.String("order", o.ID), zap.Error(err))
		}
		cancel()
		c.Log.Warn("commerce: order total differs from the cart total; order cancelled before payment",
			zap.String("session", s.ID), zap.Int64("cart_total", s.Totals.Total), zap.Int64("order_total", o.TotalMinor))
	}
	return c.backToReady(ctx, s, Message{Type: MsgWarning, Code: "price_change",
		Content: "The order total changed while placing the order. Review the updated totals and complete again."})
}

func (c *Core) declined(ctx context.Context, s *Session, reason string) (*Session, *Problem) {
	if s.UpstreamOrderID != "" {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		if err := c.Backend.Orders().CancelOrder(cctx, s, s.UpstreamOrderID); err != nil {
			c.Log.Warn("commerce: cancel order after decline failed", zap.String("order", s.UpstreamOrderID), zap.Error(err))
		}
		cancel()
	}
	s.Meta.DeclineCode = reason
	return c.backToReady(ctx, s, Message{Type: MsgError, Code: "payment_declined",
		Content: "The payment was declined. Use a different payment method.", Severity: SevRecoverable})
}

func (c *Core) chargeStripe(ctx context.Context, s *Session, resume bool) (*Session, *Problem) {
	var pi *PaymentIntent
	var err error
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	switch {
	case s.PaymentIntentID != "":
		pi, err = c.Stripe.GetPaymentIntent(cctx, s.PaymentIntentID)
	case resume && store.Now()-s.CreatedAt > 23*3600:
		// The PaymentIntent id was never persisted and Stripe's idempotency window
		// has passed: replaying could charge twice (SPEC_LOCK_NOTES S2).
		_ = recordFailure(ctx, c.DB, s, "mark_paid_failed", "payment intent outcome unknown after the idempotency window", map[string]string{"key": PIKey(s.ID, s.PaymentAttempt)})
		s.State = StateCanceled
		s.SagaStep = StepCompensating
		s.LeaseExpiresAt = 0
		_ = saveSession(ctx, c.DB, s)
		return s, nil
	default:
		if s.SPTToken == "" {
			return c.declined(ctx, s, "missing_token")
		}
		// Same key and parameters: a replay returns the original PaymentIntent.
		pi, err = c.Stripe.CreatePaymentIntent(cctx, s, s.UpstreamOrderID)
	}
	if err != nil {
		var se *StripeError
		if errorsAs(err, &se) && se.Declined() {
			if se.Obj.PaymentIntent != nil && se.Obj.PaymentIntent.ID != "" {
				s.PaymentIntentID = se.Obj.PaymentIntent.ID
			}
			code := se.Obj.DeclineCode
			if code == "" {
				code = se.Obj.Code
			}
			return c.declined(ctx, s, code)
		}
		return c.stall(ctx, s, "stripe payment intent", err)
	}
	if pi.ID != "" && s.PaymentIntentID != pi.ID {
		s.PaymentIntentID = pi.ID
		if err := c.persist(ctx, s); err != nil {
			return nil, internalError("session store unavailable")
		}
	}
	switch pi.Status {
	case "succeeded":
		s.ChargeID = pi.ChargeID()
		if err := c.step(ctx, s, StepMarkPaid); err != nil {
			return nil, internalError("session store unavailable")
		}
		return c.markPaid(ctx, s)
	case "requires_capture":
		if err := c.step(ctx, s, StepCapture); err != nil {
			return nil, internalError("session store unavailable")
		}
		cp, err := c.Stripe.Capture(cctx, pi.ID)
		if err != nil || cp.Status != "succeeded" {
			var se *StripeError
			if err != nil && !(errorsAs(err, &se) && se.Status < 500) {
				return c.stall(ctx, s, "stripe capture", err)
			}
			// Capture failed: release the hold and cancel the pending order.
			if _, cerr := c.Stripe.Cancel(cctx, pi.ID); cerr != nil {
				_ = recordFailure(ctx, c.DB, s, "cancel_hold_failed", cerr.Error(), map[string]string{"payment_intent": pi.ID})
			}
			return c.declined(ctx, s, "capture_failed")
		}
		s.ChargeID = cp.ChargeID()
		if err := c.step(ctx, s, StepMarkPaid); err != nil {
			return nil, internalError("session store unavailable")
		}
		return c.markPaid(ctx, s)
	case "requires_action":
		// 3DS: hand the buyer to the redirect page; the pending order is kept.
		s.State = StateEscalated
		s.LeaseExpiresAt = 0
		if u := pi.RedirectURL(); u != "" {
			s.ContinueURL = u
		} else {
			s.ContinueURL = c.handoffURL(s)
		}
		s.Messages = []Message{{Type: MsgError, Code: "requires_3ds", Content: "The bank requires the buyer to verify this payment.", Severity: SevBuyerInput}}
		if err := saveSession(ctx, c.DB, s); err != nil {
			return nil, internalError("session store unavailable")
		}
		return s, nil
	case "processing", "requires_confirmation":
		return c.stall(ctx, s, "payment processing", fmt.Errorf("payment intent status %s", pi.Status))
	default: // requires_payment_method, canceled
		reason := pi.Status
		if pi.LastError != nil && pi.LastError.DeclineCode != "" {
			reason = pi.LastError.DeclineCode
		}
		return c.declined(ctx, s, reason)
	}
}

func (c *Core) chargeX402(ctx context.Context, s *Session, pay *PaymentInput, resume bool) (*Session, *Problem) {
	if resume || pay == nil || pay.X402Settle == nil {
		// The x402 payload is not stored: an interrupted settlement cannot be
		// replayed. The facilitator receipt is reconciled by the x402 collectors.
		_ = recordFailure(ctx, c.DB, s, "mark_paid_failed", "x402 settlement interrupted", map[string]string{"order": s.UpstreamOrderID})
		return c.declined(ctx, s, "x402_interrupted")
	}
	ref, p := pay.X402Settle(ctx, s)
	if p != nil {
		if s.UpstreamOrderID != "" {
			_ = c.Backend.Orders().CancelOrder(ctx, s, s.UpstreamOrderID)
		}
		s.State = StateReady
		s.SagaStep = StepNone
		s.LeaseExpiresAt = 0
		s.UpstreamOrderID = ""
		_ = saveSession(ctx, c.DB, s)
		return nil, p
	}
	s.PaymentIntentID = "x402:" + ref
	s.ChargeID = ref
	if err := c.step(ctx, s, StepMarkPaid); err != nil {
		return nil, internalError("session store unavailable")
	}
	return c.markPaid(ctx, s)
}

// markPaid is step 4 plus the local order and the order_create event.
func (c *Core) markPaid(ctx context.Context, s *Session) (*Session, *Problem) {
	ob := c.Backend.Orders()
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err := ob.MarkPaid(cctx, s, s.UpstreamOrderID, s.PaymentIntentID, s.ChargeID)
	if err != nil {
		var we *wooError
		gone := errorsAs(err, &we) && (we.Status == http.StatusNotFound || we.Status == http.StatusGone)
		if !gone && err == errNotFound {
			gone = true
		}
		if !gone {
			if o, gerr := ob.GetOrder(cctx, s.UpstreamOrderID); gerr == nil && o == nil {
				gone = true
			}
		}
		if gone {
			return c.refundDeleted(ctx, s)
		}
		return c.stall(ctx, s, "mark order paid", err)
	}
	return c.finish(ctx, s)
}

// refundDeleted handles an order deleted on the CMS side after the charge (SPEC
// §5.5 step 5): refund in Stripe, or raise a failed_fulfillments incident.
func (c *Core) refundDeleted(ctx context.Context, s *Session) (*Session, *Problem) {
	s.SagaStep = StepCompensating
	_ = c.persist(ctx, s)
	if c.Stripe != nil && strings.HasPrefix(s.PaymentIntentID, "pi_") {
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		err := c.Stripe.Refund(cctx, s.PaymentIntentID, "requested_by_customer")
		cancel()
		if err != nil {
			_ = recordFailure(ctx, c.DB, s, "auto_refund_failed", err.Error(), map[string]string{"order": s.UpstreamOrderID, "payment_intent": s.PaymentIntentID})
			return c.stall(ctx, s, "refund after deleted order", err)
		}
	} else {
		_ = recordFailure(ctx, c.DB, s, "auto_refund_failed", "order deleted after a non-Stripe payment", map[string]string{"order": s.UpstreamOrderID, "payment": s.PaymentIntentID})
	}
	s.State = StateCanceled
	s.LeaseExpiresAt = 0
	s.Messages = []Message{{Type: MsgError, Code: "payment_declined", Content: "The order could not be placed; the payment was refunded.", Severity: SevUnrecoverable}}
	err := c.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := releaseReservations(ctx, tx, s.ID, "released"); err != nil {
			return err
		}
		return saveSession(ctx, tx, s)
	})
	if err != nil {
		return nil, internalError("session store unavailable")
	}
	return s, nil
}

func (c *Core) finish(ctx context.Context, s *Session) (*Session, *Problem) {
	now := store.Now()
	o := &Order{OrderID: newID("ord_"), SessionID: s.ID, UpstreamOrderID: s.UpstreamOrderID, Protocol: s.Protocol,
		Status: OrderProcessing, Totals: s.Totals}
	s.State = StateCompleted
	s.SagaStep = StepDone
	s.CompletedAt = now
	s.LeaseExpiresAt = 0
	s.SPTToken = ""
	s.Messages = nil
	s.Meta.OrderPermalink = c.base() + "/_agentgate/orders/" + o.OrderID
	err := c.DB.Tx(ctx, func(tx *sql.Tx) error {
		if existing, err := loadOrder(ctx, tx, "checkout_session_id", s.ID); err != nil {
			return err
		} else if existing != nil {
			o = existing
			s.Meta.OrderPermalink = c.base() + "/_agentgate/orders/" + o.OrderID
		} else if err := saveOrder(ctx, tx, o); err != nil {
			return err
		}
		if err := releaseReservations(ctx, tx, s.ID, "committed"); err != nil {
			return err
		}
		// Committed digital stock leaves the catalog count.
		if c.Backend.LocalStock() {
			for _, l := range s.Lines {
				if _, err := tx.ExecContext(ctx, `UPDATE offers SET stock_qty = max(stock_qty - ?, 0) WHERE offer_id = ? AND stock_qty IS NOT NULL`, l.Quantity, l.OfferID); err != nil {
					return err
				}
			}
		}
		if err := saveSession(ctx, tx, s); err != nil {
			return err
		}
		if c.Events != nil {
			return c.Events(ctx, tx, s, o, "order.created")
		}
		return nil
	})
	if err != nil {
		c.Log.Error("commerce: order paid but finalization failed; the reconciler will retry", zap.String("session", s.ID), zap.Error(err))
		return s, nil
	}
	s.Order = o
	c.Log.Info("commerce: order placed", zap.String("session", s.ID), zap.String("order", o.OrderID),
		zap.String("upstream_order", s.UpstreamOrderID), zap.String("protocol", s.Protocol))
	return s, nil
}

// Reconcile implements saga_reconciler (SPEC §5.5 step 5): processing sessions with
// an expired lease are resumed; escalated sessions with a PaymentIntent are checked
// for a completed 3DS.
func (c *Core) Reconcile(ctx context.Context) error {
	now := store.Now()
	rows, err := c.DB.QueryContext(ctx, `SELECT id FROM checkout_sessions WHERE
		(internal_state = 'processing' AND coalesce(lease_expires_at, 0) < ?)
		OR (internal_state = 'escalated' AND payment_intent_id IS NOT NULL)`, now)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Claim the session by extending its lease (single writer).
		res, err := c.DB.ExecContext(ctx, `UPDATE checkout_sessions SET lease_expires_at = ? WHERE id = ?
			AND ((internal_state = 'processing' AND coalesce(lease_expires_at, 0) < ?) OR internal_state = 'escalated')`, now+sagaLease, id, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		s, err := loadSession(ctx, c.DB, id)
		if err != nil || s == nil {
			continue
		}
		if s.State == StateEscalated {
			c.checkEscalated(ctx, s)
			continue
		}
		if s.Backend() == "" && c.Backend.Orders() == nil {
			continue
		}
		c.Log.Info("commerce: resuming saga", zap.String("session", s.ID), zap.String("step", s.SagaStep))
		_, _ = c.runSaga(ctx, s, nil, true)
	}
	return nil
}

// Backend is reserved for multi-driver sites (single driver per site in v1.0).
func (s *Session) Backend() string { return "" }

func (c *Core) checkEscalated(ctx context.Context, s *Session) {
	defer func() {
		if s.State == StateEscalated {
			_, _ = c.DB.ExecContext(ctx, `UPDATE checkout_sessions SET lease_expires_at = NULL WHERE id = ?`, s.ID)
		}
	}()
	if c.Stripe == nil || !strings.HasPrefix(s.PaymentIntentID, "pi_") {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	pi, err := c.Stripe.GetPaymentIntent(cctx, s.PaymentIntentID)
	cancel()
	if err != nil {
		return
	}
	switch pi.Status {
	case "succeeded", "requires_capture":
		s.State = StateProcessing
		s.SagaStep = StepCharge
		_, _ = c.runSaga(ctx, s, nil, true)
	case "canceled", "requires_payment_method":
		_, _ = c.declined(ctx, s, pi.Status)
	default:
		if s.ExpiresAt < store.Now()-3600 {
			if _, err := c.Stripe.Cancel(ctx, s.PaymentIntentID); err == nil {
				_, _ = c.declined(ctx, s, "authentication_abandoned")
			}
		}
	}
}

// OrderByID returns an order and its session (public order status page).
func (c *Core) OrderByID(ctx context.Context, id string) (*Order, *Session) {
	o, err := loadOrder(ctx, c.DB, "order_id", id)
	if err != nil || o == nil {
		return nil, nil
	}
	s, _ := loadSession(ctx, c.DB, o.SessionID)
	return o, s
}

// itoa is strconv.FormatInt for int64.
func itoa(v int64) string { return strconv.FormatInt(v, 10) }
