package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	x402 "github.com/x402-foundation/x402/go/v2"
	x402mcp "github.com/x402-foundation/x402/go/v2/mcp"
	evmclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	evmsigners "github.com/x402-foundation/x402/go/v2/signers/evm"

	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/httpsig"
	"github.com/ronskii2/agentgate/internal/pay402"
	"github.com/ronskii2/agentgate/internal/store"
)

const (
	acpKey      = "acp_platform_key_1"
	feedToken   = "feed_token_1"
	acpHookSec  = "acp_hook_secret"
	wooHookSec  = "woo_hook_secret"
	testAddress = "1234 Chat Road"
)

type shop struct {
	t     *testing.T
	g     *Gateway
	m     *shopMock
	hooks *hookSink
	plat  *commerce.Signer // UCP platform key (trusted_platform_keys)
}

// startShop runs a WooCommerce + Stripe store with ACP, UCP and MCP enabled.
func startShop(t *testing.T, commerceExtra string) *shop {
	t.Helper()
	return startShopWith(t, commerceExtra, false)
}

func startShopWith(t *testing.T, commerceExtra string, manualCapture bool) *shop {
	t.Helper()
	return startShopFull(t, commerceExtra, manualCapture, "")
}

// startShopFull also takes extra top-level site YAML (e.g. an x402 section).
func startShopFull(t *testing.T, commerceExtra string, manualCapture bool, siteExtra string) *shop {
	t.Helper()
	m := newShopMock(t)
	hooks := newHookSink(t)
	t.Setenv("WC_KEY", "ck_test")
	t.Setenv("WC_SECRET", "cs_test")
	t.Setenv("WC_HOOK", wooHookSec)
	t.Setenv("STRIPE_RK", "rk_test_123")
	t.Setenv("ACP_KEYS", "other_key, "+acpKey)
	t.Setenv("FEED_TOKEN", feedToken)
	t.Setenv("ACP_HOOK", acpHookSec)

	pk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	plat := &commerce.Signer{Key: pk, Kid: "platform-2026"}
	jwk := plat.PublicJWK()
	jwkJSON, _ := json.Marshal(jwk)

	site := fmt.Sprintf(`identity:
  ucp_signing_key_file: "{{DATA}}/keys/ucp.pem"
mcp:
  enabled: true
  path: "/mcp"
commerce:
  enabled: true
  protocols: ["acp", "ucp", "mcp"]
  max_open_sessions_per_actor: 5
  merchant:
    legal_name: "Example Goods LLC"
    display_name: "Example Goods"
    support_email: "support@shop.example.test"
    terms_url: "https://shop.example.test/terms"
    privacy_url: "https://shop.example.test/privacy"
    return_policy_url: "https://shop.example.test/returns"
    return_window_days: 30
    shipping_countries: ["US", "DE"]
  driver: "woocommerce"
  woocommerce:
    base_url: %q
    consumer_key_env: "WC_KEY"
    consumer_secret_env: "WC_SECRET"
    webhook_secret_env: "WC_HOOK"
  acp:
    allowed_keys_env: "ACP_KEYS"
    feed_read_token_env: "FEED_TOKEN"
    webhook_url: %q
    webhook_secret_env: "ACP_HOOK"
  ucp:
    trusted_platform_keys: [%q]
  stripe:
    enabled: true
    restricted_key_env: "STRIPE_RK"
    base_url: %q
    account_id: "acct_123"
    manual_capture: %v
%s
%s`, m.URL(), hooks.srv.URL+"/acp", string(jwkJSON), m.URL(), manualCapture, indent(commerceExtra, "  "), siteExtra)
	g := Start(t, m.URL(), site)
	s := &shop{t: t, g: g, m: m, hooks: hooks, plat: plat}
	if n, err := s.core().SyncCatalog(context.Background()); err != nil || n != 3 {
		t.Fatalf("catalog sync: %d offers, %v", n, err)
	}
	return s
}

func (s *shop) core() *commerce.Core { return commerce.For(s.g.Site()) }

func (s *shop) acp(method, path, idem string, body any) (*http.Response, map[string]any) {
	s.t.Helper()
	return s.acpAs(acpKey, method, path, idem, body)
}

func (s *shop) acpAs(key, method, path, idem string, body any) (*http.Response, map[string]any) {
	s.t.Helper()
	hdr := map[string]string{"Authorization": "Bearer " + key, "API-Version": commerce.ACPVersion, "Content-Type": "application/json"}
	if idem != "" {
		hdr["Idempotency-Key"] = idem
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	resp, raw := s.g.Do(method, "/acp"+path, hdr, rd)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return resp, out
}

var idemN int
var idemMu sync.Mutex

func newIdem() string {
	idemMu.Lock()
	defer idemMu.Unlock()
	idemN++
	return fmt.Sprintf("idem-%d-%d", time.Now().UnixNano(), idemN)
}

func shippingDetails() map[string]any {
	return map[string]any{"name": "Jane Doe", "email": "jane@example.test", "phone_number": "15551234567",
		"address": map[string]any{"name": "Jane Doe", "line_one": testAddress, "city": "San Francisco", "state": "CA", "country": "US", "postal_code": "94131"}}
}

// readyACPSession creates a session for 2 mugs, adds the address and selects flat rate.
func (s *shop) readyACPSession() string {
	s.t.Helper()
	resp, cs := s.acp("POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd",
		"line_items": []map[string]any{{"id": "wc_101_0", "quantity": 2}}, "capabilities": map[string]any{"interventions": map[string]any{"supported": []string{}}}})
	if resp.StatusCode != 201 {
		s.t.Fatalf("create: %d %v", resp.StatusCode, cs)
	}
	id := cs["id"].(string)
	resp, cs = s.acp("POST", "/checkout_sessions/"+id, newIdem(), map[string]any{"fulfillment_details": shippingDetails(),
		"selected_fulfillment_options": []map[string]any{{"type": "shipping", "option_id": "flat_rate:1", "item_ids": []string{"wc_101_0"}}}})
	if resp.StatusCode != 200 || cs["status"] != "ready_for_payment" {
		s.t.Fatalf("update: %d %v", resp.StatusCode, cs)
	}
	return id
}

