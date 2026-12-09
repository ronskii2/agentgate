package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/store"
)

func TestOpenAPIPathRuleMatchedByMCPPolicy(t *testing.T) {
	spec := []byte(`openapi: 3.0.3
info: {title: Test, version: "1.0"}
paths:
  /v1/forecast:
    get:
      operationId: getForecast
      responses: {"200": {description: ok}}
`)
	ops, err := ParseOpenAPI(spec)
	if err != nil {
		t.Fatal(err)
	}
	s := &config.Site{
		X402: config.X402{
			Enabled: true,
			Rules: []config.X402Rule{
				{ID: "paid_forecast", MatchPath: "/v1/forecast", Methods: []string{"GET"}, AmountAtomic: "1000"},
			},
		},
	}
	Policy{RuleForOp: func(op *Operation) string { return ruleForOp(s, op) }}.Apply(ops)
	if ops[0].RuleID != "paid_forecast" || ops[0].AuthMode != AuthStaticKey {
		t.Fatalf("expected HTTP match_path rule to bind MCP op: rule=%q auth=%q", ops[0].RuleID, ops[0].AuthMode)
	}
}

func TestPrepareOperationRejectsPathTraversalParams(t *testing.T) {
	l := &Layer{cfg: &config.MCP{}}
	op := &Operation{
		ID: "getUserOrders", Method: "GET", Path: "/users/{id}/orders",
		Params: []Param{{Name: "id", In: "path", Arg: "id", Required: true}},
	}
	cc := &callCtx{r: &http.Request{Header: http.Header{}}}
	for _, bad := range []string{"", ".", "..", "../admin", "a/b", `a\b`} {
		raw, _ := json.Marshal(map[string]any{"id": bad})
		_, _, res := l.prepareOperation(op, cc, raw)
		if res == nil || !res.IsError {
			t.Errorf("expected path param %q to be rejected", bad)
		}
	}
	raw, _ := json.Marshal(map[string]any{"id": "user_42"})
	p, _, res := l.prepareOperation(op, cc, raw)
	if res != nil || p != "/users/user_42/orders" {
		t.Fatalf("valid path param failed: path=%q res=%v", p, res)
	}
}

func TestOpenAPINonStringYAMLKeysDoNotPanic(t *testing.T) {
	spec := []byte(`openapi: 3.0.3
info: {title: Test, version: "1.0"}
paths:
  /v1/items:
    get:
      operationId: listItems
      parameters:
        - name: filter
          in: query
          schema:
            type: object
            x-map:
              1: one
              true: yes
      responses: {"200": {description: ok}}
`)
	ops, err := ParseOpenAPI(spec)
	if err != nil || len(ops) != 1 {
		t.Fatalf("ParseOpenAPI: ops=%d err=%v", len(ops), err)
	}
	if _, err := json.Marshal(ops[0].InputSchema); err != nil {
		t.Fatalf("InputSchema not JSON-marshalable: %v", err)
	}
}

func TestUSDToAtomicDecimalsSafety(t *testing.T) {
	got, err := usdToAtomic(150, 6)
	if err != nil || got != "1500000" {
		t.Fatalf("6 decimals: got %q err %v", got, err)
	}
	if _, err := usdToAtomic(155, 1); err == nil {
		t.Fatal("expected error for non-divisible cents with decimals=1")
	}
	got, err = usdToAtomic(150, 1)
	if err != nil || got != "15" {
		t.Fatalf("1 decimal exact: got %q err %v", got, err)
	}
	if _, err := usdToAtomic(0, 6); err == nil {
		t.Fatal("expected error for zero cents")
	}
	_ = context.Background()
}

