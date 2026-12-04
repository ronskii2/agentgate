package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ronskii2/agentgate/internal/commerce"
)

// shopMock is a minimal WooCommerce (REST v3 + Store API) and Stripe server for the
// Order-First saga tests. Prices: product 101 "Blue Mug" 12.50 USD (simple),
// product 102 "Field Guide (PDF)" 9.00 USD (virtual, downloadable),
// product 200 variable with variation 201 "T-Shirt / L" 20.00 USD. Shipping: two
// rates once an address is known. Tax: 0.
type shopMock struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	carts   map[string]*mockCart
	orders  map[int64]*mockOrder
	nextOrd int64
	// orderTotalDelta is added to created order totals (total mismatch test).
	orderTotalDelta int64
	// deleteOnPaid makes the order disappear before it is marked paid.
	deleteOnPaid bool
	// failMarkPaid makes PUT processing fail with a 500 n times.
	failMarkPaid int
	// loseCreate creates the order but answers 502 n times (lost response).
	loseCreate int

	pis       map[string]*mockPI
	piByKey   map[string]string // idempotency key -> PI id
	piCreates int
	refunds   []string
	captures  int
	cancels   []string
	stripeHdr []http.Header
	nextPI    int
}

type mockCart struct {
	items    map[int64]int64
	address  bool
	selected string
}

type mockOrder struct {
	ID            int64
	Status        string
	Total         string
	SessionID     string
	SetPaid       bool
	TransactionID string
	Meta          map[string]string
	Deleted       bool
}

type mockPI struct {
	ID     string
	Status string
	Amount int64
	Token  string
	Charge string
}

var mockPrices = map[int64]int64{101: 1250, 102: 900, 201: 2000}

// mockDigital lists virtual, downloadable products (no shipping).
var mockDigital = map[int64]bool{102: true}
var mockRates = []struct {
	ID, Name string
	Price    int64
}{{"flat_rate:1", "Flat rate", 500}, {"free_shipping:2", "Free shipping", 0}}

func newShopMock(t *testing.T) *shopMock {
	m := &shopMock{t: t, carts: map[string]*mockCart{}, orders: map[int64]*mockOrder{}, nextOrd: 1000,
		pis: map[string]*mockPI{}, piByKey: map[string]string{}}
	m.srv = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *shopMock) URL() string { return m.srv.URL }

func writeJS(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *shopMock) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := r.URL.Path
	switch {
	case strings.HasPrefix(p, "/v1/"):
		m.stripe(w, r)
	case strings.HasPrefix(p, "/wp-json/wc/store/v1/"):
		m.store(w, r, strings.TrimPrefix(p, "/wp-json/wc/store/v1"))
	case strings.HasPrefix(p, "/wp-json/wc/v3/"):
		if r.URL.Query().Get("oauth_signature") == "" {
			writeJS(w, 401, map[string]string{"code": "woocommerce_rest_cannot_view", "message": "unauthorized"})
			return
		}
		m.rest(w, r, strings.TrimPrefix(p, "/wp-json/wc/v3"))
	default:
		http.NotFound(w, r)
	}
}

// ---- Store API ----

func (m *shopMock) cartJSON(c *mockCart) map[string]any {
	var items []map[string]any
	var sub int64
	for id, q := range c.items {
		price := mockPrices[id]
		items = append(items, map[string]any{"key": fmt.Sprint(id), "id": id, "quantity": q, "name": fmt.Sprint("item ", id),
			"prices": map[string]any{"price": fmt.Sprint(price)}, "totals": map[string]any{"line_total": fmt.Sprint(price * q), "line_total_tax": "0"}})
		sub += price * q
	}
	var ship int64
	var rates []map[string]any
	needs := false
	for id := range c.items {
		needs = needs || !mockDigital[id]
	}
	if c.address && needs {
		for _, r := range mockRates {
			sel := c.selected == r.ID
			if sel {
				ship = r.Price
			}
			rates = append(rates, map[string]any{"rate_id": r.ID, "name": r.Name, "price": fmt.Sprint(r.Price), "taxes": "0", "method_id": strings.Split(r.ID, ":")[0], "selected": sel})
		}
	}
	return map[string]any{"items": items, "needs_shipping": needs,
		"shipping_rates": []map[string]any{{"package_id": 0, "shipping_rates": rates}},
		"totals": map[string]any{"total_items": fmt.Sprint(sub), "total_items_tax": "0", "total_discount": "0", "total_shipping": fmt.Sprint(ship),
			"total_shipping_tax": "0", "total_price": fmt.Sprint(sub + ship), "total_tax": "0", "currency_code": "USD", "currency_minor_unit": 2}}
}

