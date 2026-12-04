package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	x402 "github.com/x402-foundation/x402/go/v2"
	x402http "github.com/x402-foundation/x402/go/v2/http"
	evmclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	evmv1client "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/v1/client"
	evmsigners "github.com/x402-foundation/x402/go/v2/signers/evm"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/pay402"
)

const x402SiteYAML = `content:
  enabled: false
identity:
  verify_search_rdns: true
x402:
  enabled: true
  dry_run: false
  preset: "base-sepolia-usdc"
  pay_to: "%s"
  max_buffered_response_bytes: 65536
  upstream_timeout: "2s"
  facilitator:
    driver: "http_facilitator"
    url: "%s"
  rules:
    - id: market_report
      match_path: "/api/v1/market-report"
      methods: ["GET"]
      amount_atomic: "50000"
      settlement_mode: "verify_then_settle"
    - id: big
      match_path: "/api/v1/big"
      amount_atomic: "1000"
      settlement_mode: "verify_then_settle"
    - id: flaky
      match_path: "/api/v1/flaky"
      amount_atomic: "1000"
      settlement_mode: "verify_then_settle"
    - id: jobs
      match_path: "/api/v1/jobs"
      methods: ["POST"]
      amount_atomic: "20000"
      settlement_mode: "settle_first"
`

type x402Env struct {
	g        *Gateway
	o        *Origin
	f        *MockFacilitator
	merchant Wallet
	base     string
	engine   *pay402.Engine
}

func startX402(t *testing.T) *x402Env {
	t.Helper()
	return startX402With(t, "")
}

func startX402With(t *testing.T, globalExtra string) *x402Env {
	t.Helper()
	o := NewOrigin(t)
	f := NewMockFacilitator(t)
	m := NewWallet(t)
	g := StartFull(t, o.URL, globalExtra, fmt.Sprintf(x402SiteYAML, m.Address, f.URL), nil)
	_, port, _ := net.SplitHostPort(g.Addr)
	e := pay402.EngineFor(g.Site())
	if e == nil {
		t.Fatal("x402 engine not registered")
	}
	return &x402Env{g: g, o: o, f: f, merchant: m, base: "http://" + g.Host + ":" + port, engine: e}
}

// dialer routes every request to the gateway listener while keeping the site host.
func (x *x402Env) transport() *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, x.g.Addr)
	}}
}

type stripV2 struct{ base http.RoundTripper }

func (s stripV2) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(r)
	if resp != nil {
		resp.Header.Del(pay402.HeaderPaymentRequired)
	}
	return resp, err
}

// payingClient returns an http.Client that pays with the official x402 Go client.
// v1only hides the v2 header so that the client falls back to the v1 body.
func (x *x402Env) payingClient(t *testing.T, w Wallet, v1only bool, wrap ...func(http.RoundTripper) http.RoundTripper) *http.Client {
	t.Helper()
	signer, err := evmsigners.NewClientSignerFromPrivateKey(w.Hex)
	if err != nil {
		t.Fatal(err)
	}
	c := x402.Newx402Client().
		Register("eip155:84532", evmclient.NewExactEvmScheme(signer, nil)).
		RegisterV1("base-sepolia", evmv1client.NewExactEvmSchemeV1(signer))
	var rt http.RoundTripper = x.transport()
	if v1only {
		rt = stripV2{rt}
	}
	for _, f := range wrap {
		rt = f(rt)
	}
	return x402http.WrapHTTPClientWithPayment(&http.Client{Transport: rt, Timeout: 20 * time.Second}, x402http.Newx402HTTPClient(c))
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return string(b)
}

