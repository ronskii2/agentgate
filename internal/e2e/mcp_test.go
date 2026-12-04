package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	x402mcp "github.com/x402-foundation/x402/go/v2/mcp"
	evmclient "github.com/x402-foundation/x402/go/v2/mechanisms/evm/exact/client"
	evmsigners "github.com/x402-foundation/x402/go/v2/signers/evm"

	"github.com/ronskii2/agentgate/internal/pay402"
)

const mcpOpenAPI = `openapi: 3.1.0
info: {title: Example API, version: "1"}
servers:
  - url: https://api.example.test/api/v1
components:
  securitySchemes:
    bearer: {type: http, scheme: bearer}
paths:
  /items/{id}:
    get:
      operationId: getItem
      summary: Get an item
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
        - {name: verbose, in: query, schema: {type: boolean}}
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: {type: object, properties: {id: {type: string}}}
    delete:
      operationId: deleteItem
      parameters:
        - {name: id, in: path, required: true, schema: {type: string}}
      responses: {"204": {description: deleted}}
  /items:
    post:
      operationId: createItem
      requestBody:
        content:
          application/json:
            schema: {type: object}
      responses: {"201": {description: created}}
  /orders:
    post:
      operationId: createOrder
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              properties: {sku: {type: string}}
              required: [sku]
      responses: {"201": {description: created}}
  /me:
    get:
      operationId: getMe
      security: [{bearer: []}]
      responses: {"200": {description: ok}}
  /reports/{region}:
    get:
      operationId: getReport
      summary: Regional market report
      parameters:
        - {name: region, in: path, required: true, schema: {type: string}}
      responses: {"200": {description: ok}}
  /flaky:
    get:
      operationId: flakyReport
      responses: {"200": {description: ok}}
`

const mcpSiteYAML = `content:
  enabled: true
  docs_sync_interval: "1h"
mcp:
  enabled: true
  openapi_spec: "{{DATA}}/openapi.yaml"
  static_auth_env: "AG_TEST_MCP_SERVICE_KEY"
  allow_write_ops: ["createOrder"]
  upstream_timeout: "2s"
x402:
  enabled: true
  dry_run: false
  preset: "base-sepolia-usdc"
  pay_to: "%s"
  upstream_timeout: "2s"
  facilitator:
    driver: "http_facilitator"
    url: "%s"
  rules:
    - id: report
      match_mcp_tool: "getReport"
      amount_atomic: "30000"
      settlement_mode: "settle_first"
    - id: flaky
      match_mcp_tool: "flakyReport"
      amount_atomic: "1000"
      settlement_mode: "settle_first"
`

type mcpEnv struct {
	*x402Env
	flakyOK atomic.Bool
}

