package commerce

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ACP MCP binding (docs/mcp-binding.md; SPEC_LOCK_NOTES A9): five checkout tools
// with arguments meta / id / payload. The MCP server (internal/mcpserver) owns the
// transport, x402 payments in _meta and the JSON-RPC error mapping.

// MCPTools lists the binding's tool names.
var MCPTools = []string{"create_checkout_session", "get_checkout_session", "update_checkout_session",
	"complete_checkout_session", "cancel_checkout_session"}

// MCPToolDescription returns the tool description.
func MCPToolDescription(tool string) string {
	switch tool {
	case "create_checkout_session":
		return "Create an ACP checkout session. payload is an ACP CheckoutSessionCreateRequest (line_items [{id, quantity}], currency, buyer, fulfillment_details)."
	case "get_checkout_session":
		return "Get an ACP checkout session by id."
	case "update_checkout_session":
		return "Update an ACP checkout session. payload is an ACP CheckoutSessionUpdateRequest (null clears a field, absent keeps it)."
	case "complete_checkout_session":
		return "Complete an ACP checkout session. Digital goods can be paid with x402 (_meta[\"x402/payment\"]); a call without payment returns the x402 PaymentRequired offer. Physical goods return requires_escalation with continue_url for the buyer's browser unless payload.payment_data carries a Stripe Shared Payment Token."
	default:
		return "Cancel an ACP checkout session."
	}
}

// MCPToolSchema returns the input schema of a tool.
func MCPToolSchema(tool string) map[string]any {
	props := map[string]any{
		"meta": map[string]any{"type": "object", "description": "ACP request metadata: api_version (required, \"" + ACPVersion + "\"), idempotency_key, request_id.",
			"properties": map[string]any{"api_version": map[string]any{"type": "string"}, "idempotency_key": map[string]any{"type": "string"}},
			"required":   []string{"api_version"}},
	}
	req := []string{"meta"}
	if tool != "create_checkout_session" {
		props["id"] = map[string]any{"type": "string", "description": "Checkout session id."}
		req = append(req, "id")
	}
	switch tool {
	case "create_checkout_session", "update_checkout_session", "complete_checkout_session":
		props["payload"] = map[string]any{"type": "object"}
		req = append(req, "payload")
	case "cancel_checkout_session":
		props["payload"] = map[string]any{"type": []string{"object", "null"}}
	}
	return map[string]any{"type": "object", "properties": props, "required": req}
}

// MCPArgs are the binding's tool arguments.
type MCPArgs struct {
	Meta    map[string]any  `json:"meta"`
	ID      string          `json:"id"`
	Payload json.RawMessage `json:"payload"`
}

// ParseMCPArgs decodes and checks the arguments of a binding tool.
func ParseMCPArgs(tool string, raw json.RawMessage) (*MCPArgs, *Problem) {
	var a MCPArgs
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, badRequest("invalid", "arguments must be an object with meta, id and payload", "$")
		}
	}
	v, _ := a.Meta["api_version"].(string)
	switch {
	case v == "":
		return nil, &Problem{Status: 400, Type: "invalid_request", Code: "missing_api_version", Message: "meta.api_version is required", Param: "$.meta.api_version"}
	case v != ACPVersion:
		return nil, &Problem{Status: 400, Type: "invalid_request", Code: "unsupported_api_version", Message: fmt.Sprintf("API version %s is not supported (supported: %s)", v, ACPVersion), Param: "$.meta.api_version"}
	}
	if tool != "create_checkout_session" && strings.TrimSpace(a.ID) == "" {
		return nil, badRequest("missing", "id is required", "$.id")
	}
	return &a, nil
}

// IdempotencyKey returns meta.idempotency_key.
func (a *MCPArgs) IdempotencyKey() string {
	k, _ := a.Meta["idempotency_key"].(string)
	return k
}

func (a *MCPArgs) payload() (map[string]json.RawMessage, *Problem) {
	raw := map[string]json.RawMessage{}
	if len(a.Payload) > 0 && string(a.Payload) != "null" {
		if err := json.Unmarshal(a.Payload, &raw); err != nil {
			return nil, badRequest("invalid", "payload must be a JSON object", "$.payload")
		}
	}
	return raw, nil
}

// HasPaymentData reports whether a complete payload carries payment_data.
func (a *MCPArgs) HasPaymentData() bool {
	raw, p := a.payload()
	return p == nil && present(raw, "payment_data") && !isNull(raw, "payment_data")
}

// MCPCall runs a binding tool and returns the ACP object. x402 is set for a
// complete call paid with x402.
func (c *Core) MCPCall(ctx context.Context, tool string, args *MCPArgs, a Actor, x402 *PaymentInput) (any, *Problem) {
	if k := args.IdempotencyKey(); k != "" && tool != "get_checkout_session" {
		return c.mcpIdempotent(ctx, tool, args, a, x402, k)
	}
	return c.mcpRun(ctx, tool, args, a, x402)
}

