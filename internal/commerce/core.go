package commerce

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/store"
)

// Core owns checkout sessions of one site.
type Core struct {
	SiteID  string
	Cfg     *config.Commerce
	DB      *store.DB
	Log     *zap.Logger
	Backend Backend
	Stripe  *Stripe // nil when commerce.stripe is disabled
	// BaseURL is the default public https origin of the site (permalinks, profiles).
	BaseURL string
	// X402Digital reports whether digital goods may be paid with x402 (MCP).
	X402Digital bool
	// Signer is the UCP business signing key; UCPAuth verifies UCP platforms.
	Signer  *Signer
	UCPAuth *UCPAuth
	// MCPEnabled reports whether the ACP MCP binding is served (discovery transports).
	MCPEnabled bool
	// Events enqueues order events (outbox) inside the order transaction.
	Events EventFunc

	domains       []string
	webhookClient *http.Client

	feedMu    sync.Mutex
	feedCache *cachedFeed

	quoteMu sync.Mutex // serializes WooCommerce cart quotes per site
}

// Actor is an authenticated caller.
type Actor struct {
	Protocol string
	// ID identifies the caller (platform key, verified profile URL); hashed for quotas.
	ID string
	// WebhookTarget receives order events of sessions created by this actor.
	WebhookTarget string
	// UCP negotiation results.
	UCPVersion string
	UCPAgent   string
	UCPCaps    []string
}

// Hash returns actor_key_hash.
func (a Actor) Hash() string {
	sum := sha256.Sum256([]byte(a.Protocol + "\x00" + a.ID))
	return hex.EncodeToString(sum[:16])
}

// LineInput is a requested line item.
type LineInput struct {
	OfferID  string
	Quantity int64
}

// SessionInput carries create/update fields. Nil pointers and slices mean "not
// modified"; Clear* flags mean an explicit null.
type SessionInput struct {
	Lines         []LineInput
	LinesSet      bool
	Buyer         *Buyer
	ClearBuyer    bool
	Shipping      *Address
	ClearShipping bool
	Selected      []string
	SelectedSet   bool
	Currency      string
	Locale        string
}

// PaymentInput is the payment of a complete request.
type PaymentInput struct {
	// Provider: "stripe_spt", "x402" or "" (no payment data: browser hand-off).
	Provider string
	SPTToken string
	Buyer    *Buyer
	// X402Settle settles an x402 payment for the session total after the pending
	// order passed the total check. It returns the transaction reference and receipt id.
	X402Settle func(ctx context.Context, s *Session) (string, int64, *Problem)
}

const (
	maxLines    = 100
	maxQuantity = 10000
	callTimeout = 30 * time.Second
	sagaLease   = 120
)

func (c *Core) idleTTL() int64 {
	d := c.Cfg.SessionIdleTTL.D()
	if d <= 0 {
		d = 15 * time.Minute
	}
	return int64(d / time.Second)
}

// Create opens a session (SPEC §5.5).
func (c *Core) Create(ctx context.Context, a Actor, in SessionInput) (*Session, *Problem) {
	now := store.Now()
	n, err := countOpenSessions(ctx, c.DB, a.Hash(), now)
	if err != nil {
		return nil, internalError("session store unavailable")
	}
	if n >= c.Cfg.MaxOpenSessionsPerActor {
		return nil, &Problem{Status: 429, Type: "invalid_request", Code: "rate_limited", RetryAfter: 60,
			Message: fmt.Sprintf("too many open checkout sessions (max %d per platform account); complete or cancel one first", c.Cfg.MaxOpenSessionsPerActor)}
	}
	if !in.LinesSet || len(in.Lines) == 0 {
		return nil, badRequest("missing", "line_items must contain at least one item", "$.line_items")
	}
	s := &Session{ID: newID("cs_"), Protocol: a.Protocol, ActorHash: a.Hash(), State: StateIncomplete, SagaStep: StepNone,
		CreatedAt: now, ExpiresAt: now + c.idleTTL(), WebhookTarget: a.WebhookTarget,
		Meta: Meta{UCPVersion: a.UCPVersion, UCPAgent: a.UCPAgent, UCPCaps: a.UCPCaps, Locale: in.Locale}}
	if p := c.apply(ctx, s, in); p != nil {
		return nil, p
	}
	if in.Currency != "" && c.Cfg.Currency != "" && !strings.EqualFold(in.Currency, c.Cfg.Currency) {
		return nil, badRequest("invalid", fmt.Sprintf("currency %s is not supported; this store sells in %s", strings.ToUpper(in.Currency), strings.ToUpper(c.Cfg.Currency)), "$.currency")
	}
	if p := c.refresh(ctx, s); p != nil {
		return nil, p
	}
	if in.Currency != "" && s.Currency != "" && !strings.EqualFold(in.Currency, s.Currency) {
		// Roll back the session created by refresh() before rejecting the unsupported currency.
		_ = c.DB.Tx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_ = releaseReservations(ctx, tx, s.ID, "released")
			_, err := tx.ExecContext(ctx, `DELETE FROM checkout_sessions WHERE id = ?`, s.ID)
			return err
		})
		return nil, badRequest("invalid", fmt.Sprintf("currency %s is not supported; this store sells in %s", strings.ToUpper(in.Currency), s.Currency), "$.currency")
	}
	return s, nil
}

