// Package commerce is the commerce core of SPEC §5.5: checkout sessions shared by
// ACP (2026-04-17), UCP (2026-08-25) and the ACP MCP binding, catalog drivers,
// the Order-First saga for Stripe Shared Payment Tokens and order webhooks.
//
// Protocol adapters (acp.go, ucp.go, mcptools.go) translate wire objects to the
// internal Session and back; all state transitions live in core.go and saga.go.
package commerce

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// Internal session states (SPEC §4 checkout_sessions.internal_state).
const (
	StateIncomplete = "incomplete"
	StateReady      = "ready"
	StateEscalated  = "escalated"
	StateProcessing = "processing"
	StateCompleted  = "completed"
	StateCanceled   = "canceled"
)

// Saga steps (SPEC §4 checkout_sessions.saga_step, §5.5).
const (
	StepNone         = "none"
	StepCreateOrder  = "creating_pending_order"
	StepVerifyTotals = "verifying_totals"
	StepCharge       = "charging_payment"
	StepCapture      = "capturing_payment"
	StepMarkPaid     = "marking_order_paid"
	StepCompensating = "compensating"
	StepDone         = "done"
)

// Protocols.
const (
	ProtoACP = "acp"
	ProtoUCP = "ucp"
	ProtoMCP = "mcp"
)

// Fulfillment kinds of offers.
const (
	KindPhysical = "physical"
	KindDigital  = "digital"
)

// Message types and severities (shared vocabulary of ACP and UCP messages).
const (
	MsgError   = "error"
	MsgWarning = "warning"
	MsgInfo    = "info"

	SevRecoverable   = "recoverable"
	SevBuyerInput    = "requires_buyer_input"
	SevBuyerReview   = "requires_buyer_review"
	SevUnrecoverable = "unrecoverable"
)

// Offer is a row of the offers table.
type Offer struct {
	OfferID         string            `json:"offer_id"`
	SKU             string            `json:"sku,omitempty"`
	GTIN            string            `json:"gtin,omitempty"`
	ParentGroupID   string            `json:"parent_group_id,omitempty"`
	Title           string            `json:"title"`
	Description     string            `json:"description"`
	Brand           string            `json:"brand,omitempty"`
	Category        string            `json:"category,omitempty"`
	PriceMinor      int64             `json:"price_minor"`
	Currency        string            `json:"currency"`
	Availability    string            `json:"availability"`
	StockQty        *int64            `json:"stock_qty,omitempty"`
	Condition       string            `json:"item_condition,omitempty"`
	FulfillmentKind string            `json:"fulfillment_kind"`
	Attributes      map[string]string `json:"attributes,omitempty"`
	Images          []string          `json:"images,omitempty"`
	SourceURL       string            `json:"source_url"`
	CheckoutURL     string            `json:"checkout_url,omitempty"`
}

// Line is a checkout line item.
type Line struct {
	ID         string `json:"id"`
	OfferID    string `json:"offer_id"`
	Title      string `json:"title"`
	Quantity   int64  `json:"quantity"`
	UnitMinor  int64  `json:"unit_minor"`
	TotalMinor int64  `json:"total_minor"`
	TaxMinor   int64  `json:"tax_minor"`
	ImageURL   string `json:"image_url,omitempty"`
	URL        string `json:"url,omitempty"`
	Kind       string `json:"kind"`
	SKU        string `json:"sku,omitempty"`
	// Available reports whether the offer can currently be bought in this quantity.
	Available bool `json:"available"`
}

// Address is a buyer address (PII).
type Address struct {
	Name       string `json:"name,omitempty"`
	FirstName  string `json:"first_name,omitempty"`
	LastName   string `json:"last_name,omitempty"`
	Line1      string `json:"line1"`
	Line2      string `json:"line2,omitempty"`
	City       string `json:"city"`
	State      string `json:"state,omitempty"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
	Phone      string `json:"phone,omitempty"`
}

// Buyer is the buyer contact (PII).
type Buyer struct {
	Email     string `json:"email,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
	Phone     string `json:"phone,omitempty"`
}

// FullName returns "first last".
func (b *Buyer) FullName() string {
	if b == nil {
		return ""
	}
	return strings.TrimSpace(b.FirstName + " " + b.LastName)
}

// Option is a fulfillment option.
type Option struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // shipping | digital
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	AmountMinor int64  `json:"amount_minor"`
	TaxMinor    int64  `json:"tax_minor"`
	Carrier     string `json:"carrier,omitempty"`
	// Upstream identifiers (WooCommerce package and rate id).
	PackageID int64  `json:"package_id,omitempty"`
	MethodID  string `json:"method_id,omitempty"`
}

// Totals are session totals in minor units.
type Totals struct {
	Subtotal    int64 `json:"subtotal"`
	Discount    int64 `json:"discount"`
	Fulfillment int64 `json:"fulfillment"`
	Tax         int64 `json:"tax"`
	Total       int64 `json:"total"`
	// Exact reports whether the total is final (false for json_ld quotes, where
	// shipping and taxes are calculated by the merchant's own checkout).
	Exact bool `json:"exact"`
}

