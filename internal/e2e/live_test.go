//go:build conformance_live

package e2e

// Live release gate (SPEC §8.2.2), built only with -tags conformance_live and run by
// `make conformance-live`, which refuses to start (exit 2) without the variables
// below. Under a plain `go test -tags conformance_live` missing variables skip the
// test; a skip is never reported as a pass by the Make target.

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/evm"
	"github.com/ronskii2/agentgate/internal/pay402"
)

func liveEnv(t *testing.T, names ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, n := range names {
		v := os.Getenv(n)
		if v == "" {
			t.Skipf("live test: %s is not set (make conformance-live requires it)", n)
		}
		out[n] = v
	}
	return out
}

func walletFromHex(t *testing.T, h string) Wallet {
	t.Helper()
	k, err := crypto.HexToECDSA(strings.TrimPrefix(h, "0x"))
	if err != nil {
		t.Fatalf("X402_TEST_BUYER_KEY: %v", err)
	}
	return Wallet{Key: k, Hex: hex.EncodeToString(crypto.FromECDSA(k)), Address: crypto.PubkeyToAddress(k.PublicKey).Hex()}
}

// P4.13: a real x402 payment on Base Sepolia through the public testnet
// facilitator; the USDC EIP-712 domain name on Sepolia is "USDC".
func TestLiveX402BaseSepolia(t *testing.T) {
	env := liveEnv(t, "BASE_SEPOLIA_RPC_URL", "X402_TEST_BUYER_KEY")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tok := evm.Presets["base-sepolia-usdc"]
	res, err := evm.CheckToken(ctx, env["BASE_SEPOLIA_RPC_URL"], tok)
	if err != nil || len(res.Mismatches) != 0 {
		t.Fatalf("Base Sepolia USDC contract: %v %v", err, res)
	}
	buyer := walletFromHex(t, env["X402_TEST_BUYER_KEY"])
	payTo := os.Getenv("X402_TEST_PAY_TO")
	if payTo == "" {
		payTo = buyer.Address // pay to self: the test wallet keeps its USDC
	}
	// Any public facilitator that supports x402 v2 "exact" on eip155:84532 works;
	// the default is the reference one (it needs Base Sepolia ETH for gas).
	facilitator := os.Getenv("X402_TEST_FACILITATOR_URL")
	if facilitator == "" {
		facilitator = "https://x402.org/facilitator"
	}
	o := NewOrigin(t)
	o.Handlers["GET /api/v1/live"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"live":true}`)
	}
	g := Start(t, o.URL, fmt.Sprintf(`content:
  enabled: false
x402:
  enabled: true
  dry_run: false
  preset: "base-sepolia-usdc"
  pay_to: %q
  upstream_timeout: "10s"
  facilitator:
    driver: "x402_testnet"
    url: %q
  rules:
    - id: live
      match_path: "/api/v1/live"
      methods: ["GET"]
      amount_atomic: "1000"
      settlement_mode: "settle_first"
`, payTo, facilitator))
	_, port, _ := net.SplitHostPort(g.Addr)
	x := &x402Env{g: g, o: o, base: "http://" + g.Host + ":" + port, engine: pay402.EngineFor(g.Site())}
	client := x.payingClient(t, buyer, false)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, x.base+"/api/v1/live", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(body, `"live":true`) {
		t.Fatalf("paid request: %d %s", resp.StatusCode, body)
	}
	pr := decodeB64JSON(t, resp.Header.Get(pay402.HeaderPaymentResponse))
	validate(t, "SettleResponseV2", pr)
	txHash, _ := pr["transaction"].(string)
	if pr["success"] != true || !strings.HasPrefix(txHash, "0x") {
		t.Fatalf("settlement: %v", pr)
	}
	t.Logf("settled on Base Sepolia: transaction %s, payer %s, pay_to %s", txHash, buyer.Address, payTo)
	// The transfer is on chain.
	deadline := time.Now().Add(2 * time.Minute)
	for {
		status, err := txStatus(ctx, env["BASE_SEPOLIA_RPC_URL"], txHash)
		if err == nil && status == "0x1" {
			break
		}
		if err == nil && status == "0x0" {
			t.Fatalf("transaction %s reverted", txHash)
		}
		if time.Now().After(deadline) {
			t.Fatalf("transaction %s not confirmed: %v", txHash, err)
		}
		time.Sleep(3 * time.Second)
	}
	var state string
	_ = g.Site().DB.QueryRow(`SELECT state FROM payment_receipts ORDER BY id DESC LIMIT 1`).Scan(&state)
	if state != "settled" {
		t.Fatalf("receipt state %s", state)
	}
}

func txStatus(ctx context.Context, rpc, tx string) (string, error) {
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "eth_getTransactionReceipt", "params": []string{tx}})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, rpc, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Result *struct {
			Status string `json:"status"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Result == nil {
		return "", fmt.Errorf("pending")
	}
	return out.Result.Status, nil
}

