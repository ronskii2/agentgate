package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ronskii2/agentgate/internal/commerce"
)

const merchantSecret = "merchant_secret_1"

// merchantMock implements the generic webhook driver protocol
// (docs/drivers/webhook.md): a signed catalog GET and signed POST actions.
type merchantMock struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	orders  map[string]map[string]any
	actions []string
	badSig  int
	paid    map[string]string // order id -> payment intent id
}

func newMerchantMock(t *testing.T) *merchantMock {
	m := &merchantMock{t: t, orders: map[string]map[string]any{}, paid: map[string]string{}}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *merchantMock) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if !commerce.VerifyHMAC([]byte(merchantSecret), r.Header.Get(commerce.SignatureHeader), body, time.Now(), 5*time.Minute) {
		m.badSig++
		w.WriteHeader(401)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/catalog" {
		writeJS(w, 200, []map[string]any{{"offer_id": "lamp_1", "sku": "LAMP-1", "title": "Desk Lamp", "description": "A lamp.",
			"price_minor": 4900, "currency": "USD", "availability": "in_stock", "fulfillment_kind": "physical",
			"source_url": "https://shop.example.test/lamp", "images": []string{"https://shop.example.test/lamp.jpg"}}})
		return
	}
	var in struct {
		Action    string          `json:"action"`
		Session   json.RawMessage `json:"session"`
		SessionID string          `json:"session_id"`
		OrderID   string          `json:"order_id"`
		PI        string          `json:"payment_intent_id"`
	}
	_ = json.Unmarshal(body, &in)
	m.actions = append(m.actions, in.Action)
	var s struct {
		ID    string `json:"id"`
		Lines []struct {
			ID       string `json:"id"`
			OfferID  string `json:"offer_id"`
			Quantity int64  `json:"quantity"`
		} `json:"line_items"`
		Shipping *struct {
			Country string `json:"country"`
		} `json:"shipping_address"`
		Selected []string `json:"selected_fulfillment_options"`
	}
	_ = json.Unmarshal(in.Session, &s)
	quote := func() (map[string]any, int64) {
		var lines []map[string]any
		var sub, ship int64
		for _, l := range s.Lines {
			lines = append(lines, map[string]any{"id": l.ID, "offer_id": l.OfferID, "quantity": l.Quantity, "unit_minor": 4900,
				"total_minor": 4900 * l.Quantity, "tax_minor": 0, "available": l.OfferID == "lamp_1"})
			sub += 4900 * l.Quantity
		}
		opts := []map[string]any{}
		sel := []string{}
		if s.Shipping != nil {
			opts = append(opts, map[string]any{"id": "std", "type": "shipping", "title": "Standard", "amount_minor": 700, "tax_minor": 0})
			for _, id := range s.Selected {
				if id == "std" {
					sel = append(sel, id)
					ship = 700
				}
			}
		}
		return map[string]any{"line_items": lines, "fulfillment_options": opts, "selected_fulfillment_options": sel, "currency": "USD",
			"totals": map[string]any{"subtotal": sub, "discount": 0, "fulfillment": ship, "tax": 0, "total": sub + ship}}, sub + ship
	}
	switch in.Action {
	case "quote":
		q, _ := quote()
		writeJS(w, 200, q)
	case "find_order":
		for _, o := range m.orders {
			if o["session_id"] == in.SessionID && o["status"] != "canceled" {
				writeJS(w, 200, o)
				return
			}
		}
		w.WriteHeader(404)
	case "create_order":
		_, total := quote()
		id := fmt.Sprintf("M-%d", len(m.orders)+1)
		m.orders[id] = map[string]any{"order_id": id, "order_number": id, "status": "pending", "currency": "USD", "total_minor": total,
			"session_id": s.ID, "permalink_url": "https://shop.example.test/orders/" + id}
		writeJS(w, 201, m.orders[id])
	case "mark_paid":
		m.orders[in.OrderID]["status"] = "processing"
		m.paid[in.OrderID] = in.PI
		w.WriteHeader(204)
	case "cancel_order":
		m.orders[in.OrderID]["status"] = "canceled"
		w.WriteHeader(204)
	case "get_order":
		if o, ok := m.orders[in.OrderID]; ok {
			writeJS(w, 200, o)
			return
		}
		w.WriteHeader(404)
	default:
		w.WriteHeader(400)
	}
}