// apply validates and copies input fields into the session.
func (c *Core) apply(ctx context.Context, s *Session, in SessionInput) *Problem {
	if in.LinesSet {
		if len(in.Lines) == 0 || len(in.Lines) > maxLines {
			return badRequest("invalid", fmt.Sprintf("line_items must contain 1-%d items", maxLines), "$.line_items")
		}
		var lines []Line
		idx := map[string]int{}
		dynamicCatalog := c.Cfg.Driver == "webhook" && c.Cfg.Webhook.CatalogURL == ""
		for i, li := range in.Lines {
			if li.Quantity < 1 || li.Quantity > maxQuantity {
				return badRequest("invalid", "quantity must be between 1 and 10000", fmt.Sprintf("$.line_items[%d].quantity", i))
			}
			o, err := loadOffer(ctx, c.DB, li.OfferID)
			if err != nil {
				return internalError("catalog unavailable")
			}
			if o == nil && !dynamicCatalog {
				return &Problem{Status: 400, Type: "invalid_request", Code: "invalid_item_id",
					Message: fmt.Sprintf("unknown item id %q", li.OfferID), Param: fmt.Sprintf("$.line_items[%d].id", i)}
			}
			if j, ok := idx[li.OfferID]; ok {
				if lines[j].Quantity+li.Quantity > maxQuantity {
					return badRequest("invalid", "total quantity per item must not exceed 10000", fmt.Sprintf("$.line_items[%d].quantity", i))
				}
				lines[j].Quantity += li.Quantity
				continue
			}
			idx[li.OfferID] = len(lines)
			if o == nil {
				lines = append(lines, Line{ID: "li_" + li.OfferID, OfferID: li.OfferID, Title: li.OfferID, Quantity: li.Quantity, Kind: KindPhysical})
			} else {
				lines = append(lines, Line{ID: "li_" + o.OfferID, OfferID: o.OfferID, Title: o.Title, Quantity: li.Quantity, Kind: o.FulfillmentKind})
			}
		}
		s.Lines = lines
	}
	if in.ClearBuyer {
		s.Buyer = nil
	} else if in.Buyer != nil {
		s.Buyer = in.Buyer
	}
	if in.ClearShipping {
		s.Shipping = nil
	} else if in.Shipping != nil {
		a := *in.Shipping
		a.Country = strings.ToUpper(strings.TrimSpace(a.Country))
		s.Shipping = &a
	}
	if in.SelectedSet {
		s.Selected = in.Selected
	}
	return nil
}

