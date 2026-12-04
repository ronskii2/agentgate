// Package pay402 implements the x402 payment gateway (SPEC §5.3): payment
// requirements built from the embedded token registry, verification and settlement
// through a facilitator, per-payer serialization, response buffering, retry vouchers
// and the refund ledger.
//
// Protocol shapes come from the frozen x402 sources (testdata/specs/digests/x402.md):
// v2 uses the PAYMENT-REQUIRED / PAYMENT-SIGNATURE / PAYMENT-RESPONSE headers with
// standard padded base64 JSON; v1 uses a JSON 402 body and X-PAYMENT /
// X-PAYMENT-RESPONSE (SPEC_LOCK_NOTES X3).
package pay402

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	x402 "github.com/x402-foundation/x402/go/v2"
	"github.com/x402-foundation/x402/go/v2/types"

	"github.com/ronskii2/agentgate/internal/evm"
)

// HTTP header names (x402 transports v1/v2) and AgentGate-specific headers.
const (
	HeaderPaymentRequired   = "PAYMENT-REQUIRED"
	HeaderPaymentSignature  = "PAYMENT-SIGNATURE"
	HeaderPaymentResponse   = "PAYMENT-RESPONSE"
	HeaderXPayment          = "X-PAYMENT"
	HeaderXPaymentResponse  = "X-PAYMENT-RESPONSE"
	HeaderRetryVoucher      = "AgentGate-Retry-Voucher"
	HeaderIdempotencyKey    = "Idempotency-Key"
	HeaderPaid              = "X-AgentGate-Paid"
	HeaderPayer             = "X-AgentGate-Payer"
	MetaPayment             = "x402/payment"
	MetaPaymentResponse     = "x402/payment-response"
	MetaRetryVoucher        = "x402/retry-voucher"
	PaymentRequiredMessage  = "Payment required to access this resource"
	reasonValidBefore       = "invalid_exact_evm_payload_authorization_valid_before"
	reasonValidAfter        = "invalid_exact_evm_payload_authorization_valid_after"
	reasonValueMismatch     = "invalid_exact_evm_payload_authorization_value_mismatch"
	reasonRecipientMismatch = "invalid_exact_evm_payload_recipient_mismatch"
	reasonNonceUsed         = "invalid_exact_evm_nonce_already_used"
	reasonInvalidPayload    = "invalid_payload"
	reasonNoMatch           = "invalid_payment_requirements"
	reasonUnsupportedScheme = "unsupported_scheme"
	reasonSettlementPending = "settlement_pending"
)

// Offer is one price offered for a resource: the v2 requirements plus the data needed
// to render v1 requirements.
type Offer struct {
	V2          types.PaymentRequirements
	Resource    string
	Description string
	MimeType    string
}

// BuildOffer constructs the exact-EVM requirements for amount from the token registry
// (SPEC_LOCK_NOTES X2: no resource-server Initialize, no network at startup).
func BuildOffer(tok evm.Token, payTo, amount string, maxTimeout int, upfront bool, resource, description, mime string) Offer {
	extra := map[string]interface{}{"name": tok.EIP712Name, "version": tok.EIP712Version}
	if upfront {
		// settle_first is the "upfront" flow; it MUST be advertised (SPEC_LOCK_NOTES X4).
		extra["paymentFlow"] = "upfront"
	}
	return Offer{
		V2: types.PaymentRequirements{
			Scheme: "exact", Network: tok.Network, Asset: tok.Asset, Amount: amount,
			PayTo: payTo, MaxTimeoutSeconds: maxTimeout, Extra: extra,
		},
		Resource: resource, Description: description, MimeType: mime,
	}
}