func spt(token string) map[string]any {
	return map[string]any{"payment_data": map[string]any{"handler_id": "card_tokenized",
		"instrument": map[string]any{"type": "card", "credential": map[string]any{"type": "spt", "token": token}}}}
}

func totalOf(cs map[string]any) float64 {
	for _, t := range cs["totals"].([]any) {
		m := t.(map[string]any)
		if m["type"] == "total" {
			switch v := m["amount"].(type) {
			case float64:
				return v
			case json.Number:
				f, _ := v.Float64()
				return f
			}
		}
	}
	return -1
}

func hasMessage(cs map[string]any, code string) bool {
	msgs, _ := cs["messages"].([]any)
	for _, m := range msgs {
		if m.(map[string]any)["code"] == code {
			return true
		}
	}
	return false
}

// ---- frozen-schema validation (P3.28) ----

var (
	protoSchemaOnce sync.Once
	protoComp       *jsonschema.Compiler
	protoErr        error
)

func specsDir() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "testdata", "specs", "upstream")
}

func loadProtoSchemas() {
	protoComp = jsonschema.NewCompiler()
	add := func(id, path string) {
		b, err := os.ReadFile(path)
		if err != nil {
			protoErr = err
			return
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			protoErr = fmt.Errorf("%s: %w", path, err)
			return
		}
		if err := protoComp.AddResource(id, doc); err != nil {
			protoErr = err
		}
	}
	acp := filepath.Join(specsDir(), "acp", "spec", "2026-04-17", "json-schema")
	add("acp-checkout.json", filepath.Join(acp, "schema.agentic_checkout.json"))
	add("acp-feed.json", filepath.Join(acp, "schema.feed.json"))
	// UCP schemas reference each other by their https://ucp.dev/schemas/... $id.
	root := filepath.Join(specsDir(), "ucp", "source", "schemas")
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".json") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		add("https://ucp.dev/schemas/"+filepath.ToSlash(rel), p)
		return nil
	})
}

// validateProto validates v against a frozen schema location, e.g.
// "acp-checkout.json#/$defs/CheckoutSession" or
// "https://ucp.dev/schemas/shopping/checkout.json".
func validateProto(t *testing.T, loc string, v any) {
	t.Helper()
	protoSchemaOnce.Do(loadProtoSchemas)
	if protoErr != nil {
		t.Fatal(protoErr)
	}
	sch, err := protoComp.Compile(loc)
	if err != nil {
		t.Fatalf("compile %s: %v", loc, err)
	}
	b, _ := json.Marshal(v)
	inst, _ := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("response does not match frozen schema %s: %v\n%s", loc, err, b)
	}
}

// ---- tests ----