// refresh re-prices the session, renews its idle expiry, reserves local stock,
// evaluates readiness and saves it.
func (c *Core) refresh(ctx context.Context, s *Session) *Problem {
	if p := c.quote(ctx, s); p != nil {
		return p
	}
	// Auto-select the only shipping option (or keep a still-valid selection).
	if s.NeedsShipping() && s.SelectedOption() == nil {
		var ship []Option
		for _, o := range s.Options {
			if o.Type == "shipping" {
				ship = append(ship, o)
			}
		}
		if len(ship) == 1 {
			s.Selected = []string{ship[0].ID}
			if p := c.quote(ctx, s); p != nil {
				return p
			}
		}
	}
	s.ExpiresAt = store.Now() + c.idleTTL()
	c.evaluate(c.DB, s)
	err := c.DB.Tx(ctx, func(tx *sql.Tx) error {
		if !c.Backend.LocalStock() {
			return saveSession(ctx, tx, s)
		}
		// Reservations reference the session row: save, reserve, save the outcome.
		if err := saveSession(ctx, tx, s); err != nil {
			return err
		}
		if err := reserve(ctx, tx, s); err != nil {
			return err
		}
		c.evaluate(tx, s)
		return saveSession(ctx, tx, s)
	})
	if err != nil {
		if errors.Is(err, errSessionConflict) {
			return &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout session was modified concurrently; retry", RetryAfter: 2}
		}
		c.Log.Warn("commerce: save session failed", zap.Error(err))
		return internalError("session store unavailable")
	}
	return nil
}

func (c *Core) quote(ctx context.Context, s *Session) *Problem {
	c.quoteMu.Lock()
	defer c.quoteMu.Unlock()
	qctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := c.Backend.Quote(qctx, s); err != nil {
		c.Log.Warn("commerce: quote failed", zap.String("driver", c.Backend.Name()), zap.Error(err))
		return unavailable("the store could not price this cart right now", 30)
	}
	return nil
}

// reserve replaces the active reservations of a session (digital driver, SPEC
// §4.5). Availability is re-checked inside the write transaction.
func reserve(ctx context.Context, tx *sql.Tx, s *Session) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM stock_reservations WHERE checkout_session_id = ? AND status = 'active'`, s.ID); err != nil {
		return err
	}
	now := store.Now()
	for i := range s.Lines {
		l := &s.Lines[i]
		if !l.Available {
			continue
		}
		o, err := loadOffer(ctx, tx, l.OfferID)
		if err != nil || o == nil {
			l.Available = false
			continue
		}
		if a := available(ctx, tx, o, s.ID); a != nil && *a < l.Quantity {
			l.Available = false
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "out_of_stock", Content: l.Title + " is out of stock.",
				Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
			continue
		}
		if o.StockQty == nil {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO stock_reservations (reservation_id, checkout_session_id, offer_id, qty, status, expires_at, created_at)
			VALUES (?,?,?,?, 'active', ?, ?)`, newID("rsv_"), s.ID, l.OfferID, l.Quantity, s.ExpiresAt, now); err != nil {
			return err
		}
	}
	return nil
}

func releaseReservations(ctx context.Context, q execer, sessionID, to string) error {
	_, err := q.ExecContext(ctx, `UPDATE stock_reservations SET status = ? WHERE checkout_session_id = ? AND status = 'active'`, to, sessionID)
	return err
}

// evaluate sets the state from the session contents: ready when every line can be
// bought and the data needed to place the order is present.
func (c *Core) evaluate(q execer, s *Session) {
	if s.State != StateIncomplete && s.State != StateReady && s.State != StateEscalated {
		return
	}
	// Keep backend messages, drop our own validation messages from earlier rounds.
	var msgs []Message
	for _, m := range s.Messages {
		if m.Code != "missing" && m.Code != "region_restricted" {
			msgs = append(msgs, m)
		}
	}
	s.Messages = msgs
	stateful := !c.Backend.Stateless()
	if stateful && s.NeedsShipping() {
		if s.Shipping == nil {
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "missing", Content: "A shipping address is required.",
				Param: "$.fulfillment_details.address", Severity: SevBuyerInput})
		} else if len(c.Cfg.Merchant.ShippingCountries) > 0 && !slices.Contains(c.Cfg.Merchant.ShippingCountries, s.Shipping.Country) {
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "region_restricted",
				Content: fmt.Sprintf("This store does not ship to %s.", s.Shipping.Country), Param: "$.fulfillment_details.address.country", Severity: SevBuyerInput})
		} else if s.SelectedOption() == nil {
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "missing", Content: "Select a shipping option.",
				Param: "$.selected_fulfillment_options", Severity: SevRecoverable})
		}
	}
	if stateful && (s.Buyer == nil || s.Buyer.Email == "") {
		s.Messages = append(s.Messages, Message{Type: MsgError, Code: "missing", Content: "The buyer's email address is required.",
			Param: "$.buyer.email", Severity: SevBuyerInput})
	}
	ok := len(s.Lines) > 0
	for _, l := range s.Lines {
		ok = ok && l.Available
	}
	if len(s.Errors()) > 0 || !ok {
		s.State = StateIncomplete
	} else if s.State != StateEscalated {
		s.State = StateReady
	}
	if s.ContinueURL == "" || s.State != StateEscalated {
		s.ContinueURL = c.handoffURL(q, s)
	}
}