func decodeB64JSON(t *testing.T, h string) map[string]any {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(h)
	if err != nil {
		t.Fatalf("header is not standard base64: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("header JSON: %v", err)
	}
	return m
}

var (
	schemaOnce sync.Once
	schemas    *jsonschema.Schema
	schemaComp *jsonschema.Compiler
)

// validate checks v against a $def of testdata/specs/schemas/x402.schema.json.
func validate(t *testing.T, def string, v any) {
	t.Helper()
	schemaOnce.Do(func() {
		_, file, _, _ := runtime.Caller(0)
		p := filepath.Join(filepath.Dir(file), "..", "..", "testdata", "specs", "schemas", "x402.schema.json")
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		schemaComp = jsonschema.NewCompiler()
		if err := schemaComp.AddResource("x402.schema.json", doc); err != nil {
			t.Fatal(err)
		}
	})
	sch, err := schemaComp.Compile("x402.schema.json#/$defs/" + def)
	if err != nil {
		t.Fatal(err)
	}
	// Round-trip through JSON so that typed values become generic.
	b, _ := json.Marshal(v)
	inst, _ := jsonschema.UnmarshalJSON(strings.NewReader(string(b)))
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("%s does not match the frozen x402 schema: %v\n%s", def, err, b)
	}
}

type fakeRDNS struct{}

func (fakeRDNS) LookupAddr(context.Context, string) ([]string, error) {
	return []string{"crawl-66-249-66-1.googlebot.com."}, nil
}
func (fakeRDNS) LookupHost(context.Context, string) ([]string, error) {
	return []string{"127.0.0.1"}, nil
}

func TestX402PaymentRequiredForEveryClient(t *testing.T) {
	x := startX402(t)
	// Verified search bot: FCrDNS succeeds through the fake resolver.
	x.g.Site().Ident = access.NewIdentifier(access.Options{VerifySearchRDNS: true, Resolver: fakeRDNS{}})
	cases := map[string]string{
		"browser":  "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0",
		"telegram": "TelegramBot (like TwitterBot)",
		"google":   "Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)",
	}
	for name, ua := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "google" {
				id := x.g.Site().Ident.Identify(context.Background(), ua, mustAddr("127.0.0.1"))
				if id.Class != access.ClassSearch || id.Tier != access.TierSearchVerified {
					t.Fatalf("search bot not verified: %+v", id)
				}
			}
			for _, path := range []string{"/api/v1/market-report", "/api/v1/market-report.md"} {
				resp, body := x.g.Get(path, map[string]string{"User-Agent": ua})
				if resp.StatusCode != http.StatusPaymentRequired {
					t.Fatalf("%s %s: status %d, want 402", ua, path, resp.StatusCode)
				}
				if resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("402 must be no-store")
				}
				pr := decodeB64JSON(t, resp.Header.Get(pay402.HeaderPaymentRequired))
				validate(t, "PaymentRequiredV2", pr)
				var v1 map[string]any
				json.Unmarshal([]byte(body), &v1)
				validate(t, "PaymentRequirementsResponseV1", v1)
				acc := pr["accepts"].([]any)[0].(map[string]any)
				extra := acc["extra"].(map[string]any)
				if acc["network"] != "eip155:84532" || acc["amount"] != "50000" || extra["name"] != "USDC" || extra["version"] != "2" {
					t.Fatalf("requirements: %v", acc)
				}
				if _, ok := extra["paymentFlow"]; ok {
					t.Fatalf("verify_then_settle is the default authorization flow; paymentFlow must be absent")
				}
				if v1["accepts"].([]any)[0].(map[string]any)["network"] != "base-sepolia" {
					t.Fatalf("v1 network name: %v", v1)
				}
			}
		})
	}
	if x.o.Hits.Load() != 0 {
		t.Fatalf("origin was reached %d times without payment", x.o.Hits.Load())
	}
}

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func TestX402NativeClientV2AndV1(t *testing.T) {
	for _, v1 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v1only=%v", v1), func(t *testing.T) {
			x := startX402(t)
			buyer := NewWallet(t)
			x.f.Fund(buyer.Address, 1_000_000)
			c := x.payingClient(t, buyer, v1)
			resp, err := c.Get(x.base + "/api/v1/market-report")
			if err != nil {
				t.Fatal(err)
			}
			body := readAll(t, resp)
			if resp.StatusCode != 200 || body != `{"report":"paid data"}` {
				t.Fatalf("status %d body %q", resp.StatusCode, body)
			}
			hdr := pay402.HeaderPaymentResponse
			def := "SettleResponseV2"
			if v1 {
				hdr, def = pay402.HeaderXPaymentResponse, "SettlementResponseV1"
			}
			sr := decodeB64JSON(t, resp.Header.Get(hdr))
			validate(t, def, sr)
			if sr["success"] != true || !strings.EqualFold(sr["payer"].(string), buyer.Address) {
				t.Fatalf("settlement: %v", sr)
			}
			if x.f.Balance(buyer.Address) != 950_000 {
				t.Fatalf("balance %d", x.f.Balance(buyer.Address))
			}
			last := x.o.Last("/api/v1/market-report")
			if last.Header.Get("Payment-Signature") != "" || last.Header.Get("X-Payment") != "" {
				t.Fatalf("payment header leaked to origin")
			}
			var state string
			x.g.Site().DB.QueryRow(`SELECT state FROM payment_receipts`).Scan(&state)
			if state != pay402.StateSettled {
				t.Fatalf("receipt state %q", state)
			}
			var n int
			x.g.Site().DB.QueryRow(`SELECT count(*) FROM receipt_payloads`).Scan(&n)
			if n != 0 {
				t.Fatalf("payload kept after settlement")
			}
		})
	}
}