func (m *shopMock) store(w http.ResponseWriter, r *http.Request, p string) {
	tok := r.Header.Get("Cart-Token")
	c := m.carts[tok]
	if c == nil {
		tok = fmt.Sprintf("cart_%d", len(m.carts)+1)
		c = &mockCart{items: map[int64]int64{}}
		m.carts[tok] = c
	}
	w.Header().Set("Cart-Token", tok)
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	switch p {
	case "/cart":
	case "/cart/add-item":
		id := int64(in["id"].(float64))
		if _, ok := mockPrices[id]; !ok {
			writeJS(w, 400, map[string]string{"code": "woocommerce_rest_cart_invalid_product", "message": "This product cannot be added to the cart."})
			return
		}
		c.items[id] += int64(in["quantity"].(float64))
	case "/cart/update-customer":
		_, c.address = in["shipping_address"]
	case "/cart/select-shipping-rate":
		c.selected = in["rate_id"].(string)
	default:
		http.NotFound(w, r)
		return
	}
	writeJS(w, 200, m.cartJSON(c))
}

// ---- REST v3 ----

func (m *shopMock) orderJSON(o *mockOrder) map[string]any {
	meta := []map[string]any{}
	for k, v := range o.Meta {
		meta = append(meta, map[string]any{"key": k, "value": v})
	}
	return map[string]any{"id": o.ID, "number": fmt.Sprint(o.ID), "status": o.Status, "currency": "USD", "total": o.Total, "meta_data": meta}
}