// handoffURL is the page where a buyer can continue in a browser.
func (c *Core) handoffURL(q execer, s *Session) string {
	for _, l := range s.Lines {
		if o, _ := loadOffer(context.Background(), q, l.OfferID); o != nil {
			if o.CheckoutURL != "" {
				return o.CheckoutURL
			}
			if o.SourceURL != "" {
				return o.SourceURL
			}
		}
	}
	return c.base() + "/"
}

// load returns a session owned by the actor, expiring it lazily.
func (c *Core) load(ctx context.Context, a Actor, id string) (*Session, *Problem) {
	s, err := loadSession(ctx, c.DB, id)
	if err != nil {
		return nil, internalError("session store unavailable")
	}
	// MCP callers have no stable credential (SPEC_LOCK_NOTES A9): the random session
	// id is the capability, limited to sessions created over MCP.
	if s == nil || (s.ActorHash != a.Hash() && !(a.Protocol == ProtoMCP && s.Protocol == ProtoMCP)) {
		return nil, notFound()
	}
	if s.ExpiresAt < store.Now() && (s.State == StateIncomplete || s.State == StateReady || (s.State == StateEscalated && s.PaymentIntentID == "")) {
		c.expire(ctx, s)
	}
	if s.State == StateCompleted {
		s.Order, _ = loadOrder(ctx, c.DB, "checkout_session_id", s.ID)
	}
	return s, nil
}

func (c *Core) expire(ctx context.Context, s *Session) {
	s.State = StateCanceled
	if s.Meta.Extra == nil {
		s.Meta.Extra = map[string]string{}
	}
	s.Meta.Extra["expired"] = "1"
	_ = c.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := releaseReservations(ctx, tx, s.ID, "released"); err != nil {
			return err
		}
		return saveSession(ctx, tx, s)
	})
}

// Get returns a session.
func (c *Core) Get(ctx context.Context, a Actor, id string) (*Session, *Problem) {
	return c.load(ctx, a, id)
}

// Update modifies an open session.
func (c *Core) Update(ctx context.Context, a Actor, id string, in SessionInput) (*Session, *Problem) {
	s, p := c.load(ctx, a, id)
	if p != nil {
		return nil, p
	}
	switch s.State {
	case StateCompleted, StateCanceled:
		return nil, &Problem{Status: 400, Type: "invalid_request", Code: "invalid_state", Message: "the checkout session is " + s.State + " and cannot be modified"}
	case StateProcessing:
		return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout is being completed", RetryAfter: 5}
	case StateEscalated:
		// Never allow cart mutation while a PaymentIntent or pending order exists (e.g. 3DS),
		// otherwise a buyer could authorize $1, swap the cart to $10,000, and complete.
		if s.PaymentIntentID != "" || s.UpstreamOrderID != "" {
			return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout session has a pending payment; complete or cancel it before modifying", RetryAfter: 5}
		}
	}
	if p := c.apply(ctx, s, in); p != nil {
		return nil, p
	}
	if s.State == StateEscalated {
		s.State = StateIncomplete
	}
	if p := c.refresh(ctx, s); p != nil {
		return nil, p
	}
	return s, nil
}

