package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/pay402"
)

// ACP MCP binding tools (SPEC §5.4; SPEC_LOCK_NOTES A9). Results carry the ACP
// object as structuredContent (and as JSON text); ACP errors are JSON-RPC errors
// with code -32000 and the ACP Error in error.data (mcp-binding.md:151-180).
// Digital goods may be paid with x402 in _meta (SPEC §5.4, D8): a complete call
// without payment returns the x402 PaymentRequired tool result (X6).

func (l *Layer) addCommerceTools() {
	for _, name := range commerce.MCPTools {
		name := name
		l.builtins[name] = true
		l.srv.AddTool(&mcp.Tool{Name: name, Description: commerce.MCPToolDescription(name), InputSchema: commerce.MCPToolSchema(name)},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return l.commerceTool(ctx, name, req)
			})
	}
}

func rpcError(p *commerce.Problem) error {
	return &jsonrpc.Error{Code: -32000, Message: p.Message, Data: commerce.ACPErrorJSON(p)}
}

func mcpActor(cc *callCtx) commerce.Actor {
	id := cc.rc.Identity.AgentID
	if id == "" || cc.rc.Identity.Tier != access.TierWebBotAuth {
		id = "net:" + access.Subnet(gateway.ClientIP(cc.r)).String()
	}
	return commerce.Actor{Protocol: commerce.ProtoMCP, ID: id}
}

// usdToAtomic converts a USD amount in cents to token atomic units.
func usdToAtomic(cents int64, decimals int) (string, error) {
	if cents <= 0 {
		return "", fmt.Errorf("invalid USD amount %d", cents)
	}
	if decimals < 0 {
		return "", fmt.Errorf("invalid token decimals %d", decimals)
	}
	if decimals >= 2 {
		v := new(big.Int).Mul(big.NewInt(cents), new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals-2)), nil))
		return v.String(), nil
	}
	div := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(2-decimals)), nil)
	q, r := new(big.Int).QuoRem(big.NewInt(cents), div, new(big.Int))
	if r.Sign() != 0 || q.Sign() <= 0 {
		return "", fmt.Errorf("USD amount %d cents cannot be represented accurately with %d token decimals", cents, decimals)
	}
	return q.String(), nil
}

func commerceRule(e *pay402.Engine, s *commerce.Session) (*pay402.Rule, string, error) {
	amt, err := usdToAtomic(s.Totals.Total, e.Token.Decimals)
	if err != nil {
		return nil, "", err
	}
	r := &pay402.Rule{X402Rule: config.X402Rule{ID: "commerce:" + s.ID, AmountAtomic: amt,
		SettlementMode: config.SettleFirst, Description: "Order for checkout session " + s.ID, MimeType: "application/json"}}
	return r, "mcp://tool/complete_checkout_session/" + s.ID, nil
}

func (l *Layer) commerceTool(ctx context.Context, tool string, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	core := commerce.For(l.site)
	if core == nil {
		return nil, &jsonrpc.Error{Code: -32000, Message: "commerce is not enabled"}
	}
	cc := l.callFor(req)
	args, p := commerce.ParseMCPArgs(tool, req.Params.Arguments)
	if p != nil {
		return nil, rpcError(p)
	}
	actor := mcpActor(cc)
	var pay *commerce.PaymentInput
	var payResult *mcp.CallToolResult
	var settled any
	e := pay402.EngineFor(l.site)
	if e != nil && e.Cfg.DryRun {
		e = nil // dry-run never takes real payments for orders
	}
	if tool == "complete_checkout_session" && e != nil {
		meta := map[string]any(req.Params.Meta)
		if pm, ok := meta[pay402.MetaPayment]; ok {
			pay = &commerce.PaymentInput{Provider: "x402", X402Settle: func(ctx context.Context, s *commerce.Session) (string, int64, *commerce.Problem) {
				if !core.X402Allowed(s) {
					return "", 0, &commerce.Problem{Status: 400, Type: "invalid_request", Code: "unsupported",
						Message: "x402 payment requires USD currency and an eligible order"}
				}
				rule, resource, rerr := commerceRule(e, s)
				if rerr != nil {
					return "", 0, &commerce.Problem{Status: 400, Type: "invalid_request", Code: "unsupported", Message: rerr.Error()}
				}
				offer := e.Offer(rule, resource)
				required := &commerce.Problem{Status: 402, Type: "invalid_request", Code: "payment_required", Message: "x402 payment required"}
				raw, _ := json.Marshal(pm)
				payment, err := pay402.DecodeJSON(raw)
				if err != nil {
					payResult = paymentRequired(offer, "invalid_payload", nil)
					return "", 0, required
				}
				cc.rc.Payer = payment.Payer()
				ch, f := e.Begin(ctx, payment, offer, rule, "mcp:commerce:"+s.ID, pay402.HashBody([]byte(s.ID)), gateway.ClientIP(cc.r))
				if f != nil {
					cc.rc.ErrorCode = f.Reason
					payResult = paymentRequired(offer, f.Reason, nil)
					return "", 0, required
				}
				defer ch.Release()
				sr, f := e.Settle(ctx, ch)
				if f != nil {
					cc.rc.ErrorCode = f.Reason
					res := paymentRequired(offer, "Settlement failed: "+f.Reason, f.Settle)
					if f.Voucher != "" {
						setMeta(res, pay402.MetaRetryVoucher, f.Voucher)
					}
					payResult = res
					return "", ch.ReceiptID, required
				}
				cc.rc.RevenueUSDMicros += e.USDMicros(rule.AmountAtomic)
				cc.rc.Identity.Tier = access.TierX402
				settled = sr
				return sr.Transaction, ch.ReceiptID, nil
			}}
		} else if !args.HasPaymentData() {
			s, ok, p := core.X402Quote(ctx, actor, args.ID)
			if p != nil {
				return nil, rpcError(p)
			}
			if ok {
				rule, resource, rerr := commerceRule(e, s)
				if rerr != nil {
					return nil, rpcError(&commerce.Problem{Status: 400, Type: "invalid_request", Code: "unsupported", Message: rerr.Error()})
				}
				cc.rc.ErrorCode = "payment_required"
				return paymentRequired(e.Offer(rule, resource), pay402.PaymentRequiredMessage, nil), nil
			}
		}
	}
	v, p := core.MCPCall(ctx, tool, args, actor, pay)
	if p != nil {
		if payResult != nil {
			return payResult, nil
		}
		return nil, rpcError(p)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding result: %w", err)
	}
	var sc map[string]any
	_ = json.Unmarshal(b, &sc)
	res := &mcp.CallToolResult{StructuredContent: sc, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
	if settled != nil {
		setMeta(res, pay402.MetaPaymentResponse, settled)
	}
	return res, nil
}
