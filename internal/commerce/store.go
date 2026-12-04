package commerce

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/ronskii2/agentgate/internal/store"
)

// execer is satisfied by *sql.Tx and *store.DB.
type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// errSessionConflict is returned when a concurrent writer modified the session.
var errSessionConflict = errors.New("checkout session modified concurrently")

const sessionCols = `id, protocol, actor_key_hash, internal_state, saga_step, currency, line_items_json, buyer_json,
	shipping_address_json, fulfillment_options_json, selected_fulfillment_id, totals_json, messages_json, continue_url,
	upstream_cart_token, upstream_order_id, payment_provider, payment_intent_id, stripe_charge_id, pii_redacted,
	lease_expires_at, expires_at, completed_at, created_at, updated_at, payment_attempt, spt_token, meta_json, webhook_target, version`

func scanSession(row interface{ Scan(...any) error }) (*Session, error) {
	var s Session
	var lines, opts, totals, msgs, meta string
	var buyer, ship, sel, cont, cart, upOrder, provider, pi, ch, spt, hook sql.NullString
	var lease, completed sql.NullInt64
	var redacted int
	err := row.Scan(&s.ID, &s.Protocol, &s.ActorHash, &s.State, &s.SagaStep, &s.Currency, &lines, &buyer, &ship, &opts, &sel,
		&totals, &msgs, &cont, &cart, &upOrder, &provider, &pi, &ch, &redacted, &lease, &s.ExpiresAt, &completed,
		&s.CreatedAt, &s.UpdatedAt, &s.PaymentAttempt, &spt, &meta, &hook, &s.Version)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(lines), &s.Lines)
	_ = json.Unmarshal([]byte(opts), &s.Options)
	_ = json.Unmarshal([]byte(totals), &s.Totals)
	_ = json.Unmarshal([]byte(msgs), &s.Messages)
	_ = json.Unmarshal([]byte(meta), &s.Meta)
	s.PIIRedacted = redacted == 1
	if buyer.Valid && !s.PIIRedacted {
		s.Buyer = &Buyer{}
		_ = json.Unmarshal([]byte(buyer.String), s.Buyer)
	}
	if ship.Valid && !s.PIIRedacted {
		s.Shipping = &Address{}
		_ = json.Unmarshal([]byte(ship.String), s.Shipping)
	}
	if sel.Valid && sel.String != "" {
		_ = json.Unmarshal([]byte(sel.String), &s.Selected)
	}
	s.ContinueURL, s.CartToken, s.UpstreamOrderID = cont.String, cart.String, upOrder.String
	s.PaymentProvider, s.PaymentIntentID, s.ChargeID = provider.String, pi.String, ch.String
	s.SPTToken, s.WebhookTarget = spt.String, hook.String
	s.LeaseExpiresAt, s.CompletedAt = lease.Int64, completed.Int64
	return &s, nil
}