// Cancel cancels a session. Completed or canceled sessions return a 405 problem.
func (c *Core) Cancel(ctx context.Context, a Actor, id string) (*Session, *Problem) {
	s, p := c.load(ctx, a, id)
	if p != nil {
		return nil, p
	}
	switch s.State {
	case StateCompleted, StateCanceled:
		return nil, &Problem{Status: 405, Type: "invalid_request", Code: "not_cancelable", Message: "the checkout session is already " + s.State}
	case StateProcessing:
		return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout is being completed", RetryAfter: 5}
	case StateEscalated:
		if s.LeaseExpiresAt > store.Now() {
			return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout is being reconciled", RetryAfter: 5}
		}
	}
	if s.State == StateEscalated && s.UpstreamOrderID != "" && c.Backend.Orders() != nil {
		// Claim the session atomically in SQLite BEFORE calling Stripe or the
		// upstream store so neither a concurrent Complete nor Reconcile can fulfill
		// an order whose payment is being canceled or refunded.
		s.State = StateProcessing
		s.SagaStep = StepCompensating
		s.LeaseExpiresAt = store.Now() + sagaLease
		if err := saveSession(ctx, c.DB, s); err != nil {
			if errors.Is(err, errSessionConflict) {
				return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout session was modified concurrently; retry", RetryAfter: 2}
			}
			return nil, internalError("session store unavailable")
		}
		// Abandoned 3DS: release the hold, or refund if the buyer already completed 3DS.
		if s.PaymentIntentID != "" && c.Stripe != nil {
			cctx, cancel := context.WithTimeout(ctx, callTimeout)
			_, err := c.Stripe.Cancel(cctx, s.PaymentIntentID)
			cancel()
			if err != nil {
				gctx, gcancel := context.WithTimeout(ctx, callTimeout)
				pi, gerr := c.Stripe.GetPaymentIntent(gctx, s.PaymentIntentID)
				gcancel()
				if gerr == nil && pi != nil && pi.Status == "succeeded" {
					if !pi.IsRefunded() {
						rctx, rcancel := context.WithTimeout(ctx, callTimeout)
						rerr := c.Stripe.Refund(rctx, s.PaymentIntentID, "requested_by_customer")
						rcancel()
						if rerr != nil {
							c.Log.Error("commerce: refund succeeded 3DS payment intent on cancel failed", zap.String("session", s.ID), zap.Error(rerr))
							_ = recordFailure(ctx, c.DB, s, "auto_refund_failed", rerr.Error(), map[string]string{"payment_intent": s.PaymentIntentID, "order": s.UpstreamOrderID})
							s.LeaseExpiresAt = store.Now() + 10
							_ = saveSession(ctx, c.DB, s)
							return nil, unavailable("payment was captured; refund could not be confirmed yet, retry shortly", 10)
						}
					}
				} else if gerr != nil || pi == nil || pi.Status != "canceled" {
					c.Log.Warn("commerce: cancel payment intent failed", zap.String("session", s.ID), zap.Error(err))
					_ = recordFailure(ctx, c.DB, s, "cancel_hold_failed", err.Error(), map[string]string{"payment_intent": s.PaymentIntentID})
					s.LeaseExpiresAt = store.Now() + 10
					_ = saveSession(ctx, c.DB, s)
					return nil, unavailable("could not cancel pending payment; retry shortly", 10)
				}
			}
		}
		cctx, cancel := context.WithTimeout(ctx, callTimeout)
		_ = c.Backend.Orders().CancelOrder(cctx, s, s.UpstreamOrderID)
		cancel()
	}
	s.State = StateCanceled
	s.SagaStep = StepNone
	s.LeaseExpiresAt = 0
	err := c.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := releaseReservations(ctx, tx, s.ID, "released"); err != nil {
			return err
		}
		return saveSession(ctx, tx, s)
	})
	if err != nil {
		if errors.Is(err, errSessionConflict) {
			return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout session was modified concurrently; retry", RetryAfter: 2}
		}
		return nil, internalError("session store unavailable")
	}
	return s, nil
}