func TestMCPSearchCJKFallbackEmptyArraysAndInstructions(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "s.db"), "s")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jpSecTerm := "\u30bb\u30ad\u30e5\u30ea\u30c6\u30a3"
	jpCakeTerm := "\u30c1\u30fc\u30ba\u30b1\u30fc\u30ad"
	_, err = db.ExecContext(ctx, `INSERT INTO resources(path, canonical_url, title, summary, section, markdown_body, estimated_tokens, html_bytes, md_bytes, content_hash, etag, render_status, access_policy, updated_at)
		VALUES('/ja/security', 'https://jp.test/ja/security', ?, ?, 'ja', ?, 50, 200, 100, 'h', 'e', 'ok', 'public', 0)`,
		"\u65e5\u672c\u306e"+jpSecTerm+"\u5bfe\u7b56\u30ac\u30a4\u30c9",
		"\u6f0f\u6d29\u9632\u6b62",
		"\u4f01\u696d\u5411\u3051\u306e\u30b5\u30a4\u30d0\u30fc"+jpSecTerm+"\u5bfe\u7b56\u3068\u7ba1\u7406\u624b\u9806\u3067\u3059\u3002")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO offers(offer_id, sku, title, description, brand, category, price_minor, currency, availability, fulfillment_kind, source_url, updated_at)
		VALUES('sku_jp1', 'JP-001', ?, ?, ?, ?, 3800, 'JPY', 'in_stock', 'physical', 'https://jp.test/cake', 0)`,
		"\u5b87\u6cbb\u62b9\u8336"+jpCakeTerm, "\u6fc3\u539a\u306a\u4eac\u90fd\u62b9\u8336\u30b9\u30a4\u30fc\u30c4", "\u4eac\u90fd\u5802", "\u30b9\u30a4\u30fc\u30c4")
	if err != nil {
		t.Fatal(err)
	}

	site := &gateway.Site{
		ID:  "jp",
		DB:  db,
		Log: zap.NewNop(),
		Cfg: &config.Site{
			ID:      "jp",
			Domains: []string{"jp.test"},
			Content: config.Content{Enabled: true, Title: "JP Docs"},
			MCP:     config.MCP{Enabled: true, Path: "/mcp"},
			X402:    config.X402{Enabled: false},
		},
	}
	rawLayer, err := newLayer(caddy.Context{}, site)
	if err != nil {
		t.Fatal(err)
	}
	l := rawLayer.(*Layer)
	cc := &callCtx{r: &http.Request{Header: http.Header{}}, rc: &gateway.ReqCtx{BaseURL: "https://jp.test"}}

	// Japanese substring inside non-space-delimited text must match via fallback.
	res := l.searchDocs(ctx, cc, searchArgs{Query: jpSecTerm, Limit: 5})
	b, _ := json.Marshal(res.StructuredContent)
	if !strings.Contains(string(b), "/ja/security.md") {
		t.Fatalf("CJK search_docs returned no match: %s", string(b))
	}

	// Empty search must serialize "results": [] (not null).
	empty := l.searchDocs(ctx, cc, searchArgs{Query: "nonexistenttermxyz123", Limit: 5})
	eb, _ := json.Marshal(empty.StructuredContent)
	if string(eb) != `{"results":[]}` {
		t.Fatalf("empty search_docs expected {\"results\":[]}, got %s", string(eb))
	}

	// Japanese catalog search must match a CJK substring inside a compound product title.
	cres := l.searchCatalog(ctx, searchArgs{Query: jpCakeTerm, Limit: 5})
	cb, _ := json.Marshal(cres.StructuredContent)
	if !strings.Contains(string(cb), "sku_jp1") {
		t.Fatalf("CJK search_catalog returned no match: %s", string(cb))
	}
	cempty := l.searchCatalog(ctx, searchArgs{Query: "nonexistentofferxyz123", Limit: 5})
	ceb, _ := json.Marshal(cempty.StructuredContent)
	if string(ceb) != `{"offers":[]}` {
		t.Fatalf("empty search_catalog expected {\"offers\":[]}, got %s", string(ceb))
	}

	// Verify instructions omit x402 when x402 is disabled (via live initialize JSON-RPC).
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://jp.test/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := &statusBufWriter{header: http.Header{}}
	_, _ = l.Handle(rec, req, nil, &gateway.ReqCtx{BaseURL: "https://jp.test"})
	if strings.Contains(rec.body.String(), "x402") {
		t.Fatalf("read-only MCP instructions should not mention x402: %s", rec.body.String())
	}
}

type statusBufWriter struct {
	header http.Header
	body   strings.Builder
	code   int
}

func (w *statusBufWriter) Header() http.Header         { return w.header }
func (w *statusBufWriter) WriteHeader(c int)           { w.code = c }
func (w *statusBufWriter) Write(p []byte) (int, error) { return w.body.Write(p) }