func TestX402ConcurrentDrainExactlyOneServed(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 50_000) // balance for exactly one request
	x.f.SettleDelay = 50 * time.Millisecond
	var ok, paymentRequired, other atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := x.payingClient(t, buyer, false)
			resp, err := c.Get(x.base + "/api/v1/market-report")
			if err != nil {
				other.Add(1)
				return
			}
			body := readAll(t, resp)
			switch {
			case resp.StatusCode == 200 && strings.Contains(body, "paid data"):
				ok.Add(1)
			case resp.StatusCode == 402 && !strings.Contains(body, "paid data"):
				paymentRequired.Add(1)
			default:
				other.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || paymentRequired.Load() != 19 || other.Load() != 0 {
		t.Fatalf("served=%d 402=%d other=%d; want exactly 1 served", ok.Load(), paymentRequired.Load(), other.Load())
	}
	if x.f.Balance(buyer.Address) != 0 {
		t.Fatalf("balance %d", x.f.Balance(buyer.Address))
	}
	var settled int
	x.g.Site().DB.QueryRow(`SELECT count(*) FROM payment_receipts WHERE state='settled'`).Scan(&settled)
	if settled != 1 {
		t.Fatalf("settled receipts %d", settled)
	}
}

func TestX402FailedSettleNeverLeaks(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	x.f.SetMode("fail")
	c := x.payingClient(t, buyer, false)
	resp, err := c.Get(x.base + "/api/v1/market-report")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != 402 || strings.Contains(body, "paid data") {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	if x.o.Hits.Load() != 1 {
		t.Fatalf("origin hits %d (the response must have been fetched and then withheld)", x.o.Hits.Load())
	}
	sr := decodeB64JSON(t, resp.Header.Get(pay402.HeaderPaymentResponse))
	validate(t, "SettleResponseV2", sr)
	if sr["success"] != false || sr["errorReason"] != "invalid_exact_evm_transaction_failed" {
		t.Fatalf("settlement response %v", sr)
	}
	var state string
	x.g.Site().DB.QueryRow(`SELECT state FROM payment_receipts`).Scan(&state)
	if state != pay402.StateFailedSettle {
		t.Fatalf("state %q", state)
	}
}

func TestX402SettlementPendingThenReconciled(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	x.f.SetMode("pending")
	c := x.payingClient(t, buyer, false)
	resp, err := c.Get(x.base + "/api/v1/market-report")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != 402 || strings.Contains(body, "paid data") {
		t.Fatalf("pending must not release data: %d %q", resp.StatusCode, body)
	}
	sr := decodeB64JSON(t, resp.Header.Get(pay402.HeaderPaymentResponse))
	validate(t, "SettleResponseV2", sr)
	if sr["errorReason"] != "settlement_pending" || sr["transaction"] == "" {
		t.Fatalf("pending response %v", sr)
	}
	voucher := resp.Header.Get(pay402.HeaderRetryVoucher)
	if voucher == "" {
		t.Fatal("pending settlement must carry a retry voucher")
	}
	// Not redeemable while pending.
	r2, _ := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderRetryVoucher: voucher})
	if r2.StatusCode != 402 {
		t.Fatalf("voucher redeemed while pending: %d", r2.StatusCode)
	}
	// The chain confirms; the reaper reconciles.
	x.f.SetMode("ok")
	x.engine.RunCollectors(context.Background())
	var state string
	x.g.Site().DB.QueryRow(`SELECT state FROM payment_receipts`).Scan(&state)
	if state != pay402.StateSettled {
		t.Fatalf("state after reconcile %q", state)
	}
	r3, b3 := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderRetryVoucher: voucher})
	if r3.StatusCode != 200 || b3 != `{"report":"paid data"}` {
		t.Fatalf("voucher redemption: %d %q", r3.StatusCode, b3)
	}
	r4, _ := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderRetryVoucher: voucher})
	if r4.StatusCode != http.StatusGone {
		t.Fatalf("voucher reused: %d", r4.StatusCode)
	}
}