func TestACPAuthVersionAndIdempotency(t *testing.T) {
	s := startShop(t, "")
	body := map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_101_0"}}}
	b, _ := json.Marshal(body)
	resp, _ := s.g.Do("POST", "/acp/checkout_sessions", map[string]string{"API-Version": commerce.ACPVersion, "Idempotency-Key": "k"}, bytes.NewReader(b))
	if resp.StatusCode != 401 {
		t.Fatalf("anonymous ACP call: %d, want 401", resp.StatusCode)
	}
	resp, _ = s.g.Do("POST", "/acp/checkout_sessions", map[string]string{"Authorization": "Bearer wrong", "API-Version": commerce.ACPVersion, "Idempotency-Key": "k"}, bytes.NewReader(b))
	if resp.StatusCode != 401 {
		t.Fatalf("wrong key: %d", resp.StatusCode)
	}
	resp, raw := s.g.Do("POST", "/acp/checkout_sessions", map[string]string{"Authorization": "Bearer " + acpKey, "Idempotency-Key": "k"}, bytes.NewReader(b))
	if resp.StatusCode != 400 || !strings.Contains(raw, "missing_api_version") || !strings.Contains(raw, commerce.ACPVersion) {
		t.Fatalf("missing API-Version: %d %s", resp.StatusCode, raw)
	}
	var e map[string]any
	_ = json.Unmarshal([]byte(raw), &e)
	validateProto(t, "acp-checkout.json#/$defs/Error", e)
	resp, err := s.acp("POST", "/checkout_sessions", "", body)
	if resp.StatusCode != 400 || err["code"] != "idempotency_key_required" {
		t.Fatalf("missing Idempotency-Key: %d %v", resp.StatusCode, err)
	}
	key := newIdem()
	r1, cs1 := s.acp("POST", "/checkout_sessions", key, body)
	if r1.StatusCode != 201 {
		t.Fatalf("create: %d %v", r1.StatusCode, cs1)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs1)
	if cs1["status"] != "not_ready_for_payment" || !hasMessage(cs1, "missing") {
		t.Fatalf("a session without address/email must not be ready: %v", cs1)
	}
	// Same key, semantically equal body (different key order and whitespace).
	b2 := []byte(`{ "line_items": [ {"id": "wc_101_0"} ], "currency": "usd" }`)
	resp, raw = s.g.Do("POST", "/acp/checkout_sessions", map[string]string{"Authorization": "Bearer " + acpKey, "API-Version": commerce.ACPVersion,
		"Idempotency-Key": key, "Content-Type": "application/json"}, bytes.NewReader(b2))
	if resp.StatusCode != 201 || resp.Header.Get("Idempotent-Replayed") != "true" || !strings.Contains(raw, cs1["id"].(string)) {
		t.Fatalf("replay: %d %q %s", resp.StatusCode, resp.Header.Get("Idempotent-Replayed"), raw)
	}
	r3, e3 := s.acp("POST", "/checkout_sessions", key, map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_200_201"}}})
	if r3.StatusCode != 422 || e3["code"] != "idempotency_conflict" {
		t.Fatalf("conflict: %d %v", r3.StatusCode, e3)
	}
	// Unknown item.
	r4, e4 := s.acp("POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "nope"}}})
	if r4.StatusCode != 400 || e4["code"] != "invalid_item_id" {
		t.Fatalf("unknown item: %d %v", r4.StatusCode, e4)
	}
	// Discovery.
	resp, raw = s.g.Get("/.well-known/acp.json", nil)
	var disc map[string]any
	_ = json.Unmarshal([]byte(raw), &disc)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "max-age=3600") {
		t.Fatalf("discovery: %d %s", resp.StatusCode, raw)
	}
	validateProto(t, "acp-checkout.json#/$defs/DiscoveryResponse", disc)
}

func TestACPCheckoutWooStripe(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	r, cs := s.acp("GET", "/checkout_sessions/"+id, "", nil)
	if r.StatusCode != 200 || totalOf(cs) != 2*1250+500 {
		t.Fatalf("get: %d total %v", r.StatusCode, totalOf(cs))
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	r, done := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if r.StatusCode != 200 || done["status"] != "completed" {
		t.Fatalf("complete: %d %v", r.StatusCode, done)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSessionWithOrder", done)
	order := done["order"].(map[string]any)
	if !strings.Contains(order["permalink_url"].(string), "/_agentgate/orders/ord_") {
		t.Fatalf("permalink: %v", order)
	}
	// WooCommerce: one order, paid, with the Stripe charge (SPEC §5.5 step 4).
	if s.m.orderCount() != 1 {
		t.Fatalf("woo orders: %d", s.m.orderCount())
	}
	o := s.m.order(1001)
	if o.Status != "processing" || !o.SetPaid || o.TransactionID != "ch_1" || o.Meta["_stripe_intent_id"] != "pi_1" ||
		o.Meta["_stripe_charge_captured"] != "yes" || o.SessionID != id || o.Total != "30.00" {
		t.Fatalf("woo order: %+v", o)
	}
	// Stripe: restricted key, pinned version, agw_pi_{session} key, amount = total.
	h := s.m.stripeHdr[0]
	if h.Get("Idempotency-Key") != "agw_pi_"+id || h.Get("Stripe-Version") != "2026-09-30.preview" {
		t.Fatalf("stripe headers: %v", h)
	}
	if s.m.pis["pi_1"].Amount != 3000 || s.m.pis["pi_1"].Token != "spt_ok" {
		t.Fatalf("payment intent: %+v", s.m.pis["pi_1"])
	}
	// Completing again returns the completed session without a new charge.
	r, again := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if r.StatusCode != 200 || again["status"] != "completed" || s.m.piCreates != 1 {
		t.Fatalf("second complete: %d %v creates=%d", r.StatusCode, again["status"], s.m.piCreates)
	}
	// Cancel after completion: 405.
	r, e := s.acp("POST", "/checkout_sessions/"+id+"/cancel", newIdem(), nil)
	if r.StatusCode != 405 {
		t.Fatalf("cancel completed: %d %v", r.StatusCode, e)
	}
	// Order webhook (order_create) with a valid Merchant-Signature.
	if _, err := s.core().DispatchOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	hooks := s.hooks.all()
	if len(hooks) != 1 {
		t.Fatalf("webhooks: %d", len(hooks))
	}
	wh := hooks[0]
	if !commerce.VerifyHMAC([]byte(acpHookSec), wh.Header.Get("Merchant-Signature"), wh.Body, time.Now(), 5*time.Minute) {
		t.Fatalf("bad Merchant-Signature %q", wh.Header.Get("Merchant-Signature"))
	}
	var ev map[string]any
	_ = json.Unmarshal(wh.Body, &ev)
	if ev["type"] != "order_create" {
		t.Fatalf("event: %v", ev["type"])
	}
	validateProto(t, "acp-checkout.json#/$defs/Order", ev["data"])
	// Order permalink page.
	resp, page := s.g.Get(urlPath(t, order["permalink_url"].(string)), nil)
	if resp.StatusCode != 200 || !strings.Contains(page, "Blue Mug") || strings.Contains(page, testAddress) {
		t.Fatalf("order page: %d %s", resp.StatusCode, page)
	}
	// WooCommerce marks the order completed (shipped) → order_update.
	body := []byte(`{"id":1001,"status":"completed","currency":"USD","refunds":[]}`)
	hdr := map[string]string{"X-WC-Webhook-Signature": "bad", "X-WC-Webhook-Delivery-ID": "d1", "Content-Type": "application/json"}
	resp, _ = s.g.Do("POST", commerce.WooWebhookPath, hdr, bytes.NewReader(body))
	if resp.StatusCode != 401 {
		t.Fatalf("unsigned woo webhook: %d", resp.StatusCode)
	}
	hdr["X-WC-Webhook-Signature"] = wooSign(wooHookSec, body)
	for i := 0; i < 2; i++ { // the second delivery is a duplicate
		resp, _ = s.g.Do("POST", commerce.WooWebhookPath, hdr, bytes.NewReader(body))
		if resp.StatusCode != 200 {
			t.Fatalf("woo webhook: %d", resp.StatusCode)
		}
	}
	// Refund in WooCommerce → order_update with an adjustment.
	body = []byte(`{"id":1001,"status":"completed","currency":"USD","refunds":[{"id":7,"total":"-5.00"}]}`)
	hdr["X-WC-Webhook-Signature"], hdr["X-WC-Webhook-Delivery-ID"] = wooSign(wooHookSec, body), "d2"
	s.g.Do("POST", commerce.WooWebhookPath, hdr, bytes.NewReader(body))
	if _, err := s.core().DispatchOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	hooks = s.hooks.all()
	if len(hooks) != 3 {
		t.Fatalf("webhooks after updates: %d", len(hooks))
	}
	var last map[string]any
	_ = json.Unmarshal(hooks[2].Body, &last)
	data := last["data"].(map[string]any)
	if last["type"] != "order_update" || data["status"] != "shipped" || len(data["adjustments"].([]any)) != 1 {
		t.Fatalf("refund update: %s", hooks[2].Body)
	}
	validateProto(t, "acp-checkout.json#/$defs/Order", data)
}

func TestACPFeedExport(t *testing.T) {
	s := startShop(t, "")
	resp, _ := s.g.Get("/_agentgate/feeds/acp.ndjson.gz", nil)
	if resp.StatusCode != 401 {
		t.Fatalf("feed without token: %d", resp.StatusCode)
	}
	resp, raw := s.g.Get("/_agentgate/feeds/acp.ndjson.gz", map[string]string{"Authorization": "Bearer " + feedToken})
	if resp.StatusCode != 200 || resp.Header.Get("ETag") == "" || commerce.ContentDigest([]byte(raw)) != resp.Header.Get("Content-Digest") {
		t.Fatalf("feed: %d %v", resp.StatusCode, resp.Header)
	}
	zr, err := gzip.NewReader(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	lines, _ := io.ReadAll(zr)
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(string(lines)), "\n") {
		var p map[string]any
		if err := json.Unmarshal([]byte(l), &p); err != nil {
			t.Fatal(err)
		}
		validateProto(t, "acp-feed.json#/$defs/Product", p)
		n++
		v := p["variants"].([]any)[0].(map[string]any)
		if v["seller"].(map[string]any)["name"] != "Example Goods" {
			t.Fatalf("seller: %v", v["seller"])
		}
	}
	if n != 3 {
		t.Fatalf("feed products: %d", n)
	}
	resp, _ = s.g.Get("/_agentgate/feeds/acp.ndjson.gz", map[string]string{"Authorization": "Bearer " + feedToken, "If-None-Match": resp.Header.Get("ETag")})
	if resp.StatusCode != 304 {
		t.Fatalf("conditional feed: %d", resp.StatusCode)
	}
}

func TestSagaDeclineThenRetry(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	r, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_decline"))
	if r.StatusCode != 200 || cs["status"] != "ready_for_payment" || !hasMessage(cs, "payment_declined") {
		t.Fatalf("decline: %d %v", r.StatusCode, cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	if o := s.m.order(1001); o.Status != "cancelled" {
		t.Fatalf("declined order must be cancelled: %+v", o)
	}
	r, cs = s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if r.StatusCode != 200 || cs["status"] != "completed" {
		t.Fatalf("retry: %d %v", r.StatusCode, cs)
	}
	if k := s.m.stripeHdr[len(s.m.stripeHdr)-1].Get("Idempotency-Key"); k != "agw_pi_"+id+"_2" {
		t.Fatalf("second attempt key %q", k)
	}
	if o := s.m.order(1002); o.Status != "processing" || o.TransactionID != "ch_2" {
		t.Fatalf("retry order: %+v", o)
	}
}

func TestSagaTotalMismatchCancelsBeforePayment(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	s.m.mu.Lock()
	s.m.orderTotalDelta = 1 // one minor unit
	s.m.mu.Unlock()
	r, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if r.StatusCode != 200 || cs["status"] == "completed" || !hasMessage(cs, "price_change") {
		t.Fatalf("mismatch: %d %v", r.StatusCode, cs)
	}
	if s.m.piCreates != 0 {
		t.Fatalf("Stripe must not be called on a total mismatch (%d calls)", s.m.piCreates)
	}
	if o := s.m.order(1001); o.Status != "cancelled" {
		t.Fatalf("mismatched order must be cancelled: %+v", o)
	}
}

func TestSaga3DSEscalationAndReconciler(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	r, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_3ds"))
	if r.StatusCode != 200 || cs["status"] != "requires_escalation" || !strings.HasPrefix(cs["continue_url"].(string), "https://hooks.stripe.test/3ds/") {
		t.Fatalf("3DS: %d %v", r.StatusCode, cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	if o := s.m.order(1001); o.Status != "pending" {
		t.Fatalf("the pending order must be kept during 3DS: %+v", o)
	}
	// The buyer passes 3DS in the browser; saga_reconciler finishes the order.
	s.m.completePI("pi_1")
	s.g.Site().RunWorkers(context.Background())
	_, cs = s.acp("GET", "/checkout_sessions/"+id, "", nil)
	if cs["status"] != "completed" {
		t.Fatalf("after reconcile: %v", cs)
	}
	if o := s.m.order(1001); o.Status != "processing" || o.TransactionID != "ch_1" {
		t.Fatalf("reconciled order: %+v", o)
	}
}

func TestSagaManualCapture(t *testing.T) {
	s := startShopWith(t, "", true)
	id := s.readyACPSession()
	_, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_capture"))
	if cs["status"] != "completed" || s.m.captures != 1 {
		t.Fatalf("capture: %v captures=%d", cs, s.m.captures)
	}
}

func TestSagaDeletedOrderIsRefunded(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	s.m.mu.Lock()
	s.m.deleteOnPaid = true
	s.m.mu.Unlock()
	_, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] != "canceled" || len(s.m.refunds) != 1 || s.m.refunds[0] != "pi_1" {
		t.Fatalf("deleted order: %v refunds=%v", cs["status"], s.m.refunds)
	}
}

func TestSagaCrashRecovery(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	s.m.mu.Lock()
	s.m.failMarkPaid = 1
	s.m.mu.Unlock()
	_, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] != "complete_in_progress" {
		t.Fatalf("stalled saga: %v", cs)
	}
	// The lease is still held: the reconciler leaves the session alone.
	s.g.Site().RunWorkers(context.Background())
	if _, cs = s.acp("GET", "/checkout_sessions/"+id, "", nil); cs["status"] != "complete_in_progress" {
		t.Fatalf("reconciler ran under a live lease: %v", cs["status"])
	}
	restore := store.Now
	store.Now = func() int64 { return restore() + 300 }
	defer func() { store.Now = restore }()
	s.g.Site().RunWorkers(context.Background())
	_, cs = s.acp("GET", "/checkout_sessions/"+id, "", nil)
	if cs["status"] != "completed" || s.m.piCreates != 1 || s.m.orderCount() != 1 {
		t.Fatalf("recovered: %v creates=%d orders=%d", cs["status"], s.m.piCreates, s.m.orderCount())
	}
}

func TestSessionQuotaAndIdleExpiry(t *testing.T) {
	s := startShop(t, "")
	body := map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_101_0"}}}
	var first string
	for i := 0; i < 5; i++ {
		r, cs := s.acp("POST", "/checkout_sessions", newIdem(), body)
		if r.StatusCode != 201 {
			t.Fatalf("session %d: %d", i, r.StatusCode)
		}
		if first == "" {
			first = cs["id"].(string)
		}
	}
	r, e := s.acp("POST", "/checkout_sessions", newIdem(), body)
	if r.StatusCode != 429 || e["code"] != "rate_limited" || r.Header.Get("Retry-After") == "" {
		t.Fatalf("quota: %d %v", r.StatusCode, e)
	}
	restore := store.Now
	store.Now = func() int64 { return restore() + 16*60 }
	defer func() { store.Now = restore }()
	s.g.Site().RunWorkers(context.Background())
	_, cs := s.acp("GET", "/checkout_sessions/"+first, "", nil)
	if cs["status"] != "expired" {
		t.Fatalf("idle session: %v", cs["status"])
	}
	if r, _ := s.acp("POST", "/checkout_sessions", newIdem(), body); r.StatusCode != 201 {
		t.Fatalf("quota after expiry: %d", r.StatusCode)
	}
}

// ---- UCP ----

func (s *shop) ucp(method, path, idem string, body any, sign bool) (*http.Response, map[string]any) {
	s.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, "http://"+s.g.Host+"/ucp/v1"+path, bytes.NewReader(b))
	req.Header.Set("UCP-Agent", `profile="https://platform.example.test/profile"`)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if idem != "" {
		req.Header.Set("Idempotency-Key", idem)
	}
	if sign {
		if err := s.plat.SignRequest(req, nilIfEmpty(b)); err != nil {
			s.t.Fatal(err)
		}
	}
	req.URL.Host = s.g.Addr
	req.Host = s.g.Host
	resp, err := s.g.Client.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp, out
}

func nilIfEmpty(b []byte) []byte {
	if len(b) == 0 {
		return nil
	}
	return b
}

func TestUCPSignedCheckout(t *testing.T) {
	// The platform's webhook URL is written to the session below and points at a
	// loopback sink; production refuses such targets (netguard).
	old := commerce.NewWebhookClient
	commerce.NewWebhookClient = func() *http.Client { return &http.Client{Timeout: 5 * time.Second} }
	t.Cleanup(func() { commerce.NewWebhookClient = old })
	s := startShop(t, "")
	// Profile and JWKS with the business ES256 key.
	resp, raw := s.g.Get("/.well-known/ucp", nil)
	var prof map[string]any
	_ = json.Unmarshal([]byte(raw), &prof)
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "public") {
		t.Fatalf("profile: %d", resp.StatusCode)
	}
	validateProto(t, "https://ucp.dev/schemas/profile.json", prof)
	keys := prof["keys"].([]any)
	if len(keys) != 1 || keys[0].(map[string]any)["alg"] != "ES256" {
		t.Fatalf("profile keys: %v", keys)
	}
	_, jwks := s.g.Get("/.well-known/jwks.json", nil)
	if !strings.Contains(jwks, keys[0].(map[string]any)["kid"].(string)) {
		t.Fatalf("jwks: %s", jwks)
	}
	create := map[string]any{"line_items": []map[string]any{{"item": map[string]any{"id": "wc_101_0"}, "quantity": 1}},
		"buyer": map[string]any{"email": "jane@example.test", "first_name": "Jane", "last_name": "Doe"}}
	if r, e := s.ucp("POST", "/checkout-sessions", newIdem(), create, false); r.StatusCode != 401 || e["code"] != "signature_missing" {
		t.Fatalf("unsigned: %d %v", r.StatusCode, e)
	}
	// Tampered body: digest mismatch.
	b, _ := json.Marshal(create)
	req, _ := http.NewRequest("POST", "http://"+s.g.Host+"/ucp/v1/checkout-sessions", bytes.NewReader(b))
	req.Header.Set("UCP-Agent", `profile="https://platform.example.test/profile"`)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", newIdem())
	_ = s.plat.SignRequest(req, b)
	req.Body = io.NopCloser(strings.NewReader(strings.Replace(string(b), "jane", "joan", 1)))
	req.ContentLength = int64(len(b))
	req.URL.Host, req.Host = s.g.Addr, s.g.Host
	if r, _ := s.g.Client.Do(req); r.StatusCode != 400 {
		t.Fatalf("digest mismatch: %d", r.StatusCode)
	}
	r, co := s.ucp("POST", "/checkout-sessions", newIdem(), create, true)
	if r.StatusCode != 201 || co["status"] != "incomplete" {
		t.Fatalf("create: %d %v", r.StatusCode, co)
	}
	validateProto(t, "https://ucp.dev/schemas/shopping/checkout.json", co)
	id := co["id"].(string)
	// Full-replacement update with the fulfillment extension.
	upd := map[string]any{"line_items": create["line_items"], "buyer": create["buyer"],
		"fulfillment": map[string]any{"methods": []map[string]any{{"type": "shipping",
			"destinations": []map[string]any{{"id": "d1", "type": "shipping_address", "street_address": testAddress, "address_locality": "San Francisco",
				"address_region": "CA", "address_country": "US", "postal_code": "94131", "first_name": "Jane", "last_name": "Doe"}},
			"selected_destination_id": "d1", "groups": []map[string]any{{"id": "group_1", "selected_option_id": "flat_rate:1"}}}}}}
	r, co = s.ucp("PUT", "/checkout-sessions/"+id, newIdem(), upd, true)
	if r.StatusCode != 200 || co["status"] != "ready_for_complete" {
		t.Fatalf("update: %d %v", r.StatusCode, co)
	}
	validateProto(t, "https://ucp.dev/schemas/shopping/checkout.json", co)
	// Order notifications for this platform go to the test sink.
	if _, err := s.g.Site().DB.ExecContext(context.Background(), `UPDATE checkout_sessions SET webhook_target = ? WHERE id = ?`, s.hooks.srv.URL+"/ucp", id); err != nil {
		t.Fatal(err)
	}
	pay := map[string]any{"payment": map[string]any{"instruments": []map[string]any{{"id": "i1", "handler_id": "stripe_spt", "type": "card",
		"credential": map[string]any{"type": "spt", "token": "spt_ok"}}}}}
	r, co = s.ucp("POST", "/checkout-sessions/"+id+"/complete", newIdem(), pay, true)
	if r.StatusCode != 200 || co["status"] != "completed" {
		t.Fatalf("complete: %d %v", r.StatusCode, co)
	}
	validateProto(t, "https://ucp.dev/schemas/shopping/checkout.json", co)
	orderID := co["order"].(map[string]any)["id"].(string)
	if r, e := s.ucp("GET", "/orders/"+orderID, "", nil, false); r.StatusCode != 401 {
		t.Fatalf("unsigned order read: %d %v", r.StatusCode, e)
	}
	r, ord := s.ucp("GET", "/orders/"+orderID, "", nil, true)
	if r.StatusCode != 200 || ord["checkout_id"] != id {
		t.Fatalf("order: %d %v", r.StatusCode, ord)
	}
	validateProto(t, "https://ucp.dev/schemas/shopping/order.json", ord)
	// Signed order webhook (RFC 9421, ES256 business key from the profile).
	if _, err := s.core().DispatchOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	var wh *hookReq
	for _, h := range s.hooks.all() {
		if h.Path == "/ucp" {
			h := h
			wh = &h
		}
	}
	if wh == nil {
		t.Fatal("no UCP order webhook")
	}
	if wh.Header.Get("Webhook-Id") == "" || wh.Header.Get("Webhook-Timestamp") == "" || !strings.Contains(wh.Header.Get("UCP-Agent"), "/.well-known/ucp") {
		t.Fatalf("webhook headers: %v", wh.Header)
	}
	var whOrder map[string]any
	_ = json.Unmarshal(wh.Body, &whOrder)
	validateProto(t, "https://ucp.dev/schemas/shopping/order.json", whOrder)
	verifyUCPWebhook(t, wh, keys[0].(map[string]any))
}

func verifyUCPWebhook(t *testing.T, wh *hookReq, jwk map[string]any) {
	t.Helper()
	jb, _ := json.Marshal(jwk)
	key, err := httpsig.ParseJWK(jb)
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := httpsig.ParseSignatures(wh.Header)
	if err != nil || len(sigs) != 1 {
		t.Fatalf("webhook signature: %v", err)
	}
	for _, c := range []string{"@method", "@authority", "@path", "ucp-agent", "content-digest", "content-type"} {
		if !sigs[0].Covers(c) {
			t.Fatalf("webhook signature does not cover %s", c)
		}
	}
	if commerce.ContentDigest(wh.Body) != wh.Header.Get("Content-Digest") {
		t.Fatal("webhook Content-Digest mismatch")
	}
	// The sink received the request on its own host:port.
	m := httpsig.Message{Method: "POST", Scheme: "http", Authority: wh.Host, RequestURI: wh.Path, Header: wh.Header}
	base, err := httpsig.Base(m, sigs[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := httpsig.Verify(httpsig.AlgECDSAP256SHA256, key.Public, base, sigs[0].Value); err != nil {
		t.Fatalf("webhook signature does not verify with the profile key: %v", err)
	}
}

// ---- PII scrubbing (P3.27) ----

func TestPIIScrubRemovesAddressBytes(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	_, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] != "completed" {
		t.Fatalf("complete: %v", cs["status"])
	}
	if _, err := s.core().DispatchOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A UCP order snapshot carrying the address in the outbox too.
	dir := filepath.Dir(s.g.Site().DB.Path)
	if !dbContains(t, dir, testAddress) {
		t.Fatal("precondition: the address should be stored before the scrub")
	}
	restore := store.Now
	store.Now = func() int64 { return restore() + 25*3600 }
	defer func() { store.Now = restore }()
	s.g.Site().RunWorkers(context.Background())
	if dbContains(t, dir, testAddress) {
		t.Fatal("shipping address bytes remain in the database or WAL after pii_scrubber")
	}
	_, cs = s.acp("GET", "/checkout_sessions/"+id, "", nil)
	if cs["status"] != "completed" || cs["fulfillment_details"] != nil {
		t.Fatalf("scrubbed session: %v", cs)
	}
}

func dbContains(t *testing.T, dir, needle string) bool {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(dir, "*.db*"))
	if len(files) == 0 {
		t.Fatalf("no database files in %s", dir)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

var _ = base64.StdEncoding

func urlPath(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.RequestURI()
}

// ---- ACP MCP binding + x402 (P3.18, P2.22/D8) ----

func mcpMeta(idem string) map[string]any {
	m := map[string]any{"api_version": commerce.ACPVersion}
	if idem != "" {
		m["idempotency_key"] = idem
	}
	return m
}

func structured(t *testing.T, r *mcp.CallToolResult) map[string]any {
	t.Helper()
	m, ok := r.StructuredContent.(map[string]any)
	if !ok {
		var out map[string]any
		if err := json.Unmarshal([]byte(callText(r)), &out); err != nil {
			t.Fatalf("tool result is not an object: %s", callText(r))
		}
		return out
	}
	return m
}

func TestMCPCheckoutDigitalWithX402(t *testing.T) {
	f := NewMockFacilitator(t)
	merchant := NewWallet(t)
	s := startShopFull(t, "", false, fmt.Sprintf(`x402:
  enabled: true
  dry_run: false
  preset: "base-sepolia-usdc"
  pay_to: %q
  facilitator:
    driver: "http_facilitator"
    url: %q
`, merchant.Address, f.URL))
	_, port, _ := net.SplitHostPort(s.g.Addr)
	x := &mcpEnv{x402Env: &x402Env{g: s.g, f: f, merchant: merchant, base: "http://" + s.g.Host + ":" + port, engine: pay402.EngineFor(s.g.Site())}}
	payer := NewWallet(t)
	f.Fund(payer.Address, 100_000_000)
	sess := x.session(t, nil)
	ctx := context.Background()

	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = true
	}
	for _, n := range commerce.MCPTools {
		if !names[n] {
			t.Fatalf("tool %s is not listed", n)
		}
	}
	// P2.24: catalog search over the synced offers (offers_fts).
	sr, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "search_catalog", Arguments: map[string]any{"query": "field guide"}})
	if err != nil || sr.IsError || !strings.Contains(callText(sr), "wc_102_0") || strings.Contains(callText(sr), "wc_101_0") {
		t.Fatalf("search_catalog: %v %s", err, callText(sr))
	}
	// Protocol errors are JSON-RPC errors with the ACP Error in data.
	if _, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_checkout_session", Arguments: map[string]any{"meta": map[string]any{}, "id": "cs_x"}}); err == nil ||
		!strings.Contains(err.Error(), "api_version") {
		t.Fatalf("missing api_version: %v", err)
	}
	r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "create_checkout_session", Arguments: map[string]any{"meta": mcpMeta(newIdem()),
		"payload": map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_102_0", "quantity": 1}}, "buyer": map[string]any{"email": "jane@example.test"}}}})
	if err != nil {
		t.Fatal(err)
	}
	cs := structured(t, r)
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	if cs["status"] != "ready_for_payment" || totalOf(cs) != 900 {
		t.Fatalf("digital session: %v", cs)
	}
	id := cs["id"].(string)
	completeArgs := map[string]any{"meta": mcpMeta(newIdem()), "id": id, "payload": map[string]any{}}
	// Without payment: the x402 PaymentRequired result for 9.00 USD.
	r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "complete_checkout_session", Arguments: completeArgs})
	if err != nil {
		t.Fatal(err)
	}
	validate(t, "MCPPaymentRequiredResult", r)
	if !strings.Contains(callText(r), `"amount":"9000000"`) {
		t.Fatalf("x402 amount for 9.00 USD (6 decimals): %s", callText(r))
	}
	signer, err := evmsigners.NewClientSignerFromPrivateKey(payer.Hex)
	if err != nil {
		t.Fatal(err)
	}
	// The official client caps payments at $1 by default; an order needs a higher cap.
	payClient := x402.Newx402Client(x402.WithSpendControls(x402.SpendControls{MaxAmountPerPayment: "$20"})).
		Register("eip155:84532", evmclient.NewExactEvmScheme(signer, nil))
	pc := x402mcp.NewX402MCPClient(sess, payClient, x402mcp.Options{})
	res, err := pc.CallTool(ctx, "complete_checkout_session", completeArgs)
	if err != nil {
		t.Fatalf("paid complete: %v", err)
	}
	if res.IsError || !res.PaymentMade || res.PaymentResponse == nil || !res.PaymentResponse.Success {
		t.Fatalf("paid result: %+v", res)
	}
	var done map[string]any
	for _, c := range res.Content {
		if c.Type == "text" {
			_ = json.Unmarshal([]byte(c.Text), &done)
		}
	}
	if done["status"] != "completed" {
		t.Fatalf("after payment: %v", done)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSessionWithOrder", done)
	if got := f.Balance(payer.Address); got != 100_000_000-9_000_000 {
		t.Fatalf("payer balance %d", got)
	}
	o := s.m.order(1001)
	if o.Status != "processing" || !o.SetPaid || o.TransactionID != res.PaymentResponse.Transaction || s.m.piCreates != 0 {
		t.Fatalf("woo order for an x402 payment: %+v (stripe calls %d)", o, s.m.piCreates)
	}
	// A repeated complete returns the completed session without charging again.
	r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "complete_checkout_session", Arguments: map[string]any{"meta": mcpMeta(newIdem()), "id": id, "payload": map[string]any{}}})
	if err != nil || structured(t, r)["status"] != "completed" || f.Balance(payer.Address) != 100_000_000-9_000_000 {
		t.Fatalf("repeat complete: %v %v", err, r)
	}

	t.Run("physical goods are never paid with x402 (D8)", func(t *testing.T) {
		r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "create_checkout_session", Arguments: map[string]any{"meta": mcpMeta(""),
			"payload": map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_101_0"}}, "fulfillment_details": shippingDetails()}}})
		if err != nil {
			t.Fatal(err)
		}
		pid := structured(t, r)["id"].(string)
		r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "update_checkout_session", Arguments: map[string]any{"meta": mcpMeta(""), "id": pid,
			"payload": map[string]any{"selected_fulfillment_options": []map[string]any{{"type": "shipping", "option_id": "free_shipping:2", "item_ids": []string{"li_wc_101_0"}}}}}})
		if err != nil || structured(t, r)["status"] != "ready_for_payment" {
			t.Fatalf("physical session: %v %v", err, r)
		}
		// No payment offered: the buyer is handed to the merchant's checkout.
		r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "complete_checkout_session", Arguments: map[string]any{"meta": mcpMeta(""), "id": pid, "payload": map[string]any{}}})
		if err != nil {
			t.Fatal(err)
		}
		esc := structured(t, r)
		if esc["status"] != "requires_escalation" || esc["continue_url"] == nil || strings.Contains(callText(r), "x402Version") {
			t.Fatalf("physical complete: %s", callText(r))
		}
		// An x402 payment for physical goods is refused before anything is settled.
		before := f.Balance(payer.Address)
		_, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "complete_checkout_session", Arguments: map[string]any{"meta": mcpMeta(""), "id": pid, "payload": map[string]any{}},
			Meta: mcp.Meta{pay402.MetaPayment: map[string]any{"x402Version": 2}}})
		if err == nil || !strings.Contains(err.Error(), "digital") {
			t.Fatalf("x402 for physical goods: %v", err)
		}
		if f.Balance(payer.Address) != before || s.m.orderCount() != 1 {
			t.Fatal("refused x402 payment moved money or created an order")
		}
	})
}

