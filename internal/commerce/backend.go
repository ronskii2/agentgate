package commerce

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
)

// Backend is a catalog and order system behind a commerce driver (SPEC §6).
type Backend interface {
	Name() string
	// SyncCatalog returns the full catalog snapshot.
	SyncCatalog(ctx context.Context) ([]Offer, error)
	// Quote prices the session in place: line prices and availability, fulfillment
	// options, totals and messages. It must not create orders or charge.
	Quote(ctx context.Context, s *Session) error
	// Stateless backends (json_ld) only hand the buyer off to the merchant's own
	// checkout; they have no orders.
	Stateless() bool
	// LocalStock reports whether stock is reserved locally (stock_reservations).
	LocalStock() bool
	Orders() OrderBackend
}

// OrderBackend is the order side used by the Order-First saga (SPEC §5.5).
type OrderBackend interface {
	// FindPendingOrder looks up an order created earlier for this session (protection
	// against re-creation when a response was lost).
	FindPendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error)
	// CreatePendingOrder creates an unpaid order.
	CreatePendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error)
	CancelOrder(ctx context.Context, s *Session, id string) error
	MarkPaid(ctx context.Context, s *Session, id, paymentIntent, charge string) error
	// GetOrder returns nil when the order no longer exists (deleted or trashed).
	GetOrder(ctx context.Context, id string) (*UpstreamOrder, error)
}

// UpstreamOrder is an order in the merchant system.
type UpstreamOrder struct {
	ID         string
	Number     string
	Status     string
	Currency   string
	TotalMinor int64
	Permalink  string
}

// errNotFound is returned by backends for missing upstream objects.
var errNotFound = errors.New("not found")

// minorUnits is the ISO 4217 exponent of currencies that do not use two decimals.
var minorUnits = map[string]int{
	"BIF": 0, "CLP": 0, "DJF": 0, "GNF": 0, "ISK": 0, "JPY": 0, "KMF": 0, "KRW": 0, "PYG": 0, "RWF": 0,
	"UGX": 0, "UYI": 0, "VND": 0, "VUV": 0, "XAF": 0, "XOF": 0, "XPF": 0,
	"BHD": 3, "IQD": 3, "JOD": 3, "KWD": 3, "LYD": 3, "OMR": 3, "TND": 3,
}

// MinorUnit returns the number of decimals of a currency.
func MinorUnit(currency string) int {
	if v, ok := minorUnits[strings.ToUpper(currency)]; ok {
		return v
	}
	return 2
}

// ParseDecimal converts a decimal string ("29.35") to minor units, rounding half
// away from zero at the given number of decimals.
func ParseDecimal(s string, decimals int) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty amount")
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid amount %q", s)
	}
	scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil))
	r.Mul(r, scale)
	// Round half away from zero.
	num, den := r.Num(), r.Denom()
	q, m := new(big.Int).QuoRem(num, den, new(big.Int))
	if new(big.Int).Mul(new(big.Int).Abs(m), big.NewInt(2)).Cmp(den) >= 0 {
		if num.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("amount out of range")
	}
	return q.Int64(), nil
}

// FormatDecimal renders minor units as a decimal string.
func FormatDecimal(v int64, decimals int) string {
	if decimals == 0 {
		return fmt.Sprintf("%d", v)
	}
	neg := v < 0
	if neg {
		v = -v
	}
	p := int64(1)
	for i := 0; i < decimals; i++ {
		p *= 10
	}
	out := fmt.Sprintf("%d.%0*d", v/p, decimals, v%p)
	if neg {
		out = "-" + out
	}
	return out
}

// localQuote prices a session from the offers table: used by the digital and
// json_ld drivers. avail returns the quantity still available for an offer (nil =
// unlimited).
func localQuote(ctx context.Context, q execer, s *Session, avail func(o *Offer) *int64, exact bool) error {
	s.Messages = nil
	s.Totals = Totals{Exact: exact}
	var currency string
	digital := false
	for i := range s.Lines {
		l := &s.Lines[i]
		o, err := loadOffer(ctx, q, l.OfferID)
		if err != nil {
			return err
		}
		if o == nil {
			l.Available = false
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "not_found", Content: "This item is no longer sold.",
				Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
			continue
		}
		if currency == "" {
			currency = o.Currency
		}
		l.Title, l.UnitMinor, l.Kind, l.URL, l.SKU = o.Title, o.PriceMinor, o.FulfillmentKind, o.SourceURL, o.SKU
		if len(o.Images) > 0 {
			l.ImageURL = o.Images[0]
		}
		if o.PriceMinor < 0 || (l.Quantity > 0 && o.PriceMinor > math.MaxInt64/l.Quantity) {
			return fmt.Errorf("line total overflow for offer %s", o.OfferID)
		}
		l.TotalMinor = o.PriceMinor * l.Quantity
		if s.Totals.Subtotal > math.MaxInt64-l.TotalMinor {
			return fmt.Errorf("cart subtotal overflow")
		}
		l.TaxMinor = 0
		l.Available = o.Availability == "in_stock" || o.Availability == "backorder" || o.Availability == "preorder"
		if a := avail(o); l.Available && a != nil && *a < l.Quantity {
			l.Available = false
		}
		if !l.Available {
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "out_of_stock", Content: o.Title + " is out of stock.",
				Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
		}
		if !strings.EqualFold(o.Currency, currency) {
			l.Available = false
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "invalid", Content: "Items in different currencies cannot be bought together.",
				Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
		}
		if o.FulfillmentKind == KindDigital {
			digital = true
		}
		s.Totals.Subtotal += l.TotalMinor
	}
	if currency != "" {
		s.Currency = strings.ToUpper(currency)
	}
	s.Meta.MinorUnit = MinorUnit(s.Currency)
	s.Options = nil
	if digital {
		s.Options = append(s.Options, Option{ID: "digital", Type: "digital", Title: "Instant digital delivery"})
	}
	s.Totals.Total = s.Totals.Subtotal
	return nil
}

func errorsAs(err error, target any) bool { return err != nil && errors.As(err, target) }
