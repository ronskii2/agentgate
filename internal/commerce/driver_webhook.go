package commerce

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ronskii2/agentgate/internal/store"
)

// SignatureHeader carries HMAC signatures of the generic webhook driver, in both
// directions: "t=<unix seconds>,v1=<hex HMAC-SHA256(secret, t + "." + body)>" (the
// ACP Merchant-Signature scheme, SPEC_LOCK_NOTES A4).
const SignatureHeader = "AgentGate-Signature"

// SignHMAC returns a "t=…,v1=…" signature of body.
func SignHMAC(secret []byte, t int64, body []byte) string {
	m := hmac.New(sha256.New, secret)
	fmt.Fprintf(m, "%d.", t)
	m.Write(body)
	return fmt.Sprintf("t=%d,v1=%s", t, hex.EncodeToString(m.Sum(nil)))
}

// VerifyHMAC checks a "t=…,v1=…" signature with a tolerance window.
func VerifyHMAC(secret []byte, header string, body []byte, now time.Time, tolerance time.Duration) bool {
	var t int64
	var sig string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "t":
			t, _ = strconv.ParseInt(v, 10, 64)
		case "v1":
			sig = v
		}
	}
	if t == 0 || sig == "" || len(secret) == 0 {
		return false
	}
	if d := now.Sub(time.Unix(t, 0)); d > tolerance || d < -tolerance {
		return false
	}
	want := SignHMAC(secret, t, body)
	_, wantSig, _ := strings.Cut(want, ",v1=")
	return hmac.Equal([]byte(strings.ToLower(sig)), []byte(wantSig))
}

// webhookBackend is the generic "webhook" driver: a merchant backend implements a
// small signed JSON protocol (docs/drivers/webhook.md) for catalog, quotes and orders.
type webhookBackend struct {
	db         *store.DB
	orderURL   string
	catalogURL string
	secretEnv  string
	client     *http.Client
}

func (w *webhookBackend) Name() string         { return "webhook" }
func (w *webhookBackend) Stateless() bool      { return false }
func (w *webhookBackend) LocalStock() bool     { return false }
func (w *webhookBackend) Orders() OrderBackend { return w }

func (w *webhookBackend) secret() []byte { return []byte(os.Getenv(w.secretEnv)) }

type webhookError struct {
	Status  int
	Method  string
	Message string
}

func (e *webhookError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("merchant backend: %s %d: %s", e.Method, e.Status, e.Message)
	}
	return fmt.Sprintf("merchant backend: %s %d", e.Method, e.Status)
}

func (w *webhookBackend) call(ctx context.Context, method, url string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(SignatureHeader, SignHMAC(w.secret(), time.Now().Unix(), body))
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode/100 != 2 {
		return &webhookError{Status: resp.StatusCode, Method: method, Message: strings.TrimSpace(string(rb))}
	}
	if out != nil {
		return json.Unmarshal(rb, out)
	}
	return nil
}

func (w *webhookBackend) SyncCatalog(ctx context.Context) ([]Offer, error) {
	if w.catalogURL == "" {
		return nil, nil
	}
	var offers []Offer
	err := w.call(ctx, http.MethodGet, w.catalogURL, nil, &offers)
	return offers, err
}

type whSession struct {
	ID       string   `json:"id"`
	Currency string   `json:"currency"`
	Lines    []Line   `json:"line_items"`
	Buyer    *Buyer   `json:"buyer,omitempty"`
	Shipping *Address `json:"shipping_address,omitempty"`
	Selected []string `json:"selected_fulfillment_options,omitempty"`
	Totals   *Totals  `json:"totals,omitempty"`
}

type whQuote struct {
	Lines    []Line    `json:"line_items"`
	Options  []Option  `json:"fulfillment_options"`
	Selected []string  `json:"selected_fulfillment_options"`
	Totals   Totals    `json:"totals"`
	Currency string    `json:"currency"`
	Messages []Message `json:"messages"`
}