func startMCP(t *testing.T) *mcpEnv {
	t.Helper()
	t.Setenv("AG_TEST_MCP_SERVICE_KEY", "Bearer service-key")
	o := NewOrigin(t)
	f := NewMockFacilitator(t)
	m := NewWallet(t)
	env := &mcpEnv{}
	json200 := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, body)
		}
	}
	o.Handlers["GET /api/v1/items/42"] = json200(`{"id":"42","name":"Widget"}`)
	o.Handlers["GET /api/v1/me"] = json200(`{"user":"alice"}`)
	o.Handlers["POST /api/v1/orders"] = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		fmt.Fprint(w, `{"order":"o-1"}`)
	}
	o.Handlers["GET /api/v1/reports/emea"] = json200(`{"region":"emea","growth":0.07}`)
	o.Handlers["GET /api/v1/flaky"] = func(w http.ResponseWriter, r *http.Request) {
		if !env.flakyOK.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"flaky":"recovered"}`)
	}
	g := StartWith(t, o.URL, fmt.Sprintf(mcpSiteYAML, m.Address, f.URL), func(dir string) {
		if err := os.WriteFile(filepath.Join(dir, "openapi.yaml"), []byte(mcpOpenAPI), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	g.Sync()
	_, port, _ := net.SplitHostPort(g.Addr)
	env.x402Env = &x402Env{g: g, o: o, f: f, merchant: m, base: "http://" + g.Host + ":" + port, engine: pay402.EngineFor(g.Site())}
	return env
}

type headerRT struct {
	base http.RoundTripper
	hdr  map[string]string
}

func (h headerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range h.hdr {
		r.Header.Set(k, v)
	}
	return h.base.RoundTrip(r)
}

// session opens an MCP client session over Streamable HTTP with the official Go SDK.
func (x *mcpEnv) session(t *testing.T, hdr map[string]string) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{
		Endpoint:             x.base + "/mcp",
		HTTPClient:           &http.Client{Transport: headerRT{x.transport(), hdr}, Timeout: 20 * time.Second},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "agentgate-e2e", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := c.Connect(ctx, tr, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func callText(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestMCPToolsAndPolicy(t *testing.T) {
	x := startMCP(t)
	s := x.session(t, map[string]string{"Authorization": "Bearer user-token"})
	ctx := context.Background()

	lt, err := s.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var report *mcp.Tool
	for _, tool := range lt.Tools {
		names = append(names, tool.Name)
		if tool.Name == "getReport" {
			report = tool
		}
	}
	for _, want := range []string{"search_docs", "get_doc", "getItem", "getMe", "createOrder", "getReport", "flakyReport"} {
		if !slices.Contains(names, want) {
			t.Errorf("tool %s missing: %v", want, names)
		}
	}
	for _, hidden := range []string{"deleteItem", "createItem", "search_catalog"} {
		if slices.Contains(names, hidden) {
			t.Errorf("tool %s must not be exposed: %v", hidden, names)
		}
	}
	if report == nil || !strings.Contains(report.Description, "Paid tool: 30000 atomic units") {
		t.Errorf("paid tool description: %+v", report)
	}

	t.Run("operations table", func(t *testing.T) {
		rows, err := x.g.Site().DB.Query(`SELECT op_id, safety_class, mcp_exposed, auth_mode, coalesce(x402_rule_id, '') FROM operations ORDER BY op_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var id, safety, auth, rule string
			var exposed int
			rows.Scan(&id, &safety, &exposed, &auth, &rule)
			got[id] = fmt.Sprintf("%s/%d/%s/%s", safety, exposed, auth, rule)
		}
		want := map[string]string{
			"getItem":     "read/1/none/",
			"deleteItem":  "destructive/0/none/",
			"createItem":  "write/0/none/",
			"createOrder": "write/1/none/",
			"getMe":       "read/1/passthrough_bearer/",
			"getReport":   "read/1/static_key/report",
			"flakyReport": "read/1/static_key/flaky",
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: got %q want %q", k, got[k], v)
			}
		}
	})

	t.Run("free read tool", func(t *testing.T) {
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "getItem", Arguments: map[string]any{"id": "42", "verbose": true}})
		if err != nil || r.IsError {
			t.Fatalf("getItem: %v %+v", err, r)
		}
		sc, _ := json.Marshal(r.StructuredContent)
		if !strings.Contains(string(sc), `"name":"Widget"`) {
			t.Errorf("structuredContent: %s", sc)
		}
		req := x.o.Last("/api/v1/items/42")
		if req.URL.Query().Get("verbose") != "true" {
			t.Errorf("query: %s", req.URL.RawQuery)
		}
		if req.Header.Get("Authorization") != "" {
			t.Error("auth_mode none must not forward Authorization")
		}
	})

	t.Run("passthrough bearer", func(t *testing.T) {
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "getMe", Arguments: map[string]any{}})
		if err != nil || r.IsError {
			t.Fatalf("getMe: %v %+v", err, r)
		}
		if got := x.o.Last("/api/v1/me").Header.Get("Authorization"); got != "Bearer user-token" {
			t.Errorf("passthrough Authorization = %q", got)
		}
	})

	t.Run("allowlisted write op", func(t *testing.T) {
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "createOrder", Arguments: map[string]any{"body": map[string]any{"sku": "A-1"}}})
		if err != nil || r.IsError {
			t.Fatalf("createOrder: %v %+v", err, r)
		}
		req := x.o.Last("/api/v1/orders")
		if req.Method != "POST" || req.Header.Get("Content-Type") != "application/json" {
			t.Errorf("upstream request %s %q", req.Method, req.Header.Get("Content-Type"))
		}
	})

	t.Run("search_docs and get_doc", func(t *testing.T) {
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "search_docs", Arguments: map[string]any{"query": "zebrafish"}})
		if err != nil || r.IsError {
			t.Fatalf("search_docs: %v %+v", err, r)
		}
		if txt := callText(r); !strings.Contains(txt, x.base+"/docs/intro.md") {
			t.Errorf("search_docs result: %s", txt)
		}
		r, err = s.CallTool(ctx, &mcp.CallToolParams{Name: "get_doc", Arguments: map[string]any{"path": "/docs/intro.md"}})
		if err != nil || r.IsError || !strings.Contains(callText(r), "zebrafish") {
			t.Fatalf("get_doc: %v %+v", err, r)
		}
		r, _ = s.CallTool(ctx, &mcp.CallToolParams{Name: "get_doc", Arguments: map[string]any{"path": "/app/dashboard"}})
		if !r.IsError {
			t.Error("get_doc served a CSR shell")
		}
	})

	t.Run("arguments are validated before payment", func(t *testing.T) {
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "getReport", Arguments: map[string]any{}})
		if err != nil || !r.IsError || r.StructuredContent != nil || !strings.Contains(callText(r), "missing required argument region") {
			t.Fatalf("%v %+v", err, r)
		}
	})
}