func loadSession(ctx context.Context, q execer, id string) (*Session, error) {
	s, err := scanSession(q.QueryRowContext(ctx, `SELECT `+sessionCols+` FROM checkout_sessions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return s, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// saveSession inserts a new session (Version == 0) or updates an existing row with
// optimistic locking on Version so concurrent mutations cannot overwrite each other.
func saveSession(ctx context.Context, q execer, s *Session) error {
	s.UpdatedAt = store.Now()
	if s.CreatedAt == 0 {
		s.CreatedAt = s.UpdatedAt
	}
	var buyer, ship any
	if s.Buyer != nil && !s.PIIRedacted {
		buyer = mustJSON(s.Buyer)
	}
	if s.Shipping != nil && !s.PIIRedacted {
		ship = mustJSON(s.Shipping)
	}
	var sel any
	if len(s.Selected) > 0 {
		sel = mustJSON(s.Selected)
	}
	lines, opts, msgs := s.Lines, s.Options, s.Messages
	if lines == nil {
		lines = []Line{}
	}
	if opts == nil {
		opts = []Option{}
	}
	if msgs == nil {
		msgs = []Message{}
	}
	redacted := 0
	if s.PIIRedacted {
		redacted = 1
	}
	if s.Version == 0 {
		_, err := q.ExecContext(ctx, `INSERT INTO checkout_sessions (`+sessionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			s.ID, s.Protocol, s.ActorHash, s.State, s.SagaStep, strings.ToUpper(s.Currency), mustJSON(lines), buyer, ship,
			mustJSON(opts), sel, mustJSON(s.Totals), mustJSON(msgs), nullable(s.ContinueURL), nullable(s.CartToken),
			nullable(s.UpstreamOrderID), nullable(s.PaymentProvider), nullable(s.PaymentIntentID), nullable(s.ChargeID),
			redacted, nullInt(s.LeaseExpiresAt), s.ExpiresAt, nullInt(s.CompletedAt), s.CreatedAt, s.UpdatedAt,
			s.PaymentAttempt, nullable(s.SPTToken), mustJSON(s.Meta), nullable(s.WebhookTarget), 1)
		if err != nil {
			return err
		}
		s.Version = 1
		return nil
	}
	res, err := q.ExecContext(ctx, `UPDATE checkout_sessions SET internal_state=?, saga_step=?,
		currency=?, line_items_json=?, buyer_json=?, shipping_address_json=?, fulfillment_options_json=?,
		selected_fulfillment_id=?, totals_json=?, messages_json=?, continue_url=?, upstream_cart_token=?,
		upstream_order_id=?, payment_provider=?, payment_intent_id=?, stripe_charge_id=?,
		pii_redacted=?, lease_expires_at=?, expires_at=?, completed_at=?, updated_at=?, payment_attempt=?,
		spt_token=?, meta_json=?, webhook_target=?, version=version+1 WHERE id=? AND version=?`,
		s.State, s.SagaStep, strings.ToUpper(s.Currency), mustJSON(lines), buyer, ship,
		mustJSON(opts), sel, mustJSON(s.Totals), mustJSON(msgs), nullable(s.ContinueURL), nullable(s.CartToken),
		nullable(s.UpstreamOrderID), nullable(s.PaymentProvider), nullable(s.PaymentIntentID), nullable(s.ChargeID),
		redacted, nullInt(s.LeaseExpiresAt), s.ExpiresAt, nullInt(s.CompletedAt), s.UpdatedAt,
		s.PaymentAttempt, nullable(s.SPTToken), mustJSON(s.Meta), nullable(s.WebhookTarget), s.ID, s.Version)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errSessionConflict
	}
	s.Version++
	return nil
}

// countOpenSessions counts non-terminal sessions of an actor (SPEC §5.5 quota).
func countOpenSessions(ctx context.Context, q execer, actor string, now int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM checkout_sessions WHERE actor_key_hash = ?
		AND internal_state IN ('incomplete', 'ready', 'escalated', 'processing') AND expires_at > ?`, actor, now).Scan(&n)
	return n, err
}

// loadOffer returns an offer by id, or nil.
func loadOffer(ctx context.Context, q execer, id string) (*Offer, error) {
	var o Offer
	var sku, gtin, parent, brand, cat, checkout sql.NullString
	var stock sql.NullInt64
	var attrs, imgs string
	err := q.QueryRowContext(ctx, `SELECT offer_id, sku, gtin, parent_group_id, title, description, brand, category, price_minor,
		currency, availability, stock_qty, item_condition, fulfillment_kind, attributes_json, images_json, source_url, checkout_url
		FROM offers WHERE offer_id = ?`, id).Scan(&o.OfferID, &sku, &gtin, &parent, &o.Title, &o.Description, &brand, &cat,
		&o.PriceMinor, &o.Currency, &o.Availability, &stock, &o.Condition, &o.FulfillmentKind, &attrs, &imgs, &o.SourceURL, &checkout)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.SKU, o.GTIN, o.ParentGroupID, o.Brand, o.Category, o.CheckoutURL = sku.String, gtin.String, parent.String, brand.String, cat.String, checkout.String
	if stock.Valid {
		v := stock.Int64
		o.StockQty = &v
	}
	_ = json.Unmarshal([]byte(attrs), &o.Attributes)
	_ = json.Unmarshal([]byte(imgs), &o.Images)
	return &o, nil
}

// ListOffers returns all offers ordered by offer_id in a single query (no N+1).
func ListOffers(ctx context.Context, db *store.DB) ([]Offer, error) {
	rows, err := db.QueryContext(ctx, `SELECT offer_id, sku, gtin, parent_group_id, title, description, brand, category, price_minor,
		currency, availability, stock_qty, item_condition, fulfillment_kind, attributes_json, images_json, source_url, checkout_url
		FROM offers ORDER BY offer_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Offer
	for rows.Next() {
		var o Offer
		var sku, gtin, parent, brand, cat, checkout sql.NullString
		var stock sql.NullInt64
		var attrs, imgs string
		if err := rows.Scan(&o.OfferID, &sku, &gtin, &parent, &o.Title, &o.Description, &brand, &cat,
			&o.PriceMinor, &o.Currency, &o.Availability, &stock, &o.Condition, &o.FulfillmentKind, &attrs, &imgs, &o.SourceURL, &checkout); err != nil {
			return nil, err
		}
		o.SKU, o.GTIN, o.ParentGroupID, o.Brand, o.Category, o.CheckoutURL = sku.String, gtin.String, parent.String, brand.String, cat.String, checkout.String
		if stock.Valid {
			v := stock.Int64
			o.StockQty = &v
		}
		_ = json.Unmarshal([]byte(attrs), &o.Attributes)
		_ = json.Unmarshal([]byte(imgs), &o.Images)
		out = append(out, o)
	}
	return out, rows.Err()
}

// ReplaceOffers stores a full catalog snapshot: offers absent from the snapshot
// are deleted (reserved offers are kept as out_of_stock to keep reservations valid).
func ReplaceOffers(ctx context.Context, db *store.DB, offers []Offer) (int, error) {
	now := store.Now()
	err := db.Tx(ctx, func(tx *sql.Tx) error {
		seen := map[string]bool{}
		for _, o := range offers {
			if o.OfferID != "" {
				seen[o.OfferID] = true
			}
		}
		// Remove stale offers (and clear SKUs on retained reserved/existing offers)
		// BEFORE upserting so recreated products or reassigned SKUs never hit the
		// unique non-empty SKU index.
		rows, err := tx.QueryContext(ctx, `SELECT offer_id FROM offers`)
		if err != nil {
			return err
		}
		var stale []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil && !seen[id] {
				stale = append(stale, id)
			}
		}
		rows.Close()
		for _, id := range stale {
			var reserved int
			_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM stock_reservations WHERE offer_id = ? AND status = 'active'`, id).Scan(&reserved)
			if reserved > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE offers SET availability = 'out_of_stock', sku = NULL, updated_at = ? WHERE offer_id = ?`, now, id); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM offers WHERE offer_id = ?`, id); err != nil {
				return err
			}
		}
		// Clear SKUs on remaining rows before re-populating so SKU swaps between
		// existing offer_ids cannot collide mid-batch.
		if _, err := tx.ExecContext(ctx, `UPDATE offers SET sku = NULL WHERE sku IS NOT NULL`); err != nil {
			return err
		}
		inserted := map[string]bool{}
		usedSKU := map[string]bool{}
		for _, o := range offers {
			if o.OfferID == "" || inserted[o.OfferID] {
				continue
			}
			inserted[o.OfferID] = true
			// Variations or JSON-LD offers may inherit a duplicate parent SKU; keep
			// the first owner and leave subsequent duplicates empty to satisfy the
			// unique non-empty SKU constraint without aborting the sync.
			if o.SKU != "" {
				if usedSKU[o.SKU] {
					o.SKU = ""
				} else {
					usedSKU[o.SKU] = true
				}
			}
			if o.Availability == "" {
				o.Availability = "in_stock"
			}
			if o.Condition == "" {
				o.Condition = "new"
			}
			if o.FulfillmentKind == "" {
				o.FulfillmentKind = KindPhysical
			}
			attrs := o.Attributes
			if attrs == nil {
				attrs = map[string]string{}
			}
			imgs := o.Images
			if imgs == nil {
				imgs = []string{}
			}
			var stock any
			if o.StockQty != nil {
				stock = *o.StockQty
			}
			_, err := tx.ExecContext(ctx, `INSERT INTO offers (offer_id, sku, gtin, parent_group_id, title, description, brand, category,
				price_minor, currency, availability, stock_qty, item_condition, fulfillment_kind, attributes_json, images_json, source_url,
				checkout_url, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(offer_id) DO UPDATE SET sku=excluded.sku, gtin=excluded.gtin, parent_group_id=excluded.parent_group_id,
				title=excluded.title, description=excluded.description, brand=excluded.brand, category=excluded.category,
				price_minor=excluded.price_minor, currency=excluded.currency, availability=excluded.availability,
				stock_qty=excluded.stock_qty, item_condition=excluded.item_condition, fulfillment_kind=excluded.fulfillment_kind,
				attributes_json=excluded.attributes_json, images_json=excluded.images_json, source_url=excluded.source_url,
				checkout_url=excluded.checkout_url, updated_at=excluded.updated_at`,
				o.OfferID, nullable(o.SKU), nullable(o.GTIN), nullable(o.ParentGroupID), o.Title, o.Description, nullable(o.Brand),
				nullable(o.Category), o.PriceMinor, strings.ToUpper(o.Currency), o.Availability, stock, o.Condition, o.FulfillmentKind,
				mustJSON(attrs), mustJSON(imgs), o.SourceURL, nullable(o.CheckoutURL), now)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return len(offers), err
}

// loadOrder returns the order of a session or by order id.
func loadOrder(ctx context.Context, q execer, where string, arg any) (*Order, error) {
	var o Order
	var sess sql.NullString
	var tracking, totals string
	err := q.QueryRowContext(ctx, `SELECT order_id, checkout_session_id, upstream_order_id, protocol, status, tracking_json, totals_json,
		created_at, updated_at FROM orders WHERE `+where+` = ?`, arg).Scan(&o.OrderID, &sess, &o.UpstreamOrderID, &o.Protocol,
		&o.Status, &tracking, &totals, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.SessionID = sess.String
	_ = json.Unmarshal([]byte(tracking), &o.Tracking)
	_ = json.Unmarshal([]byte(totals), &o.Totals)
	return &o, nil
}

func saveOrder(ctx context.Context, q execer, o *Order) error {
	o.UpdatedAt = store.Now()
	if o.CreatedAt == 0 {
		o.CreatedAt = o.UpdatedAt
	}
	tr := o.Tracking
	if tr == nil {
		tr = []Tracking{}
	}
	_, err := q.ExecContext(ctx, `INSERT INTO orders (order_id, checkout_session_id, upstream_order_id, protocol, status, tracking_json,
		totals_json, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?)
		ON CONFLICT(order_id) DO UPDATE SET status=excluded.status, tracking_json=excluded.tracking_json, totals_json=excluded.totals_json,
		updated_at=excluded.updated_at`, o.OrderID, nullable(o.SessionID), o.UpstreamOrderID, o.Protocol, o.Status, mustJSON(tr),
		mustJSON(o.Totals), o.CreatedAt, o.UpdatedAt)
	return err
}

// recordFailure inserts or updates an unresolved failed_fulfillments incident
// (SPEC §4 table 10), deduplicating by (checkout_session_id, stage, resolved=0)
// so reconciler retries never flood the alert queue with duplicate rows.
func recordFailure(ctx context.Context, q execer, s *Session, stage, lastErr string, payload any) error {
	now := store.Now()
	res, err := q.ExecContext(ctx, `UPDATE failed_fulfillments
		SET last_error = ?, payload_json = ?, upstream_order_id = coalesce(?, upstream_order_id),
			payment_intent_id = CASE WHEN ? != '' THEN ? ELSE payment_intent_id END
		WHERE checkout_session_id = ? AND stage = ? AND resolved = 0`,
		lastErr, mustJSON(payload), nullable(s.UpstreamOrderID), s.PaymentIntentID, s.PaymentIntentID, s.ID, stage)
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	}
	_, err = q.ExecContext(ctx, `INSERT INTO failed_fulfillments (checkout_session_id, upstream_order_id, payment_intent_id, stage,
		payload_json, next_retry_at, last_error, created_at) VALUES (?,?,?,?,?,?,?,?)`, s.ID, nullable(s.UpstreamOrderID),
		s.PaymentIntentID, stage, mustJSON(payload), now+300, lastErr, now)
	return err
}