// P3.17: a failed capture cancels the authorization hold and the pending order.
func TestSagaCaptureFailureCancelsHold(t *testing.T) {
	s := startShopWith(t, "", true)
	id := s.readyACPSession()
	_, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_capture_fail"))
	if cs["status"] != "ready_for_payment" || !hasMessage(cs, "payment_declined") {
		t.Fatalf("capture failure: %v", cs)
	}
	if len(s.m.cancels) != 1 || s.m.cancels[0] != "pi_1" {
		t.Fatalf("authorization hold not canceled: %v", s.m.cancels)
	}
	if o := s.m.order(1001); o.Status != "cancelled" || o.SetPaid {
		t.Fatalf("pending order after capture failure: %+v", o)
	}
}

// P3.21: order webhooks are retried with backoff and end in dead_letter.
func TestOutboxRetriesAndDeadLetter(t *testing.T) {
	s := startShop(t, "")
	ctx := context.Background()
	outbox := func() (status string, attempts int, next int64) {
		_ = s.g.Site().DB.QueryRow(`SELECT status, attempts, next_attempt_at FROM webhook_outbox ORDER BY id DESC LIMIT 1`).Scan(&status, &attempts, &next)
		return
	}
	// One failure, then delivery after the first backoff (30 s).
	s.hooks.failNext(1)
	id := s.readyACPSession()
	if _, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok")); cs["status"] != "completed" {
		t.Fatal(cs)
	}
	if _, err := s.core().DispatchOutbox(ctx); err != nil {
		t.Fatal(err)
	}
	st, n, next := outbox()
	if st != "pending" || n != 1 || next-store.Now() < 25 || next-store.Now() > 31 {
		t.Fatalf("after one failure: %s attempts=%d retry in %ds", st, n, next-store.Now())
	}
	if d, _ := s.core().DispatchOutbox(ctx); d != 0 {
		t.Fatal("retried before the backoff elapsed")
	}
	restore := commerceNow(t, 31*time.Second)
	if d, _ := s.core().DispatchOutbox(ctx); d != 1 || len(s.hooks.all()) != 1 {
		t.Fatalf("retry after backoff: delivered %d", d)
	}
	restore()
	if st, n, _ := outbox(); st != "delivered" || n != 2 {
		t.Fatalf("delivered row: %s %d", st, n)
	}

	// A receiver that never recovers: 15 attempts, then dead_letter.
	s.hooks.failNext(1000)
	id = s.readyACPSession()
	if _, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok")); cs["status"] != "completed" {
		t.Fatal(cs)
	}
	var shift time.Duration
	for i := 0; i < 20; i++ {
		restore := commerceNow(t, shift)
		_, _ = s.core().DispatchOutbox(ctx)
		restore()
		shift += 7 * time.Hour // longer than the 6 h backoff cap
	}
	if st, n, _ := outbox(); st != "dead_letter" || n != 15 {
		t.Fatalf("dead letter: %s after %d attempts", st, n)
	}
}

