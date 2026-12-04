package commerce

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/httpsig"
	"github.com/ronskii2/agentgate/internal/store"
)

func newTestCommerceCore(t *testing.T, catalog []Offer, stripeSrv *httptest.Server) *Core {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), filepath.Join(dir, "site.db"), "shop")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	catFile := filepath.Join(dir, "catalog.json")
	b, _ := json.Marshal(catalog)
	if err := os.WriteFile(catFile, b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Commerce{
		Enabled:                 true,
		Driver:                  config.DriverDigital,
		Protocols:               []string{ProtoACP, ProtoUCP, ProtoMCP},
		MaxOpenSessionsPerActor: 5,
		PIIRetentionHours:       24,
		Digital: config.DigitalDrv{
			CatalogFile:         catFile,
			DeliveryURLTemplate: "https://cdn.example.test/dl/{order_id}/{offer_id}",
		},
	}
	c := &Core{
		SiteID:      "shop",
		Cfg:         cfg,
		DB:          db,
		Log:         zap.NewNop(),
		Backend:     &digitalBackend{db: db, file: catFile},
		BaseURL:     "https://shop.example.test",
		domains:     []string{"shop.example.test"},
		X402Digital: true,
	}
	c.Events = c.Enqueue
	if stripeSrv != nil {
		t.Setenv("TEST_STRIPE_RK", "rk_test_sec")
		c.Stripe = &Stripe{Base: stripeSrv.URL, KeyEnv: "TEST_STRIPE_RK", APIVersion: "2026-09-30.preview", HTTP: stripeSrv.Client()}
	}
	if _, err := c.SyncCatalog(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func ptrInt64(v int64) *int64 { return &v }

func TestEscalated3DSUpdateBlockedAndAmountVerified(t *testing.T) {
	refunds := 0
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "pi_3ds_1", "status": "requires_action", "amount": 100, "currency": "usd",
				"next_action": map[string]any{"type": "redirect_to_url", "redirect_to_url": map[string]any{"url": "https://3ds.example.test/auth"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/payment_intents/pi_3ds_1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "pi_3ds_1", "status": "succeeded", "amount": 100, "currency": "usd", "latest_charge": "ch_1",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents/pi_3ds_1/cancel":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"type": "invalid_request_error", "code": "payment_intent_unexpected_state"}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/refunds":
			refunds++
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "re_1", "status": "succeeded"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeSrv.Close()

	c := newTestCommerceCore(t, []Offer{
		{OfferID: "cheap", Title: "Cheap", PriceMinor: 100, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/cheap"},
		{OfferID: "expensive", Title: "Expensive", PriceMinor: 1000000, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/exp"},
	}, stripeSrv)
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	ctx := context.Background()

	s, p := c.Create(ctx, actor, SessionInput{
		Lines: []LineInput{{OfferID: "cheap", Quantity: 1}}, LinesSet: true,
		Buyer: &Buyer{Email: "buyer@example.test"},
	})
	if p != nil {
		t.Fatal(p)
	}
	s, p = c.Complete(ctx, actor, s.ID, PaymentInput{Provider: "stripe_spt", SPTToken: "spt_1"})
	if p != nil || s.State != StateEscalated || s.PaymentIntentID != "pi_3ds_1" {
		t.Fatalf("expected escalated 3DS: state=%s pi=%s p=%v", s.State, s.PaymentIntentID, p)
	}

	// Attack 1: attempt to mutate cart to $10,000 during 3DS escalation -> MUST fail with 409.
	if _, p := c.Update(ctx, actor, s.ID, SessionInput{Lines: []LineInput{{OfferID: "expensive", Quantity: 1}}, LinesSet: true}); p == nil || p.Status != 409 {
		t.Fatalf("Update during escalated 3DS must be rejected with 409, got %v", p)
	}

	// Attack 2: Cancel after 3DS already succeeded -> MUST trigger Stripe Refund instead of silently canceling.
	if _, p := c.Cancel(ctx, actor, s.ID); p != nil {
		t.Fatalf("Cancel after succeeded 3DS: %v", p)
	}
	if refunds != 1 {
		t.Fatalf("expected 1 Stripe refund when canceling a succeeded 3DS intent, got %d", refunds)
	}
}

func TestDigitalStockPreservedAcrossSyncCatalogAndDeliveryURLReturned(t *testing.T) {
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "pi_ok", "status": "succeeded", "amount": 500, "currency": "usd", "latest_charge": "ch_ok",
		})
	}))
	defer stripeSrv.Close()

	c := newTestCommerceCore(t, []Offer{
		{OfferID: "ebook/1", Title: "Limited Ebook", PriceMinor: 500, Currency: "USD", Availability: "in_stock", StockQty: ptrInt64(1), SourceURL: "https://shop.example.test/ebook"},
	}, stripeSrv)
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	ctx := context.Background()

	s, p := c.Create(ctx, actor, SessionInput{
		Lines: []LineInput{{OfferID: "ebook/1", Quantity: 1}}, LinesSet: true,
		Buyer: &Buyer{Email: "buyer@example.test"},
	})
	if p != nil {
		t.Fatal(p)
	}
	s, p = c.Complete(ctx, actor, s.ID, PaymentInput{Provider: "stripe_spt", SPTToken: "spt_ok"})
	if p != nil || s.State != StateCompleted || s.Order == nil {
		t.Fatalf("complete failed: state=%s order=%v p=%v", s.State, s.Order, p)
	}

	// ACP session response (also used by MCP) must include escaped download link.
	acpOut := c.ACPSession(s)
	if acpOut.Order == nil || len(acpOut.Order.Fulfillments) == 0 || acpOut.Order.Fulfillments[0].DigitalDelivery == nil {
		t.Fatalf("missing digital delivery in ACPSession.Order: %+v", acpOut.Order)
	}
	dl := acpOut.Order.Fulfillments[0].DigitalDelivery.AccessURL
	if !strings.Contains(dl, "ebook%2F1") {
		t.Fatalf("expected PathEscaped offer_id in delivery URL, got %q", dl)
	}

	// UCPOrder must also include digital delivery URL.
	ucpOrd := c.UCPOrder(s, s.Order)
	foundUCP := false
	for _, ev := range ucpOrd.Fulfillment.Events {
		if ev.Type == "delivered" && ev.TrackingURL == dl {
			foundUCP = true
		}
	}
	if !foundUCP {
		t.Fatalf("missing digital delivery URL in UCPOrder events: %+v", ucpOrd.Fulfillment.Events)
	}

	// Periodic catalog sync must NOT restore sold stock back to 1.
	if _, err := c.SyncCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := loadOffer(ctx, c.DB, "ebook/1")
	if err != nil || o == nil || o.StockQty == nil || *o.StockQty != 0 || o.Availability != "out_of_stock" {
		t.Fatalf("expected stock=0 out_of_stock after SyncCatalog, got %+v", o)
	}
}

func TestSaveSessionOptimisticLockAndIdemLeaseToken(t *testing.T) {
	c := newTestCommerceCore(t, []Offer{
		{OfferID: "item1", Title: "Item 1", PriceMinor: 100, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/1"},
	}, nil)
	ctx := context.Background()
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	s1, p := c.Create(ctx, actor, SessionInput{
		Lines: []LineInput{{OfferID: "item1", Quantity: 1}}, LinesSet: true,
		Buyer: &Buyer{Email: "a@example.test"},
	})
	if p != nil {
		t.Fatal(p)
	}
	staleCopy := *s1
	s1.State = StateProcessing
	if err := saveSession(ctx, c.DB, s1); err != nil {
		t.Fatal(err)
	}
	staleCopy.State = StateCanceled
	if err := saveSession(ctx, c.DB, &staleCopy); !errors.Is(err, errSessionConflict) {
		t.Fatalf("expected errSessionConflict on stale version write, got %v", err)
	}

	// Idempotency lease token prevents expired request from clobbering newer request.
	oldNow := store.Now
	t.Cleanup(func() { store.Now = oldNow })
	now := int64(10000)
	store.Now = func() int64 { return now }

	_, tok1, err := idemBegin(ctx, c.DB, "s", "k1", "/acp", "h1")
	if err != nil || tok1 == "" {
		t.Fatalf("idemBegin 1: %v", err)
	}
	now += IdemLease + 10
	_, tok2, err := idemBegin(ctx, c.DB, "s", "k1", "/acp", "h1")
	if err != nil || tok2 == "" || tok2 == tok1 {
		t.Fatalf("idemBegin 2: tok1=%s tok2=%s err=%v", tok1, tok2, err)
	}
	// Stale request 1 finishing or aborting must NOT touch request 2's row.
	idemFinish(ctx, c.DB, "s", "k1", tok1, IdemResponse{Status: 200, Body: []byte(`{"stale":true}`)})
	idemAbort(ctx, c.DB, "s", "k1", tok1)
	idemFinish(ctx, c.DB, "s", "k1", tok2, IdemResponse{Status: 200, Body: []byte(`{"fresh":true}`)})
	replay, _, err := idemBegin(ctx, c.DB, "s", "k1", "/acp", "h1")
	if err != nil || replay == nil || string(replay.Body) != `{"fresh":true}` {
		t.Fatalf("expected fresh replay, got replay=%+v err=%v", replay, err)
	}
}

func TestLineItemsAggregateQuantityAndOverflow(t *testing.T) {
	c := newTestCommerceCore(t, []Offer{
		{OfferID: "big", Title: "Big", PriceMinor: math.MaxInt64 / 2, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/big"},
	}, nil)
	ctx := context.Background()
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	// Duplicate lines summing to > 10000 must be rejected.
	if _, p := c.Create(ctx, actor, SessionInput{
		Lines:    []LineInput{{OfferID: "big", Quantity: 6000}, {OfferID: "big", Quantity: 6000}},
		LinesSet: true,
	}); p == nil || p.Status != 400 {
		t.Fatalf("expected 400 on aggregated quantity > 10000, got %v", p)
	}
	// Overflow on PriceMinor * Quantity must not wrap to negative.
	s := &Session{ID: "cs_ovf", Lines: []Line{{OfferID: "big", Quantity: 3}}}
	if err := localQuote(ctx, c.DB, s, func(*Offer) *int64 { return nil }, true); err == nil {
		t.Fatal("expected overflow error from localQuote")
	}
}

func TestReplaceOffersDuplicateSKUsAndWooWebhookResourceFilter(t *testing.T) {
	c := newTestCommerceCore(t, []Offer{
		{OfferID: "v1", SKU: "PARENT-SKU", Title: "Shirt S", PriceMinor: 1000, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/s"},
		{OfferID: "v2", SKU: "PARENT-SKU", Title: "Shirt M", PriceMinor: 1000, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/m"},
	}, nil)
	ctx := context.Background()
	// Recreating offer with same SKU as deleted offer must succeed too.
	if _, err := ReplaceOffers(ctx, c.DB, []Offer{
		{OfferID: "v3", SKU: "PARENT-SKU", Title: "Shirt L", PriceMinor: 1000, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/l"},
	}); err != nil {
		t.Fatalf("ReplaceOffers with reused SKU failed: %v", err)
	}

	// WooCommerce webhook for resource=product (id: 101, status: trash) must NOT cancel order #101.
	t.Setenv("WOO_WH_SEC", "sec123")
	c.Cfg.WooCommerce.WebhookSecretEnv = "WOO_WH_SEC"
	sess := &Session{ID: "cs_o1", Protocol: ProtoACP, ActorHash: "h", State: StateCompleted, SagaStep: StepDone, Currency: "USD", ExpiresAt: store.Now() + 600}
	if err := saveSession(ctx, c.DB, sess); err != nil {
		t.Fatal(err)
	}
	ord := &Order{OrderID: "ord_1", SessionID: sess.ID, UpstreamOrderID: "101", Protocol: ProtoACP, Status: OrderProcessing}
	if err := saveOrder(ctx, c.DB, ord); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"id":101,"status":"trash"}`)
	m := hmac.New(sha256.New, []byte("sec123"))
	m.Write(body)
	req := httptest.NewRequest(http.MethodPost, WooWebhookPath, bytes.NewReader(body))
	req.Header.Set("X-WC-Webhook-Signature", base64.StdEncoding.EncodeToString(m.Sum(nil)))
	req.Header.Set("X-WC-Webhook-Resource", "product")
	req.Header.Set("X-WC-Webhook-Topic", "product.deleted")
	rw := httptest.NewRecorder()
	c.ServeWooWebhook(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("webhook code: %d", rw.Code)
	}
	got, _ := loadOrder(ctx, c.DB, "order_id", "ord_1")
	if got.Status != OrderProcessing {
		t.Fatalf("product deletion changed order status to %q", got.Status)
	}
	// Canceled order must never regress back to processing.
	got.Status = OrderCanceled
	if _, changed := applyUpstream(got, OrderProcessing, nil, nil); changed || got.Status != OrderCanceled {
		t.Fatalf("canceled order regressed to %q", got.Status)
	}
}

func TestUCPSigHardening(t *testing.T) {
	pk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	signer := &Signer{Key: pk, Kid: "k1"}
	jwkBytes, _ := json.Marshal(signer.PublicJWK())
	auth, err := NewUCPAuth([]string{"https://trusted.example"}, []string{string(jwkBytes)})
	if err != nil {
		t.Fatal(err)
	}

	// Arbitrary non-well-known path on trusted origin must NOT be trusted.
	if auth.trusted("https://trusted.example/users/evil/avatar.json") {
		t.Fatal("arbitrary path on trusted origin must not be trusted")
	}
	if !auth.trusted("https://trusted.example/.well-known/ucp") {
		t.Fatal("/.well-known/ucp on trusted origin must be trusted")
	}

	// Content-Digest mismatch when body is stripped to empty must be rejected.
	origBody := []byte(`{"payment":{"token":"spt_1"}}`)
	req := httptest.NewRequest(http.MethodPost, "https://shop.example.test/ucp/v1/checkout-sessions/cs_1/complete", bytes.NewReader(origBody))
	req.Header.Set("UCP-Agent", `profile="https://trusted.example/.well-known/ucp"`)
	req.Header.Set("Content-Type", "application/json")
	if err := signer.SignRequest(req, origBody); err != nil {
		t.Fatal(err)
	}
	// Replay with stripped empty body while keeping original Content-Digest header.
	if _, fail := auth.Verify(context.Background(), req, "https", nil); fail == nil || fail.Code != "digest_mismatch" {
		t.Fatalf("expected digest_mismatch on body-stripped request, got %+v", fail)
	}

	// Dual WBA+UCP signature covering "signature-agent";key="agent1" must pass coverageOK.
	req2 := httptest.NewRequest(http.MethodGet, "https://shop.example.test/ucp/v1/orders/ord_1", nil)
	req2.Header.Set("UCP-Agent", `profile="https://trusted.example/.well-known/ucp"`)
	req2.Header.Set("Signature-Agent", `agent1="https://trusted.example"`)
	sig := &httpsig.Signature{
		Label: "sig1",
		Input: httpsig.InnerList{
			Items: []httpsig.Item{
				{Value: "@method"}, {Value: "@authority"}, {Value: "@path"},
				{Value: "ucp-agent"},
				{Value: "signature-agent", Params: httpsig.Params{{Key: "key", Value: "agent1"}}},
			},
			Params: httpsig.Params{{Key: "created", Value: time.Now().Unix()}, {Key: "expires", Value: time.Now().Unix() + 60}, {Key: "keyid", Value: "k1"}},
		},
	}
	if !coverageOK(sig, req2, nil) {
		t.Fatal("coverageOK rejected dual WBA+UCP signature-agent with ;key param")
	}
}

func TestSagaCompensatingRetryAndWooJPY(t *testing.T) {
	attempts := 0
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/refunds" {
			attempts++
			if attempts == 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "re_retry", "status": "succeeded"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer stripeSrv.Close()

	c := newTestCommerceCore(t, nil, stripeSrv)
	ctx := context.Background()
	s := &Session{
		ID: "cs_comp", Protocol: ProtoACP, ActorHash: "h", State: StateProcessing,
		SagaStep: StepCompensating, Currency: "USD", UpstreamOrderID: "99", PaymentIntentID: "pi_refund_me",
		LeaseExpiresAt: store.Now() - 10, ExpiresAt: store.Now() + 600,
	}
	if err := saveSession(ctx, c.DB, s); err != nil {
		t.Fatal(err)
	}
	// First Reconcile fails refund -> stays processing/compensating.
	if err := c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	// Expire lease and run Reconcile again -> second attempt succeeds and moves to canceled.
	_, _ = c.DB.ExecContext(ctx, `UPDATE checkout_sessions SET lease_expires_at = ? WHERE id = ?`, store.Now()-10, s.ID)
	if err := c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := loadSession(ctx, c.DB, s.ID)
	if got.State != StateCanceled || attempts != 2 {
		t.Fatalf("expected canceled after compensating retry (attempts=2), got state=%s attempts=%d", got.State, attempts)
	}

	// WooCommerce GetOrder JPY must parse with 0 decimals (1500 JPY == 1500, not 150000).
	wooSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 55, "status": "pending", "currency": "JPY", "total": "1500"})
	}))
	defer wooSrv.Close()
	wb := &wooBackend{base: wooSrv.URL, client: wooSrv.Client(), now: time.Now}
	uo, err := wb.GetOrder(ctx, "55")
	if err != nil || uo == nil || uo.TotalMinor != 1500 {
		t.Fatalf("JPY GetOrder: got %+v err %v, want TotalMinor=1500", uo, err)
	}
}

func TestCancelLocksBeforeStripeAndRefundedPINeverFulfills(t *testing.T) {
	cancelInFlight := make(chan struct{})
	releaseCancel := make(chan struct{})
	stripeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "pi_race", "status": "requires_action", "amount": 500, "currency": "usd",
				"next_action": map[string]any{"type": "redirect_to_url", "redirect_to_url": map[string]any{"url": "https://3ds.example.test/auth"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/payment_intents/pi_race/cancel":
			close(cancelInFlight)
			<-releaseCancel
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"type": "invalid_request_error"}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/payment_intents/pi_race":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "pi_race", "status": "succeeded", "amount": 500, "currency": "usd",
				"latest_charge": map[string]any{"id": "ch_race", "refunded": true, "amount_refunded": 500},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer stripeSrv.Close()

	c := newTestCommerceCore(t, []Offer{
		{OfferID: "item1", Title: "Item", PriceMinor: 500, Currency: "USD", Availability: "in_stock", StockQty: ptrInt64(1), SourceURL: "https://shop.example.test/item1"},
	}, stripeSrv)
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	ctx := context.Background()

	s, p := c.Create(ctx, actor, SessionInput{
		Lines: []LineInput{{OfferID: "item1", Quantity: 1}}, LinesSet: true,
		Buyer: &Buyer{Email: "buyer@example.test"},
	})
	if p != nil {
		t.Fatal(p)
	}
	s, p = c.Complete(ctx, actor, s.ID, PaymentInput{Provider: "stripe_spt", SPTToken: "spt_1"})
	if p != nil || s.State != StateEscalated {
		t.Fatalf("expected escalated, got state=%s p=%v", s.State, p)
	}

	// Verify ExpireSessions does NOT release active reservations of an escalated session.
	_, _ = c.DB.ExecContext(ctx, `UPDATE stock_reservations SET expires_at = ? WHERE checkout_session_id = ?`, store.Now()-60, s.ID)
	if err := c.ExpireSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var resStatus string
	if err := c.DB.QueryRowContext(ctx, `SELECT status FROM stock_reservations WHERE checkout_session_id = ?`, s.ID).Scan(&resStatus); err != nil {
		t.Fatal(err)
	}
	if resStatus != "active" {
		t.Fatalf("escalated session reservation must stay active, got %q", resStatus)
	}

	// Start Cancel in background; once it hits Stripe, a concurrent Complete must get 409.
	done := make(chan *Problem, 1)
	go func() {
		_, cp := c.Cancel(ctx, actor, s.ID)
		done <- cp
	}()
	<-cancelInFlight
	// While Cancel is waiting on Stripe, the session lease must be in the future (~120s, not 0).
	var lease int64
	if err := c.DB.QueryRowContext(ctx, `SELECT coalesce(lease_expires_at, 0) FROM checkout_sessions WHERE id = ?`, s.ID).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	if lease < store.Now()+60 {
		t.Fatalf("Cancel lease_expires_at = %d, expected at least +60s from now (%d)", lease, store.Now())
	}
	if _, cp := c.Complete(ctx, actor, s.ID, PaymentInput{Provider: "stripe_spt", SPTToken: "spt_1"}); cp == nil || cp.Status != 409 {
		t.Fatalf("concurrent Complete during Cancel must get 409, got %v", cp)
	}
	close(releaseCancel)
	if cp := <-done; cp != nil {
		t.Fatalf("Cancel failed: %v", cp)
	}

	// PaymentIntent.IsRefunded detects expanded refunded charges.
	pi := &PaymentIntent{LatestCharge: json.RawMessage(`{"id":"ch_1","refunded":true,"amount_refunded":500}`)}
	if !pi.IsRefunded() || pi.ChargeID() != "ch_1" {
		t.Fatalf("IsRefunded=%v ChargeID=%q", pi.IsRefunded(), pi.ChargeID())
	}
}

func TestUltraReviewFixesFailedFulfillmentsAndSameOrigin(t *testing.T) {
	if !sameOriginURL("http://127.0.0.1:8089", "http://127.0.0.1:8089/wp-json") {
		t.Fatal("sameOriginURL must match identical scheme/host/port")
	}
	if sameOriginURL("https://external-woo.example.com", "http://127.0.0.1:8089") {
		t.Fatal("sameOriginURL must reject external host (never leak bypass token)")
	}

	c := newTestCommerceCore(t, nil, nil)
	ctx := context.Background()
	now := store.Now()
	// Canceled session with mark_paid_failed must NOT auto-resolve.
	s := &Session{ID: "cs_mpf", Protocol: ProtoACP, ActorHash: "h", State: StateCanceled, Currency: "USD", ExpiresAt: now + 600}
	if err := saveSession(ctx, c.DB, s); err != nil {
		t.Fatal(err)
	}
	_, err := c.DB.ExecContext(ctx, `INSERT INTO failed_fulfillments (checkout_session_id, payment_intent_id, stage, payload_json, next_retry_at, created_at)
		VALUES ('cs_mpf', 'pi_1', 'mark_paid_failed', '{}', ?, ?),
		       ('cs_x402', 'x402:0xmissing', 'auto_refund_failed', '{}', ?, ?)`, now-10, now-10, now-10, now-10)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RetryFailedFulfillments(ctx); err != nil {
		t.Fatal(err)
	}
	var open int
	if err := c.DB.QueryRowContext(ctx, `SELECT count(*) FROM failed_fulfillments WHERE resolved = 0`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 2 {
		t.Fatalf("expected both mark_paid_failed (canceled session) and missing x402 refund_ledger to stay open, got open=%d", open)
	}
}

func TestUltraReview2CommerceFixes(t *testing.T) {
	// 1. Multi-offer JSON-LD product with parent-level SKU produces distinct offer_ids.
	htmlDoc := []byte(`<html><head><script type="application/ld+json">{
		"@type":"Product","name":"Tee","sku":"TEE-1",
		"offers":[
			{"@type":"Offer","price":"19.00","priceCurrency":"USD","availability":"https://schema.org/InStock"},
			{"@type":"Offer","price":"21.00","priceCurrency":"USD","availability":"https://schema.org/InStock"}
		]
	}</script></head></html>`)
	offers := ExtractJSONLD(htmlDoc, "https://shop.example.test/tee", "USD")
	if len(offers) != 2 || offers[0].OfferID == offers[1].OfferID {
		t.Fatalf("expected 2 distinct offers, got %+v", offers)
	}

	// 2. Transient idempotency responses are never cached.
	for _, r := range []IdemResponse{
		{Status: 409, Body: []byte(`{"code":"conflict"}`)},
		{Status: 429, Body: []byte(`{"code":"rate_limited"}`)},
		{Status: 200, Headers: map[string]string{"Retry-After": "5"}, Body: []byte(`{}`)},
		{Status: 200, Body: []byte(`{"status":"complete_in_progress"}`)},
		{Status: 200, Body: []byte(`{"messages":[{"code":"conflict"}]}`)},
	} {
		if !isTransientIdem(r) {
			t.Errorf("expected transient response to be skipped from idempotency cache: %+v", r)
		}
	}

	// 3. Currency mismatch in Create() is rejected and rolled back.
	c := newTestCommerceCore(t, []Offer{
		{OfferID: "p1", Title: "Book", PriceMinor: 1000, Currency: "USD", Availability: "in_stock", SourceURL: "https://shop.example.test/p1"},
	}, nil)
	ctx := context.Background()
	actor := Actor{Protocol: ProtoACP, ID: "actor1"}
	if _, p := c.Create(ctx, actor, SessionInput{
		Lines: []LineInput{{OfferID: "p1", Quantity: 1}}, LinesSet: true, Currency: "EUR",
	}); p == nil || p.Status != 400 {
		t.Fatalf("expected 400 for EUR on USD store, got %v", p)
	}
	var sessCount int
	_ = c.DB.QueryRowContext(ctx, `SELECT count(*) FROM checkout_sessions`).Scan(&sessCount)
	if sessCount != 0 {
		t.Fatalf("failed currency Create left %d rows behind", sessCount)
	}

	// 4. recordFailure deduplicates unresolved incidents for the same (session, stage).
	s := &Session{ID: "cs_dedup", UpstreamOrderID: "101", PaymentIntentID: "pi_1"}
	_ = recordFailure(ctx, c.DB, s, "auto_refund_failed", "err1", map[string]string{"a": "1"})
	_ = recordFailure(ctx, c.DB, s, "auto_refund_failed", "err2", map[string]string{"a": "2"})
	var ffCount int
	var lastErr string
	if err := c.DB.QueryRowContext(ctx, `SELECT count(*), max(last_error) FROM failed_fulfillments WHERE checkout_session_id='cs_dedup'`).Scan(&ffCount, &lastErr); err != nil {
		t.Fatal(err)
	}
	if ffCount != 1 || lastErr != "err2" {
		t.Fatalf("recordFailure dedup failed: count=%d lastErr=%q", ffCount, lastErr)
	}

	// 5. Buffered WooCommerce webhook in kv is applied inside finish().
	s2 := &Session{ID: "cs_woo_buf", Protocol: ProtoACP, ActorHash: "h", State: StateProcessing, SagaStep: StepMarkPaid,
		Currency: "USD", UpstreamOrderID: "777", ExpiresAt: store.Now() + 600, Totals: Totals{Total: 1000}}
	if err := saveSession(ctx, c.DB, s2); err != nil {
		t.Fatal(err)
	}
	_ = c.DB.SetKV(ctx, pendingWooKey("777"), `{"delivery_id":"del_777","status":"shipped"}`)
	fin, p := c.finish(ctx, s2)
	if p != nil || fin == nil || fin.Order == nil || fin.Order.Status != OrderShipped {
		t.Fatalf("expected buffered WooCommerce shipped status applied in finish(), got order=%+v p=%v", fin, p)
	}
}