// Complete places the order (SPEC §5.5 Order-First saga).
func (c *Core) Complete(ctx context.Context, a Actor, id string, pay PaymentInput) (*Session, *Problem) {
	s, p := c.load(ctx, a, id)
	if p != nil {
		return nil, p
	}
	switch s.State {
	case StateCompleted:
		return s, nil
	case StateCanceled:
		return nil, &Problem{Status: 400, Type: "invalid_request", Code: "invalid_state", Message: "the checkout session is canceled"}
	case StateProcessing:
		return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout is being completed", RetryAfter: 5}
	case StateEscalated:
		if s.LeaseExpiresAt > store.Now() {
			return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout is being reconciled", RetryAfter: 5}
		}
	}
	if pay.Buyer != nil {
		s.Buyer = mergeBuyer(s.Buyer, pay.Buyer)
	}
	resumeEscalated := s.State == StateEscalated && s.PaymentIntentID != ""
	if resumeEscalated {
		return c.runSaga(ctx, s, &pay, false)
	}
	s.State = StateIncomplete
	if p := c.refresh(ctx, s); p != nil {
		return nil, p
	}
	if s.State != StateReady {
		return s, nil
	}
	if c.Backend.Stateless() || pay.Provider == "" || (pay.Provider == "stripe_spt" && c.Stripe == nil) {
		return c.handoff(ctx, s, pay)
	}
	if pay.Provider == "x402" && !c.X402Allowed(s) {
		msg := "x402 payment is only accepted for USD digital goods on this store"
		if s.NeedsShipping() && !c.Cfg.AllowX402ForPhysical {
			msg = "x402 payment is only accepted for digital goods on this store (commerce.allow_x402_for_physical is off)"
		} else if !strings.EqualFold(s.Currency, "USD") {
			msg = fmt.Sprintf("x402 payment only supports USD orders (this order is in %s)", s.Currency)
		}
		return nil, &Problem{Status: 400, Type: "invalid_request", Code: "unsupported", Message: msg}
	}
	return c.runSaga(ctx, s, &pay, false)
}

// handoff escalates to the merchant's own checkout in a browser (continue_url).
func (c *Core) handoff(ctx context.Context, s *Session, pay PaymentInput) (*Session, *Problem) {
	s.State = StateEscalated
	s.ContinueURL = c.handoffURL(c.DB, s)
	msg := "Complete the purchase on the merchant's website."
	if pay.Provider == "stripe_spt" && c.Stripe == nil {
		msg = "This store does not accept delegated card payments; complete the purchase on the merchant's website."
	}
	s.Messages = append(s.Messages, Message{Type: MsgError, Code: "requires_buyer_input", Content: msg, Severity: SevBuyerInput})
	if err := saveSession(ctx, c.DB, s); err != nil {
		if errors.Is(err, errSessionConflict) {
			return nil, &Problem{Status: 409, Type: "invalid_request", Code: "conflict", Message: "the checkout session was modified concurrently; retry", RetryAfter: 2}
		}
		return nil, internalError("session store unavailable")
	}
	return s, nil
}

func mergeBuyer(old, b *Buyer) *Buyer {
	if old == nil {
		return b
	}
	out := *old
	if b.Email != "" {
		out.Email = b.Email
	}
	if b.FirstName != "" {
		out.FirstName = b.FirstName
	}
	if b.LastName != "" {
		out.LastName = b.LastName
	}
	if b.Phone != "" {
		out.Phone = b.Phone
	}
	return &out
}

// ExpireSessions implements the session part of session_and_voucher_gc (SPEC
// §5.6.2): abandoned sessions (including browser hand-off escalations without a
// PaymentIntent) are canceled and their reservations released.
func (c *Core) ExpireSessions(ctx context.Context) error {
	now := store.Now()
	rows, err := c.DB.QueryContext(ctx, `SELECT id FROM checkout_sessions WHERE
		(internal_state IN ('incomplete', 'ready') AND expires_at < ?)
		OR (internal_state = 'escalated' AND payment_intent_id IS NULL AND expires_at < ?)`, now, now)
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
		if s, err := loadSession(ctx, c.DB, id); err == nil && s != nil {
			c.expire(ctx, s)
		}
	}
	// Escalated sessions keep their pending order until the 3DS window closes
	// (Stripe cancels abandoned authorizations; SPEC_LOCK_NOTES U7).
	// Never release active reservations for sessions currently in processing or escalated.
	_, err = c.DB.ExecContext(ctx, `UPDATE stock_reservations SET status = 'released'
		WHERE status = 'active' AND expires_at < ?
		AND checkout_session_id NOT IN (
			SELECT id FROM checkout_sessions WHERE internal_state IN ('processing', 'escalated')
		)`, now)
	return err
}