// P3.22: an idempotency key left in flight by a crashed request answers 409 until
// its lease expires; stale_lease_reaper then frees it and the retry runs.
func TestStaleIdempotencyLeaseIsReaped(t *testing.T) {
	s := startShop(t, "")
	sum := sha256.Sum256([]byte(acpKey))
	scope := commerce.ProtoACP + ":" + commerce.Actor{Protocol: commerce.ProtoACP, ID: hex.EncodeToString(sum[:])}.Hash() + ":/acp/checkout_sessions"
	now := store.Now()
	body := map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": "wc_101_0"}}}
	raw, _ := json.Marshal(body)
	if _, err := s.g.Site().DB.Exec(`INSERT INTO idempotency_keys (scope, idem_key, endpoint, request_hash, lease_expires_at, created_at, expires_at)
		VALUES (?, 'crashed-1', '/acp/checkout_sessions', ?, ?, ?, ?)`, scope, commerce.SemanticHash(raw), now+60, now, now+86400); err != nil {
		t.Fatal(err)
	}
	r, e := s.acp("POST", "/checkout_sessions", "crashed-1", body)
	if r.StatusCode != 409 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("in-flight key: %d %v", r.StatusCode, e)
	}
	restore := commerceNow(t, 2*time.Minute)
	defer restore()
	s.g.Site().RunWorkers(context.Background())
	var n int
	_ = s.g.Site().DB.QueryRow(`SELECT count(*) FROM idempotency_keys WHERE idem_key = 'crashed-1'`).Scan(&n)
	if n != 0 {
		t.Fatal("stale lease not reaped")
	}
	if r, cs := s.acp("POST", "/checkout_sessions", "crashed-1", body); r.StatusCode != 201 {
		t.Fatalf("retry after reaping: %d %v", r.StatusCode, cs)
	}
}

// P3.13: the order is created but the response is lost; the next run finds it by
// _agentgate_session_id instead of creating a second order.
func TestSagaLostCreateResponseFindsOrder(t *testing.T) {
	s := startShop(t, "")
	id := s.readyACPSession()
	s.m.mu.Lock()
	s.m.loseCreate = 1
	s.m.mu.Unlock()
	r, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok"))
	if cs["status"] == "completed" {
		t.Fatalf("lost create response cannot complete in the same call: %d %v", r.StatusCode, cs)
	}
	restore := commerceNow(t, 5*time.Minute)
	defer restore()
	s.g.Site().RunWorkers(context.Background())
	_, cs = s.acp("GET", "/checkout_sessions/"+id, "", nil)
	if cs["status"] != "completed" || s.m.orderCount() != 1 || s.m.piCreates != 1 {
		t.Fatalf("after reconcile: %v orders=%d stripe=%d", cs["status"], s.m.orderCount(), s.m.piCreates)
	}
	if o := s.m.order(1001); o.Status != "processing" || o.TransactionID != "ch_1" {
		t.Fatalf("order: %+v", o)
	}
}