func TestGenericWebhookDriver(t *testing.T) {
	merchant := newMerchantMock(t)
	stripe := newShopMock(t) // Stripe half of the shop mock
	hooks := newHookSink(t)
	t.Setenv("MERCHANT_SECRET", merchantSecret)
	t.Setenv("STRIPE_RK", "rk_test_123")
	t.Setenv("ACP_KEYS", acpKey)
	t.Setenv("ACP_HOOK", acpHookSec)
	g := Start(t, merchant.srv.URL, fmt.Sprintf(`commerce:
  enabled: true
  protocols: ["acp"]
  merchant:
    legal_name: "Lamp Works Ltd"
    display_name: "Lamp Works"
    support_email: "help@shop.example.test"
    terms_url: "https://shop.example.test/terms"
    privacy_url: "https://shop.example.test/privacy"
    return_policy_url: "https://shop.example.test/returns"
    shipping_countries: ["US"]
  driver: "webhook"
  webhook:
    order_url: %q
    catalog_url: %q
    secret_env: "MERCHANT_SECRET"
  acp:
    allowed_keys_env: "ACP_KEYS"
    webhook_url: %q
    webhook_secret_env: "ACP_HOOK"
  stripe:
    enabled: true
    restricted_key_env: "STRIPE_RK"
    base_url: %q
    account_id: "acct_123"
`, merchant.srv.URL+"/orders", merchant.srv.URL+"/catalog", hooks.srv.URL+"/acp", stripe.URL()))
	s := &shop{t: t, g: g, m: stripe, hooks: hooks}
	if n, err := s.core().SyncCatalog(context.Background()); err != nil || n != 1 {
		t.Fatalf("catalog: %d %v", n, err)
	}
	_, cs := s.acp("POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "lamp_1"}},
		"fulfillment_details": shippingDetails()})
	id := cs["id"].(string)
	_, cs = s.acp("POST", "/checkout_sessions/"+id, newIdem(), map[string]any{
		"selected_fulfillment_options": []map[string]any{{"type": "shipping", "option_id": "std", "item_ids": []string{"li_lamp_1"}}}})
	if cs["status"] != "ready_for_payment" || totalOf(cs) != 5600 {
		t.Fatalf("quote: %v", cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	_, cs = s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] != "completed" {
		t.Fatalf("complete: %v", cs)
	}
	merchant.mu.Lock()
	if merchant.paid["M-1"] != "pi_1" || merchant.badSig != 0 || merchant.orders["M-1"]["status"] != "processing" {
		t.Fatalf("merchant state: paid=%v badSig=%d actions=%v", merchant.paid, merchant.badSig, merchant.actions)
	}
	merchant.mu.Unlock()
	if stripe.pis["pi_1"].Amount != 5600 {
		t.Fatalf("charged %d", stripe.pis["pi_1"].Amount)
	}

	// Merchant order events: signed, deduplicated by event_id.
	ev := []byte(`{"event_id":"ev_1","order_id":"M-1","status":"shipped","tracking":{"carrier":"UPS","tracking_number":"1Z999","tracking_url":"https://ups.example.test/1Z999"}}`)
	post := func(sig string) int {
		resp, _ := g.Do("POST", commerce.MerchantWebhookPath, map[string]string{commerce.SignatureHeader: sig, "Content-Type": "application/json"}, bytes.NewReader(ev))
		return resp.StatusCode
	}
	if c := post(commerce.SignHMAC([]byte("wrong"), time.Now().Unix(), ev)); c != 401 {
		t.Fatalf("bad signature: %d", c)
	}
	if c := post(commerce.SignHMAC([]byte(merchantSecret), time.Now().Add(-10*time.Minute).Unix(), ev)); c != 401 {
		t.Fatalf("stale signature: %d", c)
	}
	for i := 0; i < 2; i++ {
		if c := post(commerce.SignHMAC([]byte(merchantSecret), time.Now().Unix(), ev)); c != 200 {
			t.Fatalf("event: %d", c)
		}
	}
	if _, err := s.core().DispatchOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := hooks.all()
	if len(all) != 2 {
		t.Fatalf("webhooks: %d (order_create + one order_update expected)", len(all))
	}
	var upd map[string]any
	_ = json.Unmarshal(all[1].Body, &upd)
	data := upd["data"].(map[string]any)
	if upd["type"] != "order_update" || data["status"] != "shipped" || !strings.Contains(string(all[1].Body), "1Z999") {
		t.Fatalf("order_update: %s", all[1].Body)
	}
	validateProto(t, "acp-checkout.json#/$defs/Order", data)
}