func TestMCPPaidToolNativeClient(t *testing.T) {
	x := startMCP(t)
	payer := NewWallet(t)
	x.f.Fund(payer.Address, 1_000_000)
	s := x.session(t, nil)
	ctx := context.Background()

	// Unpaid call: x402 MCP payment-required result.
	r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "getReport", Arguments: map[string]any{"region": "emea"}})
	if err != nil {
		t.Fatal(err)
	}
	validate(t, "MCPPaymentRequiredResult", r)
	var fromText map[string]any
	if err := json.Unmarshal([]byte(callText(r)), &fromText); err != nil {
		t.Fatalf("content[0].text is not JSON: %v", err)
	}
	a, _ := json.Marshal(fromText)
	b, _ := json.Marshal(r.StructuredContent)
	if string(a) != string(b) {
		t.Errorf("content[0].text must carry the same PaymentRequired JSON:\n%s\n%s", a, b)
	}
	if x.o.Last("/api/v1/reports/emea") != nil {
		t.Fatal("upstream reached without payment")
	}

	signer, err := evmsigners.NewClientSignerFromPrivateKey(payer.Hex)
	if err != nil {
		t.Fatal(err)
	}
	var afterMeta map[string]any
	pc := x402mcp.NewX402MCPClientFromConfig(s, []x402mcp.SchemeRegistration{
		{Network: "eip155:84532", Client: evmclient.NewExactEvmScheme(signer, nil)},
	}, x402mcp.Options{})
	pc.OnAfterPayment(func(c x402mcp.AfterPaymentContext) error { afterMeta = c.Result.Meta; return nil })

	res, err := pc.CallTool(ctx, "getReport", map[string]any{"region": "emea"})
	if err != nil {
		t.Fatalf("paid call: %v", err)
	}
	if res.IsError || !res.PaymentMade || res.PaymentResponse == nil || !res.PaymentResponse.Success {
		t.Fatalf("paid result: %+v", res)
	}
	validate(t, "SettleResponseV2", afterMeta[pay402.MetaPaymentResponse])
	if got := x.f.Balance(payer.Address); got != 1_000_000-30000 {
		t.Errorf("payer balance %d", got)
	}
	up := x.o.Last("/api/v1/reports/emea")
	if up == nil {
		t.Fatal("upstream not called after payment")
	}
	if up.Header.Get("Authorization") != "Bearer service-key" {
		t.Error("static_key was not injected")
	}
	if !strings.HasPrefix(up.Header.Get("Idempotency-Key"), "agw_rcpt_") || up.Header.Get("X-AgentGate-Paid") != "true" ||
		!strings.EqualFold(up.Header.Get("X-AgentGate-Payer"), payer.Address) {
		t.Errorf("paid headers: %v", up.Header)
	}

	t.Run("upstream failure yields a retry voucher", func(t *testing.T) {
		afterMeta = nil
		res, err := pc.CallTool(ctx, "flakyReport", nil)
		if err != nil {
			t.Fatal(err)
		}
		if !res.IsError || !res.PaymentMade {
			t.Fatalf("flaky: %+v", res)
		}
		tok, _ := afterMeta[pay402.MetaRetryVoucher].(string)
		if !strings.HasPrefix(tok, "agv1.") {
			t.Fatalf("no retry voucher in _meta: %v", afterMeta)
		}
		paid := x.f.Balance(payer.Address)
		x.flakyOK.Store(true)
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "flakyReport", Arguments: map[string]any{}, Meta: mcp.Meta{pay402.MetaRetryVoucher: tok}})
		if err != nil || r.IsError || !strings.Contains(callText(r), "recovered") {
			t.Fatalf("redeem: %v %+v", err, r)
		}
		if x.f.Balance(payer.Address) != paid {
			t.Error("voucher redemption charged again")
		}
		r, _ = s.CallTool(ctx, &mcp.CallToolParams{Name: "flakyReport", Arguments: map[string]any{}, Meta: mcp.Meta{pay402.MetaRetryVoucher: tok}})
		if !r.IsError || !strings.Contains(callText(r), "retry_voucher_") {
			t.Errorf("second redemption must fail: %s", callText(r))
		}
	})

	t.Run("replayed payment is rejected", func(t *testing.T) {
		var captured any
		pc2 := x402mcp.NewX402MCPClientFromConfig(capture{s, &captured}, []x402mcp.SchemeRegistration{
			{Network: "eip155:84532", Client: evmclient.NewExactEvmScheme(signer, nil)},
		}, x402mcp.Options{})
		if _, err := pc2.CallTool(ctx, "getReport", map[string]any{"region": "emea"}); err != nil {
			t.Fatal(err)
		}
		before := x.f.Balance(payer.Address)
		r, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "getReport", Arguments: map[string]any{"region": "emea"}, Meta: mcp.Meta{pay402.MetaPayment: captured}})
		if err != nil || !r.IsError || !strings.Contains(callText(r), "nonce") {
			t.Fatalf("replay: %v %s", err, callText(r))
		}
		if x.f.Balance(payer.Address) != before {
			t.Error("replay charged")
		}
	})
}