// Message is a checkout message.
type Message struct {
	Type     string `json:"type"`
	Code     string `json:"code,omitempty"`
	Content  string `json:"content"`
	Param    string `json:"param,omitempty"` // JSONPath of the field (ACP param, UCP path)
	Severity string `json:"severity,omitempty"`
}

// Meta holds non-PII protocol data of a session.
type Meta struct {
	MinorUnit      int               `json:"minor_unit"`
	UCPVersion     string            `json:"ucp_version,omitempty"`
	UCPAgent       string            `json:"ucp_agent,omitempty"`
	UCPCaps        []string          `json:"ucp_capabilities,omitempty"`
	ACPVersion     string            `json:"acp_version,omitempty"`
	Locale         string            `json:"locale,omitempty"`
	OrderPermalink string            `json:"order_permalink,omitempty"`
	OrderNumber    string            `json:"order_number,omitempty"`
	DeclineCode    string            `json:"decline_code,omitempty"`
	Extra          map[string]string `json:"extra,omitempty"`
}

// Session is a checkout session (SPEC §4 checkout_sessions).
type Session struct {
	ID              string
	Protocol        string
	ActorHash       string
	State           string
	SagaStep        string
	Currency        string // ISO 4217, upper case
	Lines           []Line
	Buyer           *Buyer
	Shipping        *Address
	Options         []Option
	Selected        []string // selected option ids (D6)
	Totals          Totals
	Messages        []Message
	ContinueURL     string
	CartToken       string
	UpstreamOrderID string
	PaymentProvider string
	PaymentIntentID string
	ChargeID        string
	PaymentAttempt  int
	SPTToken        string
	Meta            Meta
	WebhookTarget   string
	PIIRedacted     bool
	LeaseExpiresAt  int64
	ExpiresAt       int64
	CompletedAt     int64
	CreatedAt       int64
	UpdatedAt       int64
	Version         int64

	// Order is filled for completed sessions.
	Order *Order
}

// NeedsShipping reports whether any line is physical.
func (s *Session) NeedsShipping() bool {
	for _, l := range s.Lines {
		if l.Kind != KindDigital {
			return true
		}
	}
	return false
}

// SelectedOption returns the selected shipping option, if any.
func (s *Session) SelectedOption() *Option {
	for _, id := range s.Selected {
		for i := range s.Options {
			if s.Options[i].ID == id {
				return &s.Options[i]
			}
		}
	}
	return nil
}

// Errors returns the error messages of the session.
func (s *Session) Errors() []Message {
	var out []Message
	for _, m := range s.Messages {
		if m.Type == MsgError {
			out = append(out, m)
		}
	}
	return out
}

// Order is a row of the orders table plus protocol data.
type Order struct {
	OrderID         string
	SessionID       string
	UpstreamOrderID string
	Protocol        string
	Status          string // processing | shipped | delivered | canceled | refunded
	Tracking        []Tracking
	Totals          Totals
	CreatedAt       int64
	UpdatedAt       int64
}

// Tracking is a shipment of an order.
type Tracking struct {
	Carrier    string `json:"carrier,omitempty"`
	Number     string `json:"tracking_number,omitempty"`
	URL        string `json:"tracking_url,omitempty"`
	Status     string `json:"status,omitempty"` // shipped | delivered
	OccurredAt int64  `json:"occurred_at"`
	// Refunds are recorded as tracking entries of kind "refund" with an amount.
	Kind        string `json:"kind,omitempty"`
	AmountMinor int64  `json:"amount_minor,omitempty"`
}

// Order statuses (internal, SPEC §4; mapped per protocol, SPEC_LOCK_NOTES A5/U6).
const (
	OrderProcessing = "processing"
	OrderShipped    = "shipped"
	OrderDelivered  = "delivered"
	OrderCanceled   = "canceled"
	OrderRefunded   = "refunded"
)

// newID returns prefix + 24 hex characters (96 random bits).
func newID(prefix string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

// Problem is a protocol-level failure that cannot be expressed as a session with
// messages (it maps to ACP Error / UCP {code, content} with an HTTP status).
type Problem struct {
	Status     int
	Type       string // ACP Error.type: invalid_request | processing_error | service_unavailable
	Code       string
	Message    string
	Param      string
	RetryAfter int
}

func (p *Problem) Error() string { return p.Code + ": " + p.Message }

func badRequest(code, msg, param string) *Problem {
	return &Problem{Status: 400, Type: "invalid_request", Code: code, Message: msg, Param: param}
}

func notFound() *Problem {
	return &Problem{Status: 404, Type: "invalid_request", Code: "not_found", Message: "checkout session not found"}
}

func internalError(msg string) *Problem {
	return &Problem{Status: 500, Type: "processing_error", Code: "processing_error", Message: msg}
}

func unavailable(msg string, retry int) *Problem {
	return &Problem{Status: 503, Type: "service_unavailable", Code: "service_unavailable", Message: msg, RetryAfter: retry}
}
