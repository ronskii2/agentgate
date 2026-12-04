package commerce

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/ronskii2/agentgate/internal/store"
)

// digitalBackend sells digital goods from a local catalog file. Stock is tracked
// with stock_reservations (SPEC §4.5) and orders exist only in AgentGate.
type digitalBackend struct {
	db   *store.DB
	file string
}

func (d *digitalBackend) Name() string         { return "digital" }
func (d *digitalBackend) Stateless() bool      { return false }
func (d *digitalBackend) LocalStock() bool     { return true }
func (d *digitalBackend) Orders() OrderBackend { return d }

// SyncCatalog reads the catalog file: a JSON array of offers (the Offer JSON shape).
// Committed reservations are subtracted from each offer's configured stock_qty so
// periodic syncs and restarts never restore already-sold digital inventory.
func (d *digitalBackend) SyncCatalog(ctx context.Context) ([]Offer, error) {
	b, err := os.ReadFile(d.file)
	if err != nil {
		return nil, err
	}
	var offers []Offer
	if err := json.Unmarshal(b, &offers); err != nil {
		return nil, fmt.Errorf("digital catalog %s: %w", d.file, err)
	}
	for i := range offers {
		offers[i].FulfillmentKind = KindDigital
		if offers[i].OfferID == "" {
			return nil, fmt.Errorf("digital catalog %s: entry %d has no offer_id", d.file, i)
		}
		if offers[i].StockQty != nil && d.db != nil {
			var committed int64
			_ = d.db.QueryRowContext(ctx, `SELECT coalesce(sum(qty), 0) FROM stock_reservations WHERE offer_id = ? AND status = 'committed'`,
				offers[i].OfferID).Scan(&committed)
			rem := *offers[i].StockQty - committed
			if rem < 0 {
				rem = 0
			}
			offers[i].StockQty = &rem
			if rem == 0 {
				offers[i].Availability = "out_of_stock"
			}
		}
	}
	return offers, nil
}

func (d *digitalBackend) Quote(ctx context.Context, s *Session) error {
	return localQuote(ctx, d.db, s, func(o *Offer) *int64 { return available(ctx, d.db, o, s.ID) }, true)
}

// available returns stock_qty minus active reservations of other sessions.
func available(ctx context.Context, q execer, o *Offer, sessionID string) *int64 {
	if o.StockQty == nil {
		return nil
	}
	var reserved int64
	_ = q.QueryRowContext(ctx, `SELECT coalesce(sum(qty), 0) FROM stock_reservations WHERE offer_id = ? AND status = 'active'
		AND expires_at > ? AND checkout_session_id != ?`, o.OfferID, store.Now(), sessionID).Scan(&reserved)
	v := *o.StockQty - reserved
	return &v
}

func (d *digitalBackend) FindPendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error) {
	if s.UpstreamOrderID == "" {
		return nil, nil
	}
	return &UpstreamOrder{ID: s.UpstreamOrderID, Status: "pending", Currency: s.Currency, TotalMinor: s.Totals.Total}, nil
}

func (d *digitalBackend) CreatePendingOrder(_ context.Context, s *Session) (*UpstreamOrder, error) {
	return &UpstreamOrder{ID: newID("dg_"), Status: "pending", Currency: s.Currency, TotalMinor: s.Totals.Total}, nil
}

func (d *digitalBackend) CancelOrder(context.Context, *Session, string) error { return nil }

func (d *digitalBackend) MarkPaid(context.Context, *Session, string, string, string) error {
	return nil
}

func (d *digitalBackend) GetOrder(ctx context.Context, id string) (*UpstreamOrder, error) {
	out := &UpstreamOrder{ID: id, Status: "processing"}
	if d.db != nil {
		var cur, totalsJSON string
		if err := d.db.QueryRowContext(ctx, `SELECT currency, totals_json FROM checkout_sessions WHERE upstream_order_id = ?`, id).Scan(&cur, &totalsJSON); err == nil {
			var t Totals
			if json.Unmarshal([]byte(totalsJSON), &t) == nil {
				out.Currency = cur
				out.TotalMinor = t.Total
			}
		}
	}
	return out, nil
}