// V1 renders the offer as v1 requirements; ok is false when the network has no v1 name.
func (o Offer) V1() (types.PaymentRequirementsV1, bool) {
	name := evm.V1NetworkName(o.V2.Network)
	if name == "" {
		return types.PaymentRequirementsV1{}, false
	}
	extra, _ := json.Marshal(o.V2.Extra)
	raw := json.RawMessage(extra)
	desc := o.Description
	if desc == "" {
		desc = "Paid resource"
	}
	return types.PaymentRequirementsV1{
		Scheme: "exact", Network: name, MaxAmountRequired: o.V2.Amount, Resource: o.Resource,
		Description: desc, MimeType: o.MimeType, PayTo: o.V2.PayTo,
		MaxTimeoutSeconds: o.V2.MaxTimeoutSeconds, Asset: o.V2.Asset, Extra: &raw,
	}, true
}

// PaymentRequired builds the v2 PaymentRequired object.
func (o Offer) PaymentRequired(errMsg string) types.PaymentRequired {
	return types.PaymentRequired{
		X402Version: 2, Error: errMsg,
		Resource: &types.ResourceInfo{URL: o.Resource, Description: o.Description, MimeType: o.MimeType},
		Accepts:  []types.PaymentRequirements{o.V2},
	}
}

// PaymentRequiredV1 builds the v1 PaymentRequirementsResponse (all fields required in v1).
func (o Offer) PaymentRequiredV1(errMsg string) (types.PaymentRequiredV1, bool) {
	r, ok := o.V1()
	if !ok {
		return types.PaymentRequiredV1{}, false
	}
	if errMsg == "" {
		errMsg = PaymentRequiredMessage
	}
	return types.PaymentRequiredV1{X402Version: 1, Error: errMsg, Accepts: []types.PaymentRequirementsV1{r}}, true
}

// EncodeHeader encodes v as standard padded base64 JSON (the encoding of the Go
// reference implementation).
func EncodeHeader(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

// Authorization is the EIP-3009 authorization of an exact-EVM payload.
type Authorization struct {
	From        string `json:"from"`
	To          string `json:"to"`
	Value       string `json:"value"`
	ValidAfter  string `json:"validAfter"`
	ValidBefore string `json:"validBefore"`
	Nonce       string `json:"nonce"`
}

// Payment is a decoded client payment (v1 or v2).
type Payment struct {
	Version int
	// Raw is the JSON payment payload exactly as sent by the client; it is forwarded
	// to the facilitator unchanged.
	Raw     []byte
	V2      *types.PaymentPayload
	V1      *types.PaymentPayloadV1
	Auth    Authorization
	payload map[string]interface{}
}

// ErrMalformed marks an undecodable payment (HTTP 400 invalid_payload).
var ErrMalformed = errors.New("invalid_payload")

var (
	nonceRe = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
	uintRe  = regexp.MustCompile(`^[0-9]{1,78}$`)
)

// DecodeHeader decodes a PAYMENT-SIGNATURE or X-PAYMENT header value.
func DecodeHeader(h string) (*Payment, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h))
	if err != nil {
		return nil, fmt.Errorf("%w: header is not standard base64", ErrMalformed)
	}
	return DecodeJSON(raw)
}

// DecodeJSON decodes a payment payload JSON object (HTTP after base64, or the MCP
// _meta["x402/payment"] object).
func DecodeJSON(raw []byte) (*Payment, error) {
	v, err := types.DetectVersion(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
	}
	p := &Payment{Version: v, Raw: raw}
	switch v {
	case 2:
		pp, err := types.ToPaymentPayload(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		p.V2, p.payload = pp, pp.Payload
	case 1:
		pp, err := types.ToPaymentPayloadV1(raw)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrMalformed, err)
		}
		p.V1, p.payload = pp, pp.Payload
	default:
		return nil, fmt.Errorf("%w: unsupported x402Version %d", ErrMalformed, v)
	}
	a, ok := p.payload["authorization"]
	if !ok {
		// Permit2 and other transfer methods are not offered (we advertise eip3009 only).
		return nil, fmt.Errorf("%w: missing EIP-3009 authorization", ErrMalformed)
	}
	b, _ := json.Marshal(a)
	if err := json.Unmarshal(b, &p.Auth); err != nil {
		return nil, fmt.Errorf("%w: authorization: %v", ErrMalformed, err)
	}
	if sig, _ := p.payload["signature"].(string); sig == "" {
		return nil, fmt.Errorf("%w: missing signature", ErrMalformed)
	}
	au := p.Auth
	if !evm.IsAddress(au.From) || !evm.IsAddress(au.To) || !nonceRe.MatchString(au.Nonce) ||
		!uintRe.MatchString(au.Value) || !uintRe.MatchString(au.ValidAfter) || !uintRe.MatchString(au.ValidBefore) {
		return nil, fmt.Errorf("%w: malformed authorization fields", ErrMalformed)
	}
	return p, nil
}

