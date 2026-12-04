package commerce

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Stripe is a minimal versioned Stripe HTTP client for the Order-First saga (SPEC
// §5.5 step 3; digest stripe-woocommerce.md §1-2). Only a restricted key (rk_*) is
// accepted; every request pins Stripe-Version.
type Stripe struct {
	Base       string
	KeyEnv     string
	APIVersion string
	HTTP       *http.Client
	// ManualCapture requests a two-phase hold (capture_method=manual); off by default
	// because SPT support for holds is not documented (digest §1.5).
	ManualCapture bool
}

// PaymentIntent is the subset of the Stripe object used by the saga.
type PaymentIntent struct {
	ID            string          `json:"id"`
	Status        string          `json:"status"`
	Amount        int64           `json:"amount"`
	Currency      string          `json:"currency"`
	LatestCharge  json.RawMessage `json:"latest_charge"`
	NextAction    *NextAction     `json:"next_action"`
	LastError     *StripeErrorObj `json:"last_payment_error"`
	CaptureMethod string          `json:"capture_method"`
}

// NextAction is the 3DS hand-off (shape not in frozen sources: SPEC_LOCK_NOTES S6).
type NextAction struct {
	Type          string `json:"type"`
	RedirectToURL *struct {
		URL string `json:"url"`
	} `json:"redirect_to_url"`
}

// ChargeID returns latest_charge as an id (string or expanded object).
func (p *PaymentIntent) ChargeID() string {
	if len(p.LatestCharge) == 0 || string(p.LatestCharge) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(p.LatestCharge, &s) == nil {
		return s
	}
	var o struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(p.LatestCharge, &o)
	return o.ID
}

// IsRefunded reports whether latest_charge (when expanded) indicates the charge
// was already refunded (Stripe keeps PaymentIntent.status == "succeeded" after refund).
func (p *PaymentIntent) IsRefunded() bool {
	if len(p.LatestCharge) == 0 || string(p.LatestCharge) == "null" {
		return false
	}
	var ch struct {
		Refunded       bool  `json:"refunded"`
		AmountRefunded int64 `json:"amount_refunded"`
	}
	if json.Unmarshal(p.LatestCharge, &ch) != nil {
		return false
	}
	return ch.Refunded || ch.AmountRefunded > 0
}

// RedirectURL returns the 3DS redirect URL, if Stripe returned one.
func (p *PaymentIntent) RedirectURL() string {
	if p.NextAction != nil && p.NextAction.RedirectToURL != nil {
		return p.NextAction.RedirectToURL.URL
	}
	return ""
}

// StripeErrorObj is the Stripe error object.
type StripeErrorObj struct {
	Type          string         `json:"type"`
	Code          string         `json:"code"`
	DeclineCode   string         `json:"decline_code"`
	Message       string         `json:"message"`
	PaymentIntent *PaymentIntent `json:"payment_intent"`
}

// StripeError is a non-2xx Stripe response.
type StripeError struct {
	Status int
	Obj    StripeErrorObj
}

func (e *StripeError) Error() string {
	return fmt.Sprintf("stripe %d %s/%s: %s", e.Status, e.Obj.Type, e.Obj.Code, e.Obj.Message)
}

// Declined reports a definitive payment failure (card error or invalid request
// about the payment method), as opposed to an unknown outcome.
func (e *StripeError) Declined() bool {
	return e.Status == http.StatusPaymentRequired || e.Obj.Type == "card_error" ||
		(e.Status == http.StatusBadRequest && e.Obj.Type == "invalid_request_error")
}

func (c *Stripe) key() (string, error) {
	k := os.Getenv(c.KeyEnv)
	if !strings.HasPrefix(k, "rk_live_") && !strings.HasPrefix(k, "rk_test_") {
		return "", fmt.Errorf("stripe: %s must hold a restricted key (rk_live_/rk_test_)", c.KeyEnv)
	}
	return k, nil
}

func (c *Stripe) call(ctx context.Context, method, path string, form url.Values, idemKey string, out any) error {
	key, err := c.key()
	if err != nil {
		return err
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Stripe-Version", c.APIVersion)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		se := &StripeError{Status: resp.StatusCode}
		var env struct {
			Error StripeErrorObj `json:"error"`
		}
		_ = json.Unmarshal(b, &env)
		se.Obj = env.Error
		return se
	}
	return json.Unmarshal(b, out)
}

// PIKey is the PaymentIntent idempotency key of a session attempt: agw_pi_{id} for
// the first attempt (SPEC §5.5), agw_pi_{id}_{n} after a decline (SPEC_LOCK_NOTES S5).
func PIKey(sessionID string, attempt int) string {
	if attempt <= 1 {
		return "agw_pi_" + sessionID
	}
	return fmt.Sprintf("agw_pi_%s_%d", sessionID, attempt)
}

// CreatePaymentIntent confirms a PaymentIntent with a Shared Payment Token.
func (c *Stripe) CreatePaymentIntent(ctx context.Context, s *Session, orderID string) (*PaymentIntent, error) {
	f := url.Values{}
	f.Set("amount", fmt.Sprint(s.Totals.Total))
	f.Set("currency", strings.ToLower(s.Currency))
	f.Set("payment_method_data[shared_payment_granted_token]", s.SPTToken)
	f.Set("confirm", "true")
	if c.ManualCapture {
		f.Set("capture_method", "manual")
	}
	f.Add("expand[]", "latest_charge")
	f.Set("metadata[agentgate_session_id]", s.ID)
	if orderID != "" {
		f.Set("metadata[order_id]", orderID)
	}
	var pi PaymentIntent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents", f, PIKey(s.ID, s.PaymentAttempt), &pi)
	return &pi, err
}

// GetPaymentIntent retrieves a PaymentIntent with latest_charge expanded so
// callers can detect refunded charges.
func (c *Stripe) GetPaymentIntent(ctx context.Context, id string) (*PaymentIntent, error) {
	var pi PaymentIntent
	err := c.call(ctx, http.MethodGet, "/v1/payment_intents/"+url.PathEscape(id)+"?expand[]=latest_charge", nil, "", &pi)
	return &pi, err
}

// Capture captures a held PaymentIntent.
func (c *Stripe) Capture(ctx context.Context, id string) (*PaymentIntent, error) {
	return c.CaptureWithKey(ctx, id, "agw_cap_"+id)
}

// CaptureWithKey captures a held PaymentIntent using an explicit idempotency key
// so retries after a cached Stripe error are not stuck for 24h.
func (c *Stripe) CaptureWithKey(ctx context.Context, id, idemKey string) (*PaymentIntent, error) {
	var pi PaymentIntent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents/"+url.PathEscape(id)+"/capture", url.Values{}, idemKey, &pi)
	return &pi, err
}

// Cancel cancels a PaymentIntent (releases a hold).
func (c *Stripe) Cancel(ctx context.Context, id string) (*PaymentIntent, error) {
	var pi PaymentIntent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents/"+url.PathEscape(id)+"/cancel",
		url.Values{"cancellation_reason": {"abandoned"}}, "agw_cancel_"+id, &pi)
	return &pi, err
}

// Refund refunds a PaymentIntent in full.
func (c *Stripe) Refund(ctx context.Context, id, reason string) error {
	return c.RefundWithKey(ctx, id, reason, "agw_re_"+id)
}

// RefundWithKey refunds a PaymentIntent in full using an explicit idempotency key
// so retries after a cached Stripe error are not stuck for 24h.
func (c *Stripe) RefundWithKey(ctx context.Context, id, reason, idemKey string) error {
	var out map[string]any
	f := url.Values{"payment_intent": {id}}
	if reason != "" {
		f.Set("reason", reason)
	}
	return c.call(ctx, http.MethodPost, "/v1/refunds", f, idemKey, &out)
}