type whOrder struct {
	OrderID    string `json:"order_id"`
	Number     string `json:"order_number"`
	Status     string `json:"status"`
	Currency   string `json:"currency"`
	TotalMinor int64  `json:"total_minor"`
	Permalink  string `json:"permalink_url"`
}

func (o *whOrder) upstream() *UpstreamOrder {
	if o == nil || o.OrderID == "" {
		return nil
	}
	return &UpstreamOrder{ID: o.OrderID, Number: o.Number, Status: o.Status, Currency: strings.ToUpper(o.Currency), TotalMinor: o.TotalMinor, Permalink: o.Permalink}
}

func (w *webhookBackend) sess(s *Session) whSession {
	return whSession{ID: s.ID, Currency: s.Currency, Lines: s.Lines, Buyer: s.Buyer, Shipping: s.Shipping, Selected: s.Selected, Totals: &s.Totals}
}

func (w *webhookBackend) Quote(ctx context.Context, s *Session) error {
	// Line titles and URLs come from the local catalog; prices from the merchant.
	_ = localQuote(ctx, w.db, s, func(*Offer) *int64 { return nil }, true)
	var q whQuote
	if err := w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "quote", "session": w.sess(s)}, &q); err != nil {
		return err
	}
	byOffer := map[string]Line{}
	for _, l := range q.Lines {
		byOffer[l.OfferID] = l
	}
	for i := range s.Lines {
		if r, ok := byOffer[s.Lines[i].OfferID]; ok {
			s.Lines[i].UnitMinor, s.Lines[i].TotalMinor, s.Lines[i].TaxMinor, s.Lines[i].Available = r.UnitMinor, r.TotalMinor, r.TaxMinor, r.Available
			if r.Title != "" {
				s.Lines[i].Title = r.Title
			}
			if r.Kind != "" {
				s.Lines[i].Kind = r.Kind
			}
			if r.SKU != "" {
				s.Lines[i].SKU = r.SKU
			}
			if r.URL != "" {
				s.Lines[i].URL = r.URL
			}
			if r.ImageURL != "" {
				s.Lines[i].ImageURL = r.ImageURL
			}
		} else {
			s.Lines[i].Available = false
		}
	}
	s.Options, s.Selected, s.Totals, s.Messages = q.Options, q.Selected, q.Totals, q.Messages
	s.Totals.Exact = true
	if q.Currency != "" {
		s.Currency = strings.ToUpper(q.Currency)
	}
	s.Meta.MinorUnit = MinorUnit(s.Currency)
	return nil
}

func (w *webhookBackend) FindPendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error) {
	var o whOrder
	err := w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "find_order", "session_id": s.ID}, &o)
	if err == errNotFound {
		return nil, nil
	}
	return o.upstream(), err
}

func (w *webhookBackend) CreatePendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error) {
	var o whOrder
	if err := w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "create_order", "session": w.sess(s)}, &o); err != nil {
		return nil, err
	}
	if o.OrderID == "" {
		return nil, fmt.Errorf("merchant backend: create_order returned no order_id")
	}
	return o.upstream(), nil
}

func (w *webhookBackend) CancelOrder(ctx context.Context, s *Session, id string) error {
	return w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "cancel_order", "order_id": id, "session_id": s.ID}, nil)
}

func (w *webhookBackend) MarkPaid(ctx context.Context, s *Session, id, pi, ch string) error {
	return w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "mark_paid", "order_id": id, "session_id": s.ID,
		"payment_intent_id": pi, "charge_id": ch}, nil)
}

func (w *webhookBackend) GetOrder(ctx context.Context, id string) (*UpstreamOrder, error) {
	var o whOrder
	err := w.call(ctx, http.MethodPost, w.orderURL, map[string]any{"action": "get_order", "order_id": id}, &o)
	if err == errNotFound {
		return nil, nil
	}
	return o.upstream(), err
}