// Payer returns the lowercase payer address.
func (p *Payment) Payer() string { return strings.ToLower(p.Auth.From) }

// Nonce returns the lowercase EIP-3009 nonce.
func (p *Payment) Nonce() string { return strings.ToLower(p.Auth.Nonce) }

// ValidBefore returns validBefore as Unix seconds.
func (p *Payment) ValidBefore() int64 { return parseUnix(p.Auth.ValidBefore) }

// ValidAfter returns validAfter as Unix seconds.
func (p *Payment) ValidAfter() int64 { return parseUnix(p.Auth.ValidAfter) }

func parseUnix(s string) int64 {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok || !n.IsInt64() {
		return 1<<62 - 1
	}
	return n.Int64()
}

// Match checks that the payment is for offer. It returns "" on success or an x402
// reason code.
func (p *Payment) Match(o Offer) string {
	switch p.Version {
	case 2:
		a := p.V2.Accepted
		if a.Scheme != "exact" {
			return reasonUnsupportedScheme
		}
		// Exact match of the advertised strings, as the Go reference server does
		// (digest x402.md §5.1, FindMatchingRequirements).
		if a.Network != o.V2.Network || a.Asset != o.V2.Asset || a.Amount != o.V2.Amount ||
			a.PayTo != o.V2.PayTo || a.MaxTimeoutSeconds != o.V2.MaxTimeoutSeconds {
			return reasonNoMatch
		}
		for k, v := range o.V2.Extra {
			if fmt.Sprint(a.Extra[k]) != fmt.Sprint(v) {
				return reasonNoMatch
			}
		}
	case 1:
		if p.V1.Scheme != "exact" {
			return reasonUnsupportedScheme
		}
		if p.V1.Network == "" || p.V1.Network != evm.V1NetworkName(o.V2.Network) {
			return reasonNoMatch
		}
	}
	if !strings.EqualFold(p.Auth.To, o.V2.PayTo) {
		return reasonRecipientMismatch
	}
	if p.Auth.Value != o.V2.Amount {
		return reasonValueMismatch
	}
	return ""
}

// Requirements returns the JSON requirements to send to the facilitator, shaped for
// the payment's protocol version.
func (p *Payment) Requirements(o Offer) ([]byte, error) {
	if p.Version == 1 {
		r, ok := o.V1()
		if !ok {
			return nil, fmt.Errorf("network %s has no x402 v1 name", o.V2.Network)
		}
		return json.Marshal(r)
	}
	return json.Marshal(o.V2)
}

// SettlementHeader returns the response header name for the payment's version.
func (p *Payment) SettlementHeader() string {
	if p.Version == 1 {
		return HeaderXPaymentResponse
	}
	return HeaderPaymentResponse
}

// FailureResponse builds a settlement-failure SettleResponse.
func FailureResponse(reason, payer, network string) *x402.SettleResponse {
	return &x402.SettleResponse{Success: false, ErrorReason: reason, Payer: payer, Transaction: "", Network: x402.Network(network)}
}

// AtomicToUSDMicros converts an atomic token amount to USD micros, assuming a USD
// stablecoin (used for telemetry only).
func AtomicToUSDMicros(amount string, decimals int) int64 {
	n, ok := new(big.Int).SetString(amount, 10)
	if !ok {
		return 0
	}
	switch {
	case decimals > 6:
		n.Quo(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals-6)), nil))
	case decimals < 6:
		n.Mul(n, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(6-decimals)), nil))
	}
	if !n.IsInt64() {
		return 1<<62 - 1
	}
	return n.Int64()
}
