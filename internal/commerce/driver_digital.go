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
func (d *digitalBackend) SyncCatalog(context.Context) ([]Offer, error) {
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

func (d *digitalBackend) GetOrder(_ context.Context, id string) (*UpstreamOrder, error) {
	return &UpstreamOrder{ID: id, Status: "processing"}, nil
}