func TestX402SettleFirstVoucherAndRefund(t *testing.T) {
	metricsAddr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	x := startX402With(t, "metrics_listen: \""+metricsAddr+"\"")
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	var calls atomic.Int64
	var keys sync.Map
	x.o.Handlers["POST /api/v1/jobs"] = func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		keys.Store(n, r.Header.Get("Idempotency-Key")+"|"+r.Header.Get("X-AgentGate-Paid")+"|"+r.Header.Get("X-AgentGate-Payer")+"|"+string(b))
		if n == 1 || n == 3 {
			http.Error(w, "backend down", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"job":"accepted"}`)
	}
	c := x.payingClient(t, buyer, false)
	// 402 advertises the upfront flow.
	r0, _ := x.g.Do("POST", "/api/v1/jobs", nil, strings.NewReader(`{"q":1}`))
	pr := decodeB64JSON(t, r0.Header.Get(pay402.HeaderPaymentRequired))
	if pr["accepts"].([]any)[0].(map[string]any)["extra"].(map[string]any)["paymentFlow"] != "upfront" {
		t.Fatalf("settle_first must advertise paymentFlow upfront: %v", pr)
	}
	resp, err := c.Post(x.base+"/api/v1/jobs", "application/json", strings.NewReader(`{"q":1}`))
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	voucher := resp.Header.Get(pay402.HeaderRetryVoucher)
	if resp.StatusCode != http.StatusBadGateway || voucher == "" || strings.Contains(body, "backend down") {
		t.Fatalf("upstream 5xx: %d %q voucher=%q", resp.StatusCode, body, voucher)
	}
	sr := decodeB64JSON(t, resp.Header.Get(pay402.HeaderPaymentResponse))
	if sr["success"] != true {
		t.Fatalf("payment was settled before the upstream call: %v", sr)
	}
	if x.f.Balance(buyer.Address) != 980_000 {
		t.Fatalf("balance %d", x.f.Balance(buyer.Address))
	}
	k1, _ := keys.Load(int64(1))
	parts := strings.Split(k1.(string), "|")
	if !strings.HasPrefix(parts[0], "agw_rcpt_") || parts[1] != "true" || !strings.EqualFold(parts[2], buyer.Address) || parts[3] != `{"q":1}` {
		t.Fatalf("upstream headers: %q", k1)
	}
	// Redeem: no new payment, same Idempotency-Key.
	r2, b2 := x.g.Do("POST", "/api/v1/jobs", map[string]string{pay402.HeaderRetryVoucher: voucher}, strings.NewReader(`{"q":1}`))
	if r2.StatusCode != http.StatusCreated || b2 != `{"job":"accepted"}` {
		t.Fatalf("redeem: %d %q", r2.StatusCode, b2)
	}
	k2, _ := keys.Load(int64(2))
	if strings.Split(k2.(string), "|")[0] != parts[0] {
		t.Fatalf("redemption must reuse the Idempotency-Key: %q vs %q", k2, k1)
	}
	if x.f.Balance(buyer.Address) != 980_000 || x.f.Settles.Load() != 1 {
		t.Fatalf("redemption charged again")
	}
	// A different body cannot use a voucher.
	r3, _ := x.g.Do("POST", "/api/v1/jobs", map[string]string{pay402.HeaderRetryVoucher: voucher}, strings.NewReader(`{"q":2}`))
	if r3.StatusCode == http.StatusCreated {
		t.Fatal("voucher accepted for a different body")
	}

	// Second paid call fails upstream (call 3) → voucher → client asks for a refund.
	resp, err = c.Post(x.base+"/api/v1/jobs", "application/json", strings.NewReader(`{"q":3}`))
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	v2 := resp.Header.Get(pay402.HeaderRetryVoucher)
	if resp.StatusCode != http.StatusBadGateway || v2 == "" {
		t.Fatalf("second call: %d", resp.StatusCode)
	}
	rr, rb := x.g.Do("POST", pay402.RefundPath, nil, strings.NewReader(`{"voucher":"`+v2+`"}`))
	if rr.StatusCode != 200 || !strings.Contains(rb, "refund_due") {
		t.Fatalf("refund: %d %q", rr.StatusCode, rb)
	}
	var reason, status, payer, amount string
	x.g.Site().DB.QueryRow(`SELECT reason, status, payer_address, amount_atomic FROM refund_ledger`).Scan(&reason, &status, &payer, &amount)
	if reason != "client_requested_refund" || status != "refund_due" || !strings.EqualFold(payer, buyer.Address) || amount != "20000" {
		t.Fatalf("ledger: %s %s %s %s", reason, status, payer, amount)
	}
	// A refunded voucher cannot be redeemed or refunded twice.
	if r, _ := x.g.Do("POST", pay402.RefundPath, map[string]string{pay402.HeaderRetryVoucher: v2}, nil); r.StatusCode != http.StatusConflict {
		t.Fatalf("double refund: %d", r.StatusCode)
	}
	if r, _ := x.g.Do("POST", "/api/v1/jobs", map[string]string{pay402.HeaderRetryVoucher: v2}, strings.NewReader(`{"q":3}`)); r.StatusCode != http.StatusGone {
		t.Fatalf("redeem after refund: %d", r.StatusCode)
	}
	// SPEC §5.3/§6: the refund shows up on metrics_listen.
	mr, err := http.Get("http://" + metricsAddr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	mb := readAll(t, mr)
	if !strings.Contains(mb, `agentgate_x402_refunds_due_total{site="test_site"} 1`) {
		t.Fatalf("metrics_listen does not expose the refund (%d):\n%s\n%.500s", mr.StatusCode, grepLines(mb, "agentgate_"), mb)
	}
}

func grepLines(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func TestX402VoucherExpiryMovesToRefundLedger(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	x.o.Handlers["POST /api/v1/jobs"] = func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Second) // longer than upstream_timeout (2s)
	}
	c := x.payingClient(t, buyer, false)
	resp, err := c.Post(x.base+"/api/v1/jobs", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusGatewayTimeout || resp.Header.Get(pay402.HeaderRetryVoucher) == "" {
		t.Fatalf("timeout: %d", resp.StatusCode)
	}
	db := x.g.Site().DB
	db.Exec(`UPDATE retry_vouchers SET expires_at = 1`)
	x.engine.RunCollectors(context.Background())
	var reason, vstatus string
	db.QueryRow(`SELECT reason FROM refund_ledger`).Scan(&reason)
	db.QueryRow(`SELECT status FROM retry_vouchers`).Scan(&vstatus)
	if reason != "upstream_5xx_voucher_expired" || vstatus != "moved_to_refund" {
		t.Fatalf("expiry: reason=%q voucher=%q", reason, vstatus)
	}
}

func TestX402AbortLimit(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	x.o.Handlers["/api/v1/flaky"] = func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}
	c := x.payingClient(t, buyer, false)
	for i := 0; i < pay402.AbortLimit; i++ {
		resp, err := c.Get(x.base + "/api/v1/flaky")
		if err != nil {
			t.Fatal(err)
		}
		readAll(t, resp)
		if resp.StatusCode != 500 {
			t.Fatalf("request %d: %d", i, resp.StatusCode)
		}
	}
	resp, err := c.Get(x.base + "/api/v1/flaky")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("after %d aborted requests: %d, want 429", pay402.AbortLimit, resp.StatusCode)
	}
	if x.f.Balance(buyer.Address) != 1_000_000 || x.f.Settles.Load() != 0 {
		t.Fatal("aborted requests must not be settled")
	}
}

func TestX402NotBufferableIsNeverSettled(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	x.o.Handlers["/api/v1/big"] = func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", 70000)))
	}
	c := x.payingClient(t, buyer, false)
	resp, err := c.Get(x.base + "/api/v1/big")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, "xxxx") || x.f.Settles.Load() != 0 {
		t.Fatalf("oversized: %d settles=%d", resp.StatusCode, x.f.Settles.Load())
	}
}

func TestX402ReplayAndLifetimeAndMalformed(t *testing.T) {
	x := startX402(t)
	buyer := NewWallet(t)
	x.f.Fund(buyer.Address, 1_000_000)
	var captured string
	c := x.payingClient(t, buyer, false, func(rt http.RoundTripper) http.RoundTripper { return captureRT{base: rt, out: &captured} })
	resp, err := c.Get(x.base + "/api/v1/market-report")
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != 200 || captured == "" {
		t.Fatalf("first: %d", resp.StatusCode)
	}
	// Replay of the same signed payload.
	r2, _ := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderPaymentSignature: captured})
	pr := decodeB64JSON(t, r2.Header.Get(pay402.HeaderPaymentRequired))
	if r2.StatusCode != 402 || pr["error"] != "invalid_exact_evm_nonce_already_used" {
		t.Fatalf("replay: %d %v", r2.StatusCode, pr["error"])
	}
	// Too little signature lifetime for verify_then_settle (needs upstream 2s + 35s).
	raw, _ := base64.StdEncoding.DecodeString(captured)
	var p map[string]any
	json.Unmarshal(raw, &p)
	auth := p["payload"].(map[string]any)["authorization"].(map[string]any)
	auth["validBefore"] = fmt.Sprint(time.Now().Unix() + 20)
	auth["nonce"] = "0x" + strings.Repeat("ab", 32)
	b, _ := json.Marshal(p)
	r3, _ := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderPaymentSignature: base64.StdEncoding.EncodeToString(b)})
	pr3 := decodeB64JSON(t, r3.Header.Get(pay402.HeaderPaymentRequired))
	if r3.StatusCode != 402 || pr3["error"] != "invalid_exact_evm_payload_authorization_valid_before" {
		t.Fatalf("lifetime: %d %v", r3.StatusCode, pr3["error"])
	}
	// Malformed header.
	r4, b4 := x.g.Get("/api/v1/market-report", map[string]string{pay402.HeaderPaymentSignature: "!!not base64!!"})
	if r4.StatusCode != 400 || !strings.Contains(b4, "invalid_payload") {
		t.Fatalf("malformed: %d %q", r4.StatusCode, b4)
	}
}

type captureRT struct {
	base http.RoundTripper
	out  *string
}

func (c captureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	if v := r.Header.Get(pay402.HeaderPaymentSignature); v != "" {
		*c.out = v
	}
	return c.base.RoundTrip(r)
}

func TestX402DryRunPassesThrough(t *testing.T) {
	o := NewOrigin(t)
	f := NewMockFacilitator(t)
	y := strings.Replace(fmt.Sprintf(x402SiteYAML, "YOUR_EVM_WALLET_ADDRESS_REQUIRED", f.URL), "dry_run: false", "dry_run: true", 1)
	g := Start(t, o.URL, y)
	resp, body := g.Get("/api/v1/market-report", nil)
	if resp.StatusCode != 200 || body != `{"report":"paid data"}` || f.Verifies.Load() != 0 {
		t.Fatalf("dry run: %d %q", resp.StatusCode, body)
	}
}