func (c *Core) mcpRun(ctx context.Context, tool string, args *MCPArgs, a Actor, x402 *PaymentInput) (any, *Problem) {
	ctx = detached(ctx)
	raw, p := args.payload()
	if p != nil {
		return nil, p
	}
	var s *Session
	switch tool {
	case "create_checkout_session":
		in, p := parseACPInput(raw)
		if p != nil {
			return nil, p
		}
		s, p = c.Create(ctx, a, in)
		if p != nil {
			return nil, p
		}
	case "get_checkout_session":
		s, p = c.Get(ctx, a, args.ID)
	case "update_checkout_session":
		in, pp := parseACPInput(raw)
		if pp != nil {
			return nil, pp
		}
		s, p = c.Update(ctx, a, args.ID, in)
	case "complete_checkout_session":
		var pay PaymentInput
		if x402 != nil {
			pay = *x402
			if present(raw, "buyer") && !isNull(raw, "buyer") {
				var b acpBuyer
				if pp := decodeField(raw, "buyer", &b); pp != nil {
					return nil, pp
				}
				pay.Buyer = &Buyer{Email: strings.TrimSpace(b.Email), FirstName: b.FirstName, LastName: b.LastName, Phone: b.PhoneNumber}
			}
		} else {
			var pp *Problem
			if pay, pp = parseACPPayment(raw); pp != nil {
				return nil, pp
			}
		}
		s, p = c.Complete(ctx, a, args.ID, pay)
	case "cancel_checkout_session":
		s, p = c.Cancel(ctx, a, args.ID)
	default:
		return nil, badRequest("invalid", "unknown tool", "")
	}
	if p != nil {
		return nil, p
	}
	return c.ACPSession(s), nil
}

func (c *Core) mcpIdempotent(ctx context.Context, tool string, args *MCPArgs, a Actor, x402 *PaymentInput, key string) (any, *Problem) {
	scope := ProtoMCP + ":" + a.Hash() + ":" + tool + ":" + args.ID
	body, _ := json.Marshal(map[string]any{"id": args.ID, "payload": json.RawMessage(nonNull(args.Payload))})
	replay, leaseToken, err := idemBegin(ctx, c.DB, scope, key, tool, SemanticHash(body))
	switch {
	case err == errIdemConflict:
		return nil, &Problem{Status: 422, Type: "invalid_request", Code: "idempotency_conflict", Message: "this idempotency_key was used with different arguments"}
	case err == errIdemInFlight:
		return nil, &Problem{Status: 409, Type: "invalid_request", Code: "idempotency_in_flight", Message: "a call with this idempotency_key is still being processed", RetryAfter: 2}
	case err != nil:
		return nil, internalError("idempotency store unavailable")
	case replay != nil:
		if replay.Status >= 400 {
			var e acpError
			_ = json.Unmarshal(replay.Body, &e)
			return nil, &Problem{Status: replay.Status, Type: e.Type, Code: e.Code, Message: e.Message, Param: e.Param}
		}
		return json.RawMessage(replay.Body), nil
	}
	v, p := c.mcpRun(ctx, tool, args, a, x402)
	if p != nil {
		if p.Code == "payment_required" {
			idemAbort(ctx, c.DB, scope, key, leaseToken) // the paid retry reuses the key
			return nil, p
		}
		b, _ := json.Marshal(acpError{Type: p.Type, Code: p.Code, Message: p.Message, Param: p.Param})
		idemFinish(detached(ctx), c.DB, scope, key, leaseToken, IdemResponse{Status: p.Status, Body: b})
		return nil, p
	}
	b, _ := json.Marshal(v)
	idemFinish(detached(ctx), c.DB, scope, key, leaseToken, IdemResponse{Status: 200, Body: b})
	return v, nil
}

func nonNull(b json.RawMessage) []byte {
	if len(b) == 0 {
		return []byte("null")
	}
	return b
}

// X402Quote returns the amount to pay with x402 for completing a session, after a
// fresh quote. ok is false when the session cannot be paid with x402 (physical
// goods without allow_x402_for_physical, non-USD currency, not ready).
func (c *Core) X402Quote(ctx context.Context, a Actor, id string) (s *Session, ok bool, p *Problem) {
	s, p = c.load(ctx, a, id)
	if p != nil {
		return nil, false, p
	}
	if s.State != StateIncomplete && s.State != StateReady {
		return s, false, nil
	}
	if !c.X402Digital || c.Backend.Stateless() || (s.NeedsShipping() && !c.Cfg.AllowX402ForPhysical) || !strings.EqualFold(s.Currency, "USD") {
		return s, false, nil
	}
	s.State = StateIncomplete
	if p := c.refresh(detached(ctx), s); p != nil {
		return nil, false, p
	}
	return s, s.State == StateReady, nil
}

// X402Allowed reports whether a session may be paid with x402.
func (c *Core) X402Allowed(s *Session) bool {
	return c.X402Digital && !c.Backend.Stateless() && (!s.NeedsShipping() || c.Cfg.AllowX402ForPhysical) && strings.EqualFold(s.Currency, "USD")
}

// ACPErrorJSON renders a problem as an ACP Error object (JSON-RPC error.data).
func ACPErrorJSON(p *Problem) []byte {
	typ := p.Type
	if typ == "" {
		typ = "invalid_request"
	}
	b, _ := json.Marshal(acpError{Type: typ, Code: p.Code, Message: p.Message, Param: p.Param})
	return b
}
