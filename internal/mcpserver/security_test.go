package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ronskii2/agentgate/internal/config"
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
