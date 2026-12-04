package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/store"
)

// startJSONLDShop runs a stateless json_ld store: an origin with a sitemap and a
// product page with schema.org markup, content layer, ACP + UCP and extra site YAML.
func startJSONLDShop(t *testing.T, extra string) *Gateway {
	t.Helper()
	o := NewOrigin(t)
	o.Handlers["/sitemap.xml"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
<url><loc>https://shop.example.test/</loc></url>
<url><loc>https://shop.example.test/products/lamp</loc></url></urlset>`)
	}
	o.Handlers["/products/lamp"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><title>Desk Lamp</title>
<script type="application/ld+json">{"@context":"https://schema.org","@type":"Product","name":"Desk Lamp","sku":"LAMP-1",
"description":"A warm desk lamp for late reading sessions.","image":"https://shop.example.test/lamp.jpg",
"offers":{"@type":"Offer","price":"49.00","priceCurrency":"USD","availability":"https://schema.org/InStock"}}</script></head>
<body><main><h1>Desk Lamp</h1><p>A warm desk lamp for late reading sessions, with a dimmer and a long cable.</p></main></body></html>`)
	}
	t.Setenv("ACP_KEYS", acpKey)
	g := Start(t, o.URL, `content:
  enabled: true
identity:
  ucp_signing_key_file: "{{DATA}}/keys/ucp.pem"
commerce:
  enabled: true
  protocols: ["acp", "ucp"]
  currency: "USD"
  merchant:
    legal_name: "Lamp Works Ltd"
    display_name: "Lamp Works"
    support_email: "help@shop.example.test"
    terms_url: "https://shop.example.test/terms"
    privacy_url: "https://shop.example.test/privacy"
    return_policy_url: "https://shop.example.test/returns"
    shipping_countries: ["US"]
  driver: "json_ld"
  acp:
    allowed_keys_env: "ACP_KEYS"
`+extra)
	g.Sync()
	return g
}

// The json_ld driver is stateless (SPEC §5.5): offers come from schema.org markup
// on public pages, checkout ends with a hand-off to the product page, and UCP
// calls need no signature.
func TestJSONLDDriverHandoff(t *testing.T) {
	g := startJSONLDShop(t, "")
	s := &shop{t: t, g: g}
	if n, err := s.core().SyncCatalog(context.Background()); err != nil || n != 1 {
		t.Fatalf("catalog from JSON-LD: %d %v", n, err)
	}
	_, cs := s.acp("POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "sku_LAMP-1"}}})
	if cs["id"] == nil || totalOf(cs) != 4900 {
		t.Fatalf("create: %v", cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	id := cs["id"].(string)
	_, cs = s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] != "requires_escalation" || cs["continue_url"] != "https://shop.example.test/products/lamp" {
		t.Fatalf("hand-off: %v", cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	// UCP without a signature: allowed for the stateless driver.
	r, co := s.ucp("POST", "/checkout-sessions", newIdem(), map[string]any{"line_items": []map[string]any{{"item": map[string]any{"id": "sku_LAMP-1"}, "quantity": 1}}}, false)
	if r.StatusCode != 201 || co["continue_url"] != "https://shop.example.test/products/lamp" {
		t.Fatalf("unsigned UCP create on json_ld: %d %v", r.StatusCode, co)
	}
	validateProto(t, "https://ucp.dev/schemas/shopping/checkout.json", co)
}

// The digital driver keeps stock locally with stock_reservations (SPEC §4.5).
func TestDigitalDriverReservations(t *testing.T) {
	stripe := newShopMock(t)
	t.Setenv("STRIPE_RK", "rk_test_123")
	t.Setenv("ACP_KEYS", "other_key,"+acpKey)
	g := StartWith(t, stripe.URL(), fmt.Sprintf(`commerce:
  enabled: true
  protocols: ["acp"]
  merchant:
    legal_name: "Guides Ltd"
    display_name: "Guides"
    support_email: "help@shop.example.test"
    terms_url: "https://shop.example.test/terms"
    privacy_url: "https://shop.example.test/privacy"
    return_policy_url: "https://shop.example.test/returns"
    shipping_countries: ["US"]
  driver: "digital"
  digital:
    catalog_file: "{{DATA}}/catalog.json"
    delivery_url_template: "https://shop.example.test/download/{order_id}/{offer_id}"
  acp:
    allowed_keys_env: "ACP_KEYS"
  stripe:
    enabled: true
    restricted_key_env: "STRIPE_RK"
    base_url: %q
    account_id: "acct_123"`, stripe.URL()), func(dir string) {
		cat := `[{"offer_id":"guide_1","title":"Field Guide","description":"A PDF guide.","price_minor":500,"currency":"USD",
"availability":"in_stock","stock_qty":1,"source_url":"https://shop.example.test/guide"}]`
		if err := os.WriteFile(filepath.Join(dir, "catalog.json"), []byte(cat), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	s := &shop{t: t, g: g, m: stripe}
	if n, err := s.core().SyncCatalog(context.Background()); err != nil || n != 1 {
		t.Fatalf("catalog: %d %v", n, err)
	}
	create := func(key string) map[string]any {
		_, cs := s.acpAs(key, "POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd",
			"line_items": []map[string]any{{"id": "guide_1"}}, "buyer": map[string]any{"email": "buyer@example.test"}})
		return cs
	}
	a := create(acpKey)
	if a["status"] != "ready_for_payment" {
		t.Fatalf("first session: %v", a)
	}
	b := create("other_key")
	if b["status"] != "not_ready_for_payment" || !hasMessage(b, "out_of_stock") {
		t.Fatalf("the only copy is reserved by the first session: %v", b)
	}
	// Canceling the first session releases its reservation.
	if r, _ := s.acp("POST", "/checkout_sessions/"+a["id"].(string)+"/cancel", newIdem(), nil); r.StatusCode != 200 {
		t.Fatalf("cancel: %d", r.StatusCode)
	}
	bid := b["id"].(string)
	_, b = s.acpAs("other_key", "POST", "/checkout_sessions/"+bid, newIdem(), map[string]any{"buyer": map[string]any{"email": "buyer@example.test"}})
	if b["status"] != "ready_for_payment" {
		t.Fatalf("after release: %v", b)
	}
	_, b = s.acpAs("other_key", "POST", "/checkout_sessions/"+bid+"/complete", newIdem(), spt("spt_ok"))
	if b["status"] != "completed" {
		t.Fatalf("complete: %v", b)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSessionWithOrder", b)
	ord, sess := s.core().OrderByID(context.Background(), b["order"].(map[string]any)["id"].(string))
	if ord == nil {
		t.Fatal("order not stored")
	}
	// The ACP Order (order webhooks) carries the digital delivery link.
	ob, _ := json.Marshal(s.core().ACPOrder(sess, ord))
	if !strings.Contains(string(ob), "https://shop.example.test/download/"+ord.OrderID+"/guide_1") {
		t.Fatalf("delivery link: %s", ob)
	}
	var acpOrd map[string]any
	_ = json.Unmarshal(ob, &acpOrd)
	validateProto(t, "acp-checkout.json#/$defs/Order", acpOrd)
	// The public order page shows no delivery link (no capability in a URL anyone can guess).
	if _, page := g.Get(urlPath(t, b["order"].(map[string]any)["permalink_url"].(string)), nil); strings.Contains(page, "/download/") {
		t.Fatal("order page leaks the delivery link")
	}
	// Sold out now, also after reservations expire.
	restore := commerceNow(t, 20*time.Minute)
	defer restore()
	g.Site().RunWorkers(context.Background())
	if c := create(acpKey); c["status"] != "not_ready_for_payment" || !hasMessage(c, "out_of_stock") {
		t.Fatalf("sold out: %v", c)
	}
	var active int
	_ = g.Site().DB.QueryRow(`SELECT count(*) FROM stock_reservations WHERE status = 'active' AND checkout_session_id = ?`, a["id"]).Scan(&active)
	if active != 0 {
		t.Fatal("canceled session still holds a reservation")
	}
	_ = commerce.KindDigital
}

// commerceNow moves store.Now forward by d and returns the restore function.
func commerceNow(t *testing.T, d time.Duration) func() {
	t.Helper()
	orig := store.Now
	store.Now = func() int64 { return orig() + int64(d/time.Second) }
	return func() { store.Now = orig }
}