func (m *shopMock) rest(w http.ResponseWriter, r *http.Request, p string) {
	switch {
	case p == "/products" && r.Method == http.MethodGet:
		if r.URL.Query().Get("page") != "1" {
			writeJS(w, 200, []any{})
			return
		}
		writeJS(w, 200, []map[string]any{
			{"id": 101, "name": "Blue Mug", "type": "simple", "status": "publish", "permalink": "https://shop.example.test/p/mug", "description": "<p>A mug.</p>",
				"sku": "MUG-1", "price": "12.50", "purchasable": true, "stock_status": "instock", "images": []map[string]string{{"src": "https://shop.example.test/mug.jpg"}}},
			{"id": 102, "name": "Field Guide (PDF)", "type": "simple", "status": "publish", "permalink": "https://shop.example.test/p/guide", "description": "An e-book.",
				"sku": "GUIDE-PDF", "price": "9.00", "purchasable": true, "stock_status": "instock", "virtual": true, "downloadable": true},
			{"id": 200, "name": "T-Shirt", "type": "variable", "status": "publish", "permalink": "https://shop.example.test/p/tee", "description": "A tee.",
				"price": "20.00", "purchasable": true, "stock_status": "instock", "variations": []int64{201}},
		})
	case p == "/products/200/variations":
		writeJS(w, 200, []map[string]any{{"id": 201, "name": "T-Shirt - L", "status": "publish", "permalink": "https://shop.example.test/p/tee?size=L",
			"sku": "TEE-L", "price": "20.00", "purchasable": true, "stock_status": "instock", "attributes": []map[string]string{{"name": "Size", "option": "L"}}}})
	case p == "/orders" && r.Method == http.MethodPost:
		var in struct {
			LineItems []struct {
				ProductID   int64 `json:"product_id"`
				VariationID int64 `json:"variation_id"`
				Quantity    int64 `json:"quantity"`
			} `json:"line_items"`
			ShippingLines []struct {
				Total string `json:"total"`
			} `json:"shipping_lines"`
			MetaData []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"meta_data"`
			SetPaid bool `json:"set_paid"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		var total int64
		for _, l := range in.LineItems {
			id := l.ProductID
			if l.VariationID != 0 {
				id = l.VariationID
			}
			total += mockPrices[id] * l.Quantity
		}
		for _, s := range in.ShippingLines {
			v, _ := commerce.ParseDecimal(s.Total, 2)
			total += v
		}
		total += m.orderTotalDelta
		m.nextOrd++
		o := &mockOrder{ID: m.nextOrd, Status: "pending", Total: commerce.FormatDecimal(total, 2), Meta: map[string]string{}}
		for _, md := range in.MetaData {
			o.Meta[md.Key] = md.Value
		}
		o.SessionID = o.Meta[commerce.MetaSessionID]
		m.orders[o.ID] = o
		if m.loseCreate > 0 {
			m.loseCreate--
			w.WriteHeader(502)
			return
		}
		writeJS(w, 201, m.orderJSON(o))
	case p == "/orders" && r.Method == http.MethodGet:
		var out []map[string]any
		for _, o := range m.orders {
			if !o.Deleted && o.Status == r.URL.Query().Get("status") {
				out = append(out, m.orderJSON(o))
			}
		}
		writeJS(w, 200, out)
	case strings.HasPrefix(p, "/orders/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(p, "/orders/"), 10, 64)
		o := m.orders[id]
		if o == nil || o.Deleted {
			writeJS(w, 404, map[string]string{"code": "woocommerce_rest_shop_order_invalid_id", "message": "Invalid ID."})
			return
		}
		if r.Method == http.MethodPut {
			var in struct {
				Status        string `json:"status"`
				SetPaid       bool   `json:"set_paid"`
				TransactionID string `json:"transaction_id"`
				MetaData      []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"meta_data"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Status == "processing" {
				if m.deleteOnPaid {
					o.Deleted = true
					writeJS(w, 404, map[string]string{"code": "woocommerce_rest_shop_order_invalid_id", "message": "Invalid ID."})
					return
				}
				if m.failMarkPaid > 0 {
					m.failMarkPaid--
					writeJS(w, 500, map[string]string{"code": "internal", "message": "boom"})
					return
				}
			}
			if in.Status != "" {
				o.Status = in.Status
			}
			o.SetPaid = o.SetPaid || in.SetPaid
			if in.TransactionID != "" {
				o.TransactionID = in.TransactionID
			}
			for _, md := range in.MetaData {
				o.Meta[md.Key] = md.Value
			}
		}
		writeJS(w, 200, m.orderJSON(o))
	default:
		http.NotFound(w, r)
	}
}

// ---- Stripe ----

func (m *shopMock) stripe(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer rk_test_") {
		writeJS(w, 401, map[string]any{"error": map[string]string{"type": "invalid_request_error", "message": "bad key"}})
		return
	}
	m.stripeHdr = append(m.stripeHdr, r.Header.Clone())
	b, _ := io.ReadAll(r.Body)
	f, _ := url.ParseQuery(string(b))
	key := r.Header.Get("Idempotency-Key")
	p := r.URL.Path
	piJSON := func(pi *mockPI) map[string]any {
		out := map[string]any{"id": pi.ID, "object": "payment_intent", "status": pi.Status, "amount": pi.Amount, "currency": "usd"}
		if pi.Charge != "" {
			out["latest_charge"] = pi.Charge
		}
		if pi.Status == "requires_action" {
			out["next_action"] = map[string]any{"type": "redirect_to_url", "redirect_to_url": map[string]string{"url": "https://hooks.stripe.test/3ds/" + pi.ID}}
		}
		return out
	}
	switch {
	case p == "/v1/payment_intents" && r.Method == http.MethodPost:
		if id, ok := m.piByKey[key]; ok {
			writeJS(w, 200, piJSON(m.pis[id]))
			return
		}
		m.piCreates++
		m.nextPI++
		amount, _ := strconv.ParseInt(f.Get("amount"), 10, 64)
		pi := &mockPI{ID: fmt.Sprintf("pi_%d", m.nextPI), Amount: amount, Token: f.Get("payment_method_data[shared_payment_granted_token]")}
		m.pis[pi.ID] = pi
		m.piByKey[key] = pi.ID
		switch pi.Token {
		case "spt_decline":
			pi.Status = "requires_payment_method"
			writeJS(w, 402, map[string]any{"error": map[string]any{"type": "card_error", "code": "card_declined", "decline_code": "generic_decline",
				"message": "Your card was declined.", "payment_intent": piJSON(pi)}})
			return
		case "spt_3ds":
			pi.Status = "requires_action"
		case "spt_capture", "spt_capture_fail":
			pi.Status = "requires_capture"
		default:
			pi.Status, pi.Charge = "succeeded", "ch_"+pi.ID[3:]
		}
		writeJS(w, 200, piJSON(pi))
	case strings.HasSuffix(p, "/capture"):
		pi := m.pis[strings.TrimSuffix(strings.TrimPrefix(p, "/v1/payment_intents/"), "/capture")]
		m.captures++
		if pi.Token == "spt_capture_fail" {
			writeJS(w, 400, map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "charge_expired_for_capture",
				"message": "The charge has expired and cannot be captured.", "payment_intent": piJSON(pi)}})
			return
		}
		pi.Status, pi.Charge = "succeeded", "ch_"+pi.ID[3:]
		writeJS(w, 200, piJSON(pi))
	case strings.HasSuffix(p, "/cancel"):
		pi := m.pis[strings.TrimSuffix(strings.TrimPrefix(p, "/v1/payment_intents/"), "/cancel")]
		m.cancels = append(m.cancels, pi.ID)
		pi.Status = "canceled"
		writeJS(w, 200, piJSON(pi))
	case strings.HasPrefix(p, "/v1/payment_intents/") && r.Method == http.MethodGet:
		pi := m.pis[strings.TrimPrefix(p, "/v1/payment_intents/")]
		if pi == nil {
			writeJS(w, 404, map[string]any{"error": map[string]string{"type": "invalid_request_error", "code": "resource_missing"}})
			return
		}
		writeJS(w, 200, piJSON(pi))
	case p == "/v1/refunds":
		m.refunds = append(m.refunds, f.Get("payment_intent"))
		writeJS(w, 200, map[string]any{"id": "re_1", "status": "succeeded"})
	default:
		http.NotFound(w, r)
	}
}

