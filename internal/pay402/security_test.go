package pay402

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	x402 "github.com/x402-foundation/x402/go/v2"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/store"
)

type failingFac struct{}

func (failingFac) Verify(context.Context, []byte, []byte) (*x402.VerifyResponse, error) {
	return &x402.VerifyResponse{IsValid: true}, nil
}
func (failingFac) Settle(context.Context, []byte, []byte) (*x402.SettleResponse, error) {
	return &x402.SettleResponse{Success: false, ErrorReason: reasonSettlementPending, Transaction: "0xpending"}, nil
}

func newTestEngine(t *testing.T, rules []config.X402Rule) *Engine {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(context.Background(), filepath.Join(dir, "site.db"), "s1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := &config.X402{
		Enabled:             true,
		Preset:              "base-sepolia-usdc",
		PayTo:               "0x1111111111111111111111111111111111111111",
		MaxInflightPerPayer: 1,
		VoucherTTLHours:     168,
		VoucherSecretFile:   filepath.Join(dir, "voucher.key"),
		Rules:               rules,
	}
	old := NewFacilitator
	NewFacilitator = func(config.Facilitator) (Facilitator, error) { return failingFac{}, nil }
	t.Cleanup(func() { NewFacilitator = old })
	e, err := NewEngine("s1", cfg, db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestMatchHTTPCanonicalAndTrailingSlashMirrors(t *testing.T) {
	e := newTestEngine(t, []config.X402Rule{
		{ID: "forecast", MatchPath: "/v1/forecast", Methods: []string{"GET"}, AmountAtomic: "1000", SettlementMode: config.SettleFirst},
		{ID: "report", MatchPath: "/reports/q4/", Methods: []string{"GET"}, AmountAtomic: "2000", SettlementMode: config.SettleFirst},
	})
	for _, p := range []string{
		"/v1/forecast",
		"/v1//forecast",
		"/v1/./forecast",
		"/v1/x/../forecast",
		"/v1/forecast/",
		"/v1/forecast.md",
		"/v1//forecast.md",
	} {
		if r := e.MatchHTTP("GET", p); r == nil || r.ID != "forecast" {
			t.Errorf("MatchHTTP(GET, %q) = %v, want rule forecast", p, r)
		}
	}
	for _, p := range []string{
		"/reports/q4/",
		"/reports/q4",
		"/reports/q4.md",
		"/reports//q4.md",
		"/reports/x/../q4.md",
	} {
		if r := e.MatchHTTP("GET", p); r == nil || r.ID != "report" {
			t.Errorf("MatchHTTP(GET, %q) = %v, want rule report", p, r)
		}
	}
}

func TestClaimVoucherIsAtomicAndBlocksConcurrentRefund(t *testing.T) {
	e := newTestEngine(t, nil)
	ctx := context.Background()
	now := store.Now()
	res, err := e.DB.ExecContext(ctx, `INSERT INTO payment_receipts
		(network, asset, payer_address, client_nonce, pay_to, amount_atomic, state, tx_hash, route_target, lease_expires_at, created_at, updated_at)
		VALUES ('eip155:84532','0xasset','0xpayer','0xnonce','0xpayto','1000','settled','0xtx','GET /v1/x',0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	rcptID, _ := res.LastInsertId()
	tok, err := e.IssueVoucher(ctx, rcptID, "0xpayer", "GET /v1/x", "")
	if err != nil {
		t.Fatal(err)
	}

	// Concurrent claims: exactly one must succeed.
	var wg sync.WaitGroup
	wins := 0
	var mu sync.Mutex
	var claimed *Voucher
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, f := e.ClaimVoucher(ctx, tok, "GET /v1/x", "")
			if f == nil && v != nil {
				mu.Lock()
				wins++
				claimed = v
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 || claimed == nil {
		t.Fatalf("expected exactly 1 concurrent voucher claim, got %d", wins)
	}
	// While claimed ('redeeming'), refund must be refused.
	if _, err := e.RequestRefund(ctx, tok); err != ErrVoucherNotRefundable {
		t.Fatalf("RequestRefund while redeeming: got %v, want ErrVoucherNotRefundable", err)
	}
	// Release restores active state; refund now succeeds.
	e.ReleaseVoucher(ctx, claimed.ID)
	if id, err := e.RequestRefund(ctx, tok); err != nil || id == 0 {
		t.Fatalf("RequestRefund after release: id=%d err=%v", id, err)
	}
	// Claim after refund is rejected.
	if _, f := e.ClaimVoucher(ctx, tok, "GET /v1/x", ""); f == nil {
		t.Fatal("ClaimVoucher succeeded after refund")
	}
}

func TestExhaustedSettlementPendingMovesToRefundLedger(t *testing.T) {
	e := newTestEngine(t, nil)
	ctx := context.Background()
	now := store.Now()
	res, err := e.DB.ExecContext(ctx, `INSERT INTO payment_receipts
		(network, asset, payer_address, client_nonce, pay_to, amount_atomic, state, tx_hash, route_target, lease_expires_at, created_at, updated_at)
		VALUES ('eip155:84532','0xasset','0xpayer','0xnonce2','0xpayto','1000','settlement_pending','0xpending','GET /v1/x',0,?,?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}
	rcptID, _ := res.LastInsertId()
	_, err = e.DB.ExecContext(ctx, `INSERT INTO receipt_payloads (receipt_id, x402_version, payload_json, requirements_json, req_body_hash, settle_attempts, created_at)
		VALUES (?, 2, '{}', '{}', '', ?, ?)`, rcptID, maxReconciles-1, now)
	if err != nil {
		t.Fatal(err)
	}
	e.ReconcilePending(ctx)
	var reason, status string
	if err := e.DB.QueryRowContext(ctx, `SELECT reason, status FROM refund_ledger WHERE receipt_id=?`, rcptID).Scan(&reason, &status); err != nil {
		t.Fatalf("expected refund_ledger entry after maxReconciles: %v", err)
	}
	if reason != "settlement_unconfirmed" || status != "refund_due" {
		t.Fatalf("got reason=%q status=%q", reason, status)
	}
}

func TestAllowedMethodsForPathBlocksUnmatchedMethods(t *testing.T) {
	e := newTestEngine(t, []config.X402Rule{
		{ID: "article", MatchPath: "/premium/article", Methods: []string{"GET", "HEAD"}, AmountAtomic: "1000"},
		{ID: "api_get", MatchPath: "/api/item", Methods: []string{"GET"}, AmountAtomic: "1000"},
		{ID: "api_post", MatchPath: "/api/item", Methods: []string{"POST"}, AmountAtomic: "5000"},
	})
	if r := e.MatchHTTP("POST", "/premium/article"); r != nil {
		t.Fatalf("POST should not match GET/HEAD rule, got %v", r)
	}
	allowed := e.AllowedMethodsForPath("/premium/article")
	if len(allowed) != 2 || allowed[0] != "GET" || allowed[1] != "HEAD" {
		t.Fatalf("AllowedMethodsForPath(/premium/article) = %v, want [GET HEAD]", allowed)
	}
	if allowed := e.AllowedMethodsForPath("/premium//article/"); len(allowed) != 2 {
		t.Fatalf("AllowedMethodsForPath canonicalized = %v, want [GET HEAD]", allowed)
	}
	if allowed := e.AllowedMethodsForPath("/api/item"); len(allowed) != 2 || allowed[0] != "GET" || allowed[1] != "POST" {
		t.Fatalf("AllowedMethodsForPath(/api/item) = %v, want [GET POST]", allowed)
	}
	if allowed := e.AllowedMethodsForPath("/free/page"); len(allowed) != 0 {
		t.Fatalf("AllowedMethodsForPath(/free/page) = %v, want empty", allowed)
	}
	// CORS preflight OPTIONS is recognized while bare OPTIONS is not.
	preflight, _ := http.NewRequest(http.MethodOptions, "https://example.test/premium/article", nil)
	preflight.Header.Set("Origin", "https://app.example.test")
	preflight.Header.Set("Access-Control-Request-Method", "GET")
	if !isCORSPreflight(preflight) {
		t.Fatal("expected CORS preflight OPTIONS to be recognized")
	}
	bareOpt, _ := http.NewRequest(http.MethodOptions, "https://example.test/premium/article", nil)
	if isCORSPreflight(bareOpt) {
		t.Fatal("bare OPTIONS without Origin/ACRM must not be treated as CORS preflight")
	}
}