// P4.14: a WooCommerce test store and Stripe test mode end to end: totals match,
// the charge id lands in transaction_id, and a WooCommerce refund with
// api_refund:true succeeds (the Stripe gateway finds the transaction).
func TestLiveWooCommerceStripe(t *testing.T) {
	env := liveEnv(t, "STRIPE_RESTRICTED_TEST_KEY", "WOO_TEST_BASE_URL", "WOO_TEST_CONSUMER_KEY", "WOO_TEST_CONSUMER_SECRET")
	if !strings.HasPrefix(env["STRIPE_RESTRICTED_TEST_KEY"], "rk_test_") {
		t.Fatal("STRIPE_RESTRICTED_TEST_KEY must be a restricted test key (rk_test_…)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t.Setenv("ACP_KEYS", acpKey)
	g := Start(t, env["WOO_TEST_BASE_URL"], fmt.Sprintf(`content:
  enabled: false
commerce:
  enabled: true
  protocols: ["acp"]
  merchant:
    legal_name: "AgentGate Live Test"
    display_name: "AgentGate Live Test"
    support_email: "support@example.com"
    terms_url: "https://example.com/terms"
    privacy_url: "https://example.com/privacy"
    return_policy_url: "https://example.com/returns"
    shipping_countries: ["US"]
  driver: "woocommerce"
  woocommerce:
    base_url: %q
    consumer_key_env: "WOO_TEST_CONSUMER_KEY"
    consumer_secret_env: "WOO_TEST_CONSUMER_SECRET"
  acp:
    allowed_keys_env: "ACP_KEYS"
  stripe:
    enabled: true
    restricted_key_env: "STRIPE_RESTRICTED_TEST_KEY"
`, env["WOO_TEST_BASE_URL"]))
	s := &shop{t: t, g: g}
	n, err := s.core().SyncCatalog(ctx)
	if err != nil || n == 0 {
		t.Fatalf("catalog sync from the test store: %d %v", n, err)
	}
	offer := os.Getenv("WOO_TEST_OFFER_ID")
	if offer == "" {
		_ = g.Site().DB.QueryRow(`SELECT offer_id FROM offers WHERE availability = 'in_stock' ORDER BY price_minor LIMIT 1`).Scan(&offer)
	}
	_, cs := s.acp("POST", "/checkout_sessions", newIdem(), map[string]any{"currency": "usd", "line_items": []map[string]any{{"id": offer, "quantity": 1}},
		"fulfillment_details": shippingDetails()})
	id, _ := cs["id"].(string)
	if id == "" {
		t.Fatalf("create: %v", cs)
	}
	if opts, _ := cs["fulfillment_options"].([]any); len(opts) > 0 && cs["status"] != "ready_for_payment" {
		first := opts[0].(map[string]any)
		_, cs = s.acp("POST", "/checkout_sessions/"+id, newIdem(), map[string]any{"selected_fulfillment_options": []map[string]any{{
			"type": first["type"], "option_id": first["id"], "item_ids": []string{"li_" + offer}}}})
	}
	if cs["status"] != "ready_for_payment" {
		t.Fatalf("session not ready: %v", cs)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSession", cs)
	total := int64(totalOf(cs))
	spt := os.Getenv("STRIPE_TEST_SPT")
	if spt == "" {
		spt = createTestSPT(t, ctx, env["STRIPE_RESTRICTED_TEST_KEY"], total)
	}
	_, done := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), map[string]any{"payment_data": map[string]any{"handler_id": "card_tokenized",
		"instrument": map[string]any{"type": "card", "credential": map[string]any{"type": "spt", "token": spt}}}})
	if done["status"] != "completed" {
		t.Fatalf("complete: %v", done)
	}
	validateProto(t, "acp-checkout.json#/$defs/CheckoutSessionWithOrder", done)
	var upstream string
	_ = g.Site().DB.QueryRow(`SELECT upstream_order_id FROM orders ORDER BY created_at DESC LIMIT 1`).Scan(&upstream)
	order := wooREST(t, ctx, env, http.MethodGet, "/orders/"+upstream, nil)
	if order["status"] != "processing" || !strings.HasPrefix(fmt.Sprint(order["transaction_id"]), "ch_") {
		t.Fatalf("Woo order: status %v transaction_id %v", order["status"], order["transaction_id"])
	}
	if got, _ := commerce.ParseDecimal(fmt.Sprint(order["total"]), 2); got != total {
		t.Fatalf("Woo total %v != session total %d", order["total"], total)
	}
	refund := wooREST(t, ctx, env, http.MethodPost, "/orders/"+upstream+"/refunds", map[string]any{
		"amount": commerce.FormatDecimal(total, 2), "api_refund": true, "reason": "AgentGate conformance-live"})
	if refund["id"] == nil {
		t.Fatalf("refund: %v", refund)
	}
	if strings.Contains(fmt.Sprint(refund), "Transaction ID is missing") {
		t.Fatalf("refund could not find the Stripe transaction: %v", refund)
	}
	// The refund reached Stripe.
	charge := fmt.Sprint(order["transaction_id"])
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.stripe.com/v1/refunds?charge="+url.QueryEscape(charge), nil)
	req.Header.Set("Authorization", "Bearer "+env["STRIPE_RESTRICTED_TEST_KEY"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var refunds struct {
		Data []struct {
			Status string `json:"status"`
			Amount int64  `json:"amount"`
		} `json:"data"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&refunds) != nil || len(refunds.Data) == 0 {
		t.Fatalf("Stripe refunds for %s: HTTP %d (the restricted key needs Refunds: read)", charge, resp.StatusCode)
	}
	if st := refunds.Data[0].Status; (st != "succeeded" && st != "pending") || refunds.Data[0].Amount != total {
		t.Fatalf("Stripe refund: status %s amount %d, want succeeded/pending %d", st, refunds.Data[0].Amount, total)
	}
}

// createTestSPT uses Stripe's sandbox test helper (stripe-woocommerce digest §1.4).
func createTestSPT(t *testing.T, ctx context.Context, key string, amount int64) string {
	t.Helper()
	f := url.Values{}
	f.Set("payment_method", "pm_card_visa")
	f.Set("usage_limits[currency]", "usd")
	f.Set("usage_limits[max_amount]", strconv.FormatInt(amount, 10))
	f.Set("usage_limits[expires_at]", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.stripe.com/v1/test_helpers/shared_payment/granted_tokens", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Stripe-Version", "2026-09-30.preview")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		ID string `json:"id"`
	}
	if resp.StatusCode != 200 || json.Unmarshal(raw, &out) != nil || out.ID == "" {
		t.Fatalf("Stripe test SPT helper: HTTP %d (set STRIPE_TEST_SPT if the restricted key cannot call test helpers)", resp.StatusCode)
	}
	return out.ID
}

func wooREST(t *testing.T, ctx context.Context, env map[string]string, method, path string, in any) map[string]any {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(env["WOO_TEST_BASE_URL"], "/")+"/wp-json/wc/v3"+path, body)
	commerce.WooAuthorize(req, env["WOO_TEST_CONSUMER_KEY"], env["WOO_TEST_CONSUMER_SECRET"])
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode/100 != 2 {
		t.Fatalf("Woo %s %s: HTTP %d %v", method, path, resp.StatusCode, out["message"])
	}
	return out
}