// completePI simulates a buyer finishing 3DS in the browser.
func (m *shopMock) completePI(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pi := m.pis[id]
	pi.Status, pi.Charge = "succeeded", "ch_"+pi.ID[3:]
}

func (m *shopMock) order(id int64) mockOrder {
	m.mu.Lock()
	defer m.mu.Unlock()
	return *m.orders[id]
}

func (m *shopMock) orderCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.orders)
}

// wooSign returns the X-WC-Webhook-Signature of body.
func wooSign(secret string, body []byte) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write(body)
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// hookSink records platform webhooks.
type hookSink struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []hookReq
	// fail makes the next n deliveries answer 500 (not recorded).
	fail int
}

type hookReq struct {
	Header http.Header
	Body   []byte
	Path   string
	Host   string
}

func newHookSink(t *testing.T) *hookSink {
	h := &hookSink{}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		if h.fail > 0 {
			h.fail--
			h.mu.Unlock()
			w.WriteHeader(500)
			return
		}
		h.reqs = append(h.reqs, hookReq{r.Header.Clone(), b, r.URL.Path, r.Host})
		h.mu.Unlock()
		writeJS(w, 200, map[string]bool{"received": true})
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hookSink) all() []hookReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]hookReq(nil), h.reqs...)
}

func (h *hookSink) failNext(n int) {
	h.mu.Lock()
	h.fail = n
	h.mu.Unlock()
}