// capture records the last x402 payment sent through an MCP session.
type capture struct {
	s   *mcp.ClientSession
	out *any
}

func (c capture) CallTool(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	if v, ok := p.Meta[pay402.MetaPayment]; ok {
		*c.out = v
	}
	return c.s.CallTool(ctx, p)
}

// SPEC §5.1 step 2 precedes everything else: an explicit x402 rule on the MCP
// endpoint itself is enforced before the MCP layer (pipeline priorities
// gateway.PriorityX402 < PriorityCommerce < PriorityMCP).
func TestX402RuleRunsBeforeMCPLayer(t *testing.T) {
	o := NewOrigin(t)
	f := NewMockFacilitator(t)
	m := NewWallet(t)
	g := Start(t, o.URL, fmt.Sprintf(`content:
  enabled: false
mcp:
  enabled: true
x402:
  enabled: true
  dry_run: false
  preset: "base-sepolia-usdc"
  pay_to: "%s"
  facilitator:
    driver: "http_facilitator"
    url: "%s"
  rules:
    - id: whole_endpoint
      match_path: "/mcp"
      methods: ["POST"]
      amount_atomic: "1000"
      settlement_mode: "settle_first"
`, m.Address, f.URL))
	resp, _ := g.Do("POST", "/mcp", map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream"},
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if resp.StatusCode != http.StatusPaymentRequired || resp.Header.Get(pay402.HeaderPaymentRequired) == "" {
		t.Fatalf("x402 rule on /mcp must apply before the MCP layer: %d", resp.StatusCode)
	}
}
