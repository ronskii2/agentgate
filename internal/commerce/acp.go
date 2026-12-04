package commerce

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/ronskii2/agentgate/internal/gateway"
)

// ACP 2026-04-17 REST binding (digest acp.md §1-6, §9; SPEC_LOCK_NOTES A1-A10).
// Wire objects follow spec/2026-04-17/json-schema/schema.agentic_checkout.json,
// which has additionalProperties:false almost everywhere: only schema fields are
// emitted.

// ACPVersion is the only supported ACP API version.
const ACPVersion = "2026-04-17"

// ACPBase is the REST base path; discovery advertises {origin}/acp as api_base_url.
const ACPBase = "/acp"

// ACP payment handler for Stripe Shared Payment Tokens (canonical example
// examples.agentic_checkout.json:65-88).
const (
	acpHandlerID      = "card_tokenized"
	acpHandlerName    = "dev.acp.tokenized.card"
	acpHandlerVersion = "2026-01-22"
)

// ---- wire types ----

type acpError struct {
	Type              string   `json:"type"`
	Code              string   `json:"code"`
	Message           string   `json:"message"`
	Param             string   `json:"param,omitempty"`
	SupportedVersions []string `json:"supported_versions,omitempty"`
}

type acpTotal struct {
	Type        string `json:"type"`
	DisplayText string `json:"display_text"`
	Amount      int64  `json:"amount"`
	Description string `json:"description,omitempty"`
}

type acpItem struct {
	ID string `json:"id"`
}

type acpLineItem struct {
	ID                 string     `json:"id"`
	Item               acpItem    `json:"item"`
	Quantity           int64      `json:"quantity"`
	Name               string     `json:"name,omitempty"`
	Images             []string   `json:"images,omitempty"`
	UnitAmount         int64      `json:"unit_amount"`
	ProductID          string     `json:"product_id,omitempty"`
	SKU                string     `json:"sku,omitempty"`
	AvailabilityStatus string     `json:"availability_status,omitempty"`
	Totals             []acpTotal `json:"totals"`
}

type acpAddress struct {
	Name       string `json:"name"`
	LineOne    string `json:"line_one"`
	LineTwo    string `json:"line_two,omitempty"`
	City       string `json:"city"`
	State      string `json:"state"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
}

type acpFulfillmentDetails struct {
	Name        string      `json:"name,omitempty"`
	PhoneNumber string      `json:"phone_number,omitempty"`
	Email       string      `json:"email,omitempty"`
	Address     *acpAddress `json:"address,omitempty"`
}

type acpBuyer struct {
	Email       string `json:"email"`
	FirstName   string `json:"first_name,omitempty"`
	LastName    string `json:"last_name,omitempty"`
	FullName    string `json:"full_name,omitempty"`
	PhoneNumber string `json:"phone_number,omitempty"`
}

type acpOption struct {
	Type        string     `json:"type"`
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Carrier     string     `json:"carrier,omitempty"`
	Totals      []acpTotal `json:"totals"`
}

type acpSelected struct {
	Type     string   `json:"type"`
	OptionID string   `json:"option_id"`
	ItemIDs  []string `json:"item_ids"`
}

type acpMessage struct {
	Type        string `json:"type"`
	Code        string `json:"code,omitempty"`
	Param       string `json:"param,omitempty"`
	ContentType string `json:"content_type"`
	Content     string `json:"content"`
	Resolution  string `json:"resolution,omitempty"`
}

type acpLink struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type acpHandler struct {
	ID                      string         `json:"id"`
	Name                    string         `json:"name"`
	DisplayName             string         `json:"display_name,omitempty"`
	Version                 string         `json:"version"`
	Spec                    string         `json:"spec"`
	RequiresDelegatePayment bool           `json:"requires_delegate_payment"`
	RequiresPCICompliance   bool           `json:"requires_pci_compliance"`
	PSP                     string         `json:"psp"`
	ConfigSchema            string         `json:"config_schema"`
	InstrumentSchemas       []string       `json:"instrument_schemas"`
	Config                  map[string]any `json:"config"`
}

type acpCapabilities struct {
	Payment       *acpPayment       `json:"payment,omitempty"`
	Interventions *acpInterventions `json:"interventions,omitempty"`
}

type acpPayment struct {
	Handlers []acpHandler `json:"handlers"`
}

type acpInterventions struct {
	Supported   []string `json:"supported"`
	Required    []string `json:"required,omitempty"`
	Enforcement string   `json:"enforcement,omitempty"`
}

type acpProtocol struct {
	Version string `json:"version"`
}

type acpOrderRef struct {
	ID                string          `json:"id"`
	CheckoutSessionID string          `json:"checkout_session_id"`
	PermalinkURL      string          `json:"permalink_url"`
	Type              string          `json:"type,omitempty"`
	OrderNumber       string          `json:"order_number,omitempty"`
	Status            string          `json:"status,omitempty"`
	Support           *acpSupport     `json:"support,omitempty"`
	LineItems         []acpOrderLine  `json:"line_items,omitempty"`
	Fulfillments      []acpFulfill    `json:"fulfillments,omitempty"`
	Adjustments       []acpAdjustment `json:"adjustments,omitempty"`
	Totals            []acpTotal      `json:"totals,omitempty"`
}

type acpSupport struct {
	Email string `json:"email,omitempty"`
}

type acpOrderLine struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	ProductID string      `json:"product_id,omitempty"`
	ImageURL  string      `json:"image_url,omitempty"`
	URL       string      `json:"url,omitempty"`
	UnitPrice int64       `json:"unit_price"`
	Subtotal  int64       `json:"subtotal"`
	Quantity  acpQuantity `json:"quantity"`
	Status    string      `json:"status,omitempty"`
}

type acpQuantity struct {
	Ordered   int64 `json:"ordered"`
	Current   int64 `json:"current"`
	Fulfilled int64 `json:"fulfilled"`
}

type acpFulfill struct {
	ID              string           `json:"id"`
	Type            string           `json:"type"`
	Status          string           `json:"status,omitempty"`
	LineItems       []acpLineRef     `json:"line_items,omitempty"`
	Carrier         string           `json:"carrier,omitempty"`
	TrackingNumber  string           `json:"tracking_number,omitempty"`
	TrackingURL     string           `json:"tracking_url,omitempty"`
	DigitalDelivery *acpDigitalDeliv `json:"digital_delivery,omitempty"`
}

type acpLineRef struct {
	ID       string `json:"id"`
	Quantity int64  `json:"quantity"`
}

type acpDigitalDeliv struct {
	AccessURL string `json:"access_url,omitempty"`
}

type acpAdjustment struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	OccurredAt string `json:"occurred_at"`
	Status     string `json:"status"`
	Amount     int64  `json:"amount,omitempty"`
	Currency   string `json:"currency,omitempty"`
}

type acpSession struct {
	ID                 string                 `json:"id"`
	Protocol           acpProtocol            `json:"protocol"`
	Capabilities       acpCapabilities        `json:"capabilities"`
	Buyer              *acpBuyer              `json:"buyer,omitempty"`
	Status             string                 `json:"status"`
	Currency           string                 `json:"currency"`
	Locale             string                 `json:"locale,omitempty"`
	LineItems          []acpLineItem          `json:"line_items"`
	FulfillmentDetails *acpFulfillmentDetails `json:"fulfillment_details,omitempty"`
	FulfillmentOptions []acpOption            `json:"fulfillment_options"`
	Selected           []acpSelected          `json:"selected_fulfillment_options,omitempty"`
	Totals             []acpTotal             `json:"totals"`
	Messages           []acpMessage           `json:"messages"`
	Links              []acpLink              `json:"links"`
	CreatedAt          string                 `json:"created_at,omitempty"`
	UpdatedAt          string                 `json:"updated_at,omitempty"`
	ExpiresAt          string                 `json:"expires_at,omitempty"`
	ContinueURL        string                 `json:"continue_url,omitempty"`
	Order              *acpOrderRef           `json:"order,omitempty"`
}

// ---- status mapping (SPEC_LOCK_NOTES A5, A8) ----

func acpStatus(s *Session) string {
	switch s.State {
	case StateReady:
		return "ready_for_payment"
	case StateEscalated:
		return "requires_escalation"
	case StateProcessing:
		return "complete_in_progress"
	case StateCompleted:
		return "completed"
	case StateCanceled:
		if s.Meta.Extra["expired"] == "1" {
			return "expired"
		}
		return "canceled"
	default:
		return "not_ready_for_payment"
	}
}

func acpOrderStatus(st string) string {
	switch st {
	case OrderShipped:
		return "shipped"
	case OrderDelivered:
		return "completed"
	case OrderCanceled, OrderRefunded:
		return "canceled"
	default:
		return "confirmed"
	}
}

var acpErrorCodes = map[string]bool{"missing": true, "invalid": true, "out_of_stock": true, "payment_declined": true,
	"requires_sign_in": true, "requires_3ds": true, "low_stock": true, "quantity_exceeded": true, "coupon_invalid": true,
	"coupon_expired": true, "minimum_not_met": true, "maximum_exceeded": true, "region_restricted": true,
	"age_verification_required": true, "approval_required": true, "unsupported": true, "not_found": true, "conflict": true,
	"rate_limited": true, "expired": true, "intervention_required": true}

var acpWarningCodes = map[string]bool{"low_stock": true, "high_demand": true, "shipping_delay": true, "price_change": true,
	"expiring_promotion": true, "limited_availability": true}

func acpMessages(s *Session) []acpMessage {
	out := []acpMessage{}
	for _, m := range s.Messages {
		am := acpMessage{Type: m.Type, Code: m.Code, Param: m.Param, ContentType: "plain", Content: m.Content}
		switch m.Severity {
		case SevRecoverable, SevBuyerInput, SevBuyerReview:
			am.Resolution = m.Severity
		}
		switch m.Type {
		case MsgError:
			if !acpErrorCodes[am.Code] {
				// Hand-off and other AgentGate codes have no ACP error code: the
				// status (requires_escalation) carries the meaning; say it as info.
				am.Type, am.Code = MsgInfo, ""
			}
		case MsgWarning:
			if !acpWarningCodes[am.Code] {
				am.Type, am.Code = MsgInfo, ""
			}
		default:
			am.Type, am.Code = MsgInfo, ""
		}
		out = append(out, am)
	}
	return out
}

func acpSessionTotals(t Totals) []acpTotal {
	out := []acpTotal{
		{Type: "items_base_amount", DisplayText: "Item(s) total", Amount: t.Subtotal},
		{Type: "subtotal", DisplayText: "Subtotal", Amount: t.Subtotal - t.Discount},
	}
	if t.Discount != 0 {
		out = append(out, acpTotal{Type: "discount", DisplayText: "Discount", Amount: t.Discount})
	}
	out = append(out,
		acpTotal{Type: "fulfillment", DisplayText: "Shipping", Amount: t.Fulfillment},
		acpTotal{Type: "tax", DisplayText: "Tax", Amount: t.Tax})
	total := acpTotal{Type: "total", DisplayText: "Total", Amount: t.Total}
	if !t.Exact {
		total.Description = "Estimate: shipping and taxes are calculated on the merchant's checkout page."
	}
	return append(out, total)
}

func (c *Core) acpLinks() []acpLink {
	m := c.Cfg.Merchant
	out := []acpLink{}
	if m.TermsURL != "" {
		out = append(out, acpLink{Type: "terms_of_use", URL: m.TermsURL})
	}
	if m.PrivacyURL != "" {
		out = append(out, acpLink{Type: "privacy_policy", URL: m.PrivacyURL})
	}
	if m.ReturnPolicyURL != "" {
		out = append(out, acpLink{Type: "return_policy", URL: m.ReturnPolicyURL})
	}
	return out
}

func (c *Core) acpCapabilities() acpCapabilities {
	caps := acpCapabilities{Payment: &acpPayment{Handlers: []acpHandler{}},
		// Agent-side 3DS is not offered (D7): the intersection is always empty.
		Interventions: &acpInterventions{Supported: []string{}}}
	if c.Stripe != nil && !c.Backend.Stateless() {
		cfg := map[string]any{"psp": "stripe"}
		if c.Cfg.Stripe.AccountID != "" {
			cfg["merchant_id"] = c.Cfg.Stripe.AccountID
		}
		caps.Payment.Handlers = append(caps.Payment.Handlers, acpHandler{
			ID: acpHandlerID, Name: acpHandlerName, DisplayName: "Card", Version: acpHandlerVersion,
			Spec: "https://acp.dev/handlers/tokenized.card", RequiresDelegatePayment: true, PSP: "stripe",
			ConfigSchema:      "https://acp.dev/schemas/handlers/tokenized.card/config.json",
			InstrumentSchemas: []string{"https://acp.dev/schemas/handlers/tokenized.card/instrument.json"},
			Config:            cfg,
		})
	}
	return caps
}

// ACPSession renders a session as an ACP CheckoutSession.
func (c *Core) ACPSession(s *Session) *acpSession {
	out := &acpSession{ID: s.ID, Protocol: acpProtocol{Version: ACPVersion}, Capabilities: c.acpCapabilities(),
		Status: acpStatus(s), Currency: strings.ToLower(s.Currency), Locale: s.Meta.Locale,
		LineItems: []acpLineItem{}, FulfillmentOptions: []acpOption{}, Totals: acpSessionTotals(s.Totals),
		Messages: acpMessages(s), Links: c.acpLinks(), CreatedAt: rfc3339(s.CreatedAt), UpdatedAt: rfc3339(s.UpdatedAt)}
	if s.State == StateIncomplete || s.State == StateReady || s.State == StateEscalated {
		out.ExpiresAt = rfc3339(s.ExpiresAt)
	}
	for _, l := range s.Lines {
		li := acpLineItem{ID: l.ID, Item: acpItem{ID: l.OfferID}, Quantity: l.Quantity, Name: l.Title, UnitAmount: l.UnitMinor,
			ProductID: l.OfferID, SKU: l.SKU, Totals: []acpTotal{
				{Type: "items_base_amount", DisplayText: "Base amount", Amount: l.TotalMinor},
				{Type: "subtotal", DisplayText: "Subtotal", Amount: l.TotalMinor},
				{Type: "tax", DisplayText: "Tax", Amount: l.TaxMinor},
				{Type: "total", DisplayText: "Total", Amount: l.TotalMinor + l.TaxMinor},
			}}
		if l.ImageURL != "" {
			li.Images = []string{l.ImageURL}
		}
		if l.Available {
			li.AvailabilityStatus = "in_stock"
		} else {
			li.AvailabilityStatus = "out_of_stock"
		}
		out.LineItems = append(out.LineItems, li)
	}
	if s.Buyer != nil && s.Buyer.Email != "" {
		out.Buyer = &acpBuyer{Email: s.Buyer.Email, FirstName: s.Buyer.FirstName, LastName: s.Buyer.LastName,
			FullName: s.Buyer.FullName(), PhoneNumber: s.Buyer.Phone}
	}
	if s.Shipping != nil {
		a := s.Shipping
		name := a.Name
		if name == "" {
			name = strings.TrimSpace(a.FirstName + " " + a.LastName)
		}
		out.FulfillmentDetails = &acpFulfillmentDetails{Name: name, PhoneNumber: a.Phone, Address: &acpAddress{Name: name,
			LineOne: a.Line1, LineTwo: a.Line2, City: a.City, State: a.State, Country: a.Country, PostalCode: a.PostalCode}}
		if s.Buyer != nil {
			out.FulfillmentDetails.Email = s.Buyer.Email
		}
	}
	for _, o := range s.Options {
		out.FulfillmentOptions = append(out.FulfillmentOptions, acpOption{Type: o.Type, ID: o.ID, Title: o.Title,
			Description: o.Description, Carrier: o.Carrier, Totals: []acpTotal{
				{Type: "fulfillment", DisplayText: o.Title, Amount: o.AmountMinor},
				{Type: "tax", DisplayText: "Tax", Amount: o.TaxMinor},
				{Type: "total", DisplayText: "Total", Amount: o.AmountMinor + o.TaxMinor},
			}})
	}
	for _, id := range s.Selected {
		for _, o := range s.Options {
			if o.ID != id {
				continue
			}
			sel := acpSelected{Type: o.Type, OptionID: o.ID, ItemIDs: []string{}}
			for _, l := range s.Lines {
				if (o.Type == "digital") == (l.Kind == KindDigital) {
					sel.ItemIDs = append(sel.ItemIDs, l.OfferID)
				}
			}
			out.Selected = append(out.Selected, sel)
		}
	}
	if s.State == StateEscalated || c.Backend.Stateless() {
		out.ContinueURL = s.ContinueURL
	}
	if s.State == StateCompleted && s.Order != nil {
		out.Order = &acpOrderRef{ID: s.Order.OrderID, CheckoutSessionID: s.ID, PermalinkURL: c.permalink(s.Order),
			Type: "order", OrderNumber: s.Meta.OrderNumber, Status: acpOrderStatus(s.Order.Status)}
	}
	return out
}

func (c *Core) permalink(o *Order) string { return c.base() + "/_agentgate/orders/" + o.OrderID }

// ACPOrder renders the full ACP Order (webhook payloads, SPEC_LOCK_NOTES A4/A5).
func (c *Core) ACPOrder(s *Session, o *Order) *acpOrderRef {
	out := &acpOrderRef{ID: o.OrderID, CheckoutSessionID: o.SessionID, PermalinkURL: c.permalink(o), Type: "order",
		Status: acpOrderStatus(o.Status), LineItems: []acpOrderLine{}, Totals: acpSessionTotals(o.Totals)}
	out.Totals[len(out.Totals)-1].Description = ""
	if c.Cfg.Merchant.SupportEmail != "" {
		out.Support = &acpSupport{Email: c.Cfg.Merchant.SupportEmail}
	}
	cur := ""
	if s != nil {
		out.OrderNumber = s.Meta.OrderNumber
		cur = strings.ToLower(s.Currency)
		for _, l := range s.Lines {
			current := l.Quantity
			if o.Status == OrderCanceled || o.Status == OrderRefunded {
				current = 0
			}
			fulfilled := int64(0)
			if o.Status == OrderDelivered || o.Status == OrderShipped || l.Kind == KindDigital && current > 0 {
				fulfilled = current
			}
			ol := acpOrderLine{ID: l.ID, Title: l.Title, ProductID: l.OfferID, ImageURL: l.ImageURL, URL: l.URL, UnitPrice: l.UnitMinor,
				Subtotal: l.UnitMinor * l.Quantity, Quantity: acpQuantity{Ordered: l.Quantity, Current: current, Fulfilled: fulfilled}}
			switch {
			case current == 0:
				ol.Status = "removed"
			case fulfilled == current:
				ol.Status = "fulfilled"
			default:
				ol.Status = "processing"
			}
			out.LineItems = append(out.LineItems, ol)
			if l.Kind == KindDigital && current > 0 {
				f := acpFulfill{ID: "ful_" + l.ID, Type: "digital", Status: "delivered", LineItems: []acpLineRef{{ID: l.ID, Quantity: l.Quantity}}}
				if u := c.deliveryURL(o, l.OfferID); u != "" {
					f.DigitalDelivery = &acpDigitalDeliv{AccessURL: u}
				}
				out.Fulfillments = append(out.Fulfillments, f)
			}
		}
	}
	var refunded int64
	for i, t := range o.Tracking {
		if t.Kind == "refund" {
			refunded += t.AmountMinor
			out.Adjustments = append(out.Adjustments, acpAdjustment{ID: fmt.Sprintf("adj_%s_%d", o.OrderID, i), Type: "refund",
				OccurredAt: rfc3339(t.OccurredAt), Status: "completed", Amount: t.AmountMinor, Currency: cur})
			continue
		}
		status := "shipped"
		if t.Status == OrderDelivered {
			status = "delivered"
		}
		out.Fulfillments = append(out.Fulfillments, acpFulfill{ID: fmt.Sprintf("ful_%s_%d", o.OrderID, i), Type: "shipping",
			Status: status, Carrier: t.Carrier, TrackingNumber: t.Number, TrackingURL: t.URL})
	}
	if refunded > 0 {
		out.Totals = append(out.Totals, acpTotal{Type: "amount_refunded", DisplayText: "Refunded", Amount: refunded})
	}
	return out
}

func (c *Core) deliveryURL(o *Order, offerID string) string {
	t := c.Cfg.Digital.DeliveryURLTemplate
	if t == "" {
		return ""
	}
	return strings.NewReplacer("{order_id}", o.OrderID, "{offer_id}", offerID).Replace(t)
}

// ---- request parsing ----

type acpAddressIn struct {
	Name       string `json:"name"`
	LineOne    string `json:"line_one"`
	LineTwo    string `json:"line_two"`
	City       string `json:"city"`
	State      string `json:"state"`
	Country    string `json:"country"`
	PostalCode string `json:"postal_code"`
	Company    string `json:"company"`
}

func splitName(n string) (string, string) {
	n = strings.TrimSpace(n)
	if i := strings.LastIndex(n, " "); i > 0 {
		return n[:i], n[i+1:]
	}
	return n, ""
}

func decodeField(raw map[string]json.RawMessage, k string, v any) *Problem {
	if err := json.Unmarshal(raw[k], v); err != nil {
		return badRequest("invalid", fmt.Sprintf("%s is malformed: %v", k, err), "$."+k)
	}
	return nil
}

// parseLineItems accepts ACP Item objects ({id}) with a lenient integer quantity
// (digest acp.md §3.4 OPEN QUESTION 2) and the legacy "items" alias.
func parseLineItems(raw json.RawMessage, field string) ([]LineInput, *Problem) {
	var items []struct {
		ID       string          `json:"id"`
		Quantity json.RawMessage `json:"quantity"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, badRequest("invalid", field+" must be an array of items", "$."+field)
	}
	var out []LineInput
	for i, it := range items {
		if strings.TrimSpace(it.ID) == "" {
			return nil, badRequest("missing", "item id is required", fmt.Sprintf("$.%s[%d].id", field, i))
		}
		q := int64(1)
		if len(it.Quantity) > 0 && string(it.Quantity) != "null" {
			var f float64
			if json.Unmarshal(it.Quantity, &f) != nil || f != float64(int64(f)) || f < 1 {
				return nil, badRequest("invalid", "quantity must be a positive integer", fmt.Sprintf("$.%s[%d].quantity", field, i))
			}
			q = int64(f)
		}
		out = append(out, LineInput{OfferID: it.ID, Quantity: q})
	}
	return out, nil
}

func parseACPInput(raw map[string]json.RawMessage) (SessionInput, *Problem) {
	var in SessionInput
	for _, f := range []string{"line_items", "items"} {
		if present(raw, f) && !isNull(raw, f) {
			lines, p := parseLineItems(raw[f], f)
			if p != nil {
				return in, p
			}
			in.Lines, in.LinesSet = lines, true
			break
		}
	}
	if present(raw, "currency") {
		_ = json.Unmarshal(raw["currency"], &in.Currency)
	}
	if present(raw, "locale") {
		_ = json.Unmarshal(raw["locale"], &in.Locale)
	}
	if isNull(raw, "buyer") {
		in.ClearBuyer = true
	} else if present(raw, "buyer") {
		var b acpBuyer
		if p := decodeField(raw, "buyer", &b); p != nil {
			return in, p
		}
		in.Buyer = &Buyer{Email: strings.TrimSpace(b.Email), FirstName: b.FirstName, LastName: b.LastName, Phone: b.PhoneNumber}
		if in.Buyer.FirstName == "" && b.FullName != "" {
			in.Buyer.FirstName, in.Buyer.LastName = splitName(b.FullName)
		}
	}
	if isNull(raw, "fulfillment_details") {
		in.ClearShipping = true
	} else if present(raw, "fulfillment_details") {
		var fd struct {
			Name        string        `json:"name"`
			PhoneNumber string        `json:"phone_number"`
			Email       string        `json:"email"`
			Address     *acpAddressIn `json:"address"`
		}
		if p := decodeField(raw, "fulfillment_details", &fd); p != nil {
			return in, p
		}
		if a := fd.Address; a != nil {
			name := a.Name
			if name == "" {
				name = fd.Name
			}
			first, last := splitName(name)
			in.Shipping = &Address{Name: name, FirstName: first, LastName: last, Line1: a.LineOne, Line2: a.LineTwo, City: a.City,
				State: a.State, Country: a.Country, PostalCode: a.PostalCode, Phone: fd.PhoneNumber}
		}
		// The create example carries the contact only in fulfillment_details.
		if in.Buyer == nil && !in.ClearBuyer && fd.Email != "" {
			first, last := splitName(fd.Name)
			in.Buyer = &Buyer{Email: strings.TrimSpace(fd.Email), FirstName: first, LastName: last, Phone: fd.PhoneNumber}
		}
	}
	if isNull(raw, "selected_fulfillment_options") {
		in.Selected, in.SelectedSet = []string{}, true
	} else if present(raw, "selected_fulfillment_options") {
		var sel []map[string]json.RawMessage
		if p := decodeField(raw, "selected_fulfillment_options", &sel); p != nil {
			return in, p
		}
		in.SelectedSet = true
		in.Selected = []string{}
		for _, s := range sel {
			var id string
			if present(s, "option_id") {
				_ = json.Unmarshal(s["option_id"], &id)
			} else {
				// Tolerate the nested shape of the inline OAS example (digest §3.6).
				for _, k := range []string{"shipping", "digital", "pickup", "local_delivery"} {
					if present(s, k) {
						var n struct {
							OptionID string `json:"option_id"`
						}
						_ = json.Unmarshal(s[k], &n)
						id = n.OptionID
					}
				}
			}
			if id != "" {
				in.Selected = append(in.Selected, id)
			}
		}
	}
	return in, nil
}

// parseACPPayment reads CheckoutSessionCompleteRequest.payment_data.
func parseACPPayment(raw map[string]json.RawMessage) (PaymentInput, *Problem) {
	var pay PaymentInput
	if present(raw, "buyer") && !isNull(raw, "buyer") {
		var b acpBuyer
		if p := decodeField(raw, "buyer", &b); p != nil {
			return pay, p
		}
		pay.Buyer = &Buyer{Email: strings.TrimSpace(b.Email), FirstName: b.FirstName, LastName: b.LastName, Phone: b.PhoneNumber}
	}
	if !present(raw, "payment_data") || isNull(raw, "payment_data") {
		return pay, nil // no payment: browser hand-off
	}
	var pd struct {
		HandlerID  string `json:"handler_id"`
		Instrument *struct {
			Type       string `json:"type"`
			Credential *struct {
				Type  string `json:"type"`
				Token string `json:"token"`
			} `json:"credential"`
		} `json:"instrument"`
		PurchaseOrderNumber string `json:"purchase_order_number"`
	}
	if p := decodeField(raw, "payment_data", &pd); p != nil {
		return pay, p
	}
	if pd.PurchaseOrderNumber != "" && pd.HandlerID == "" {
		return pay, badRequest("unsupported", "purchase orders are not accepted by this store", "$.payment_data.purchase_order_number")
	}
	if pd.HandlerID != acpHandlerID {
		return pay, badRequest("invalid", fmt.Sprintf("unknown payment handler %q", pd.HandlerID), "$.payment_data.handler_id")
	}
	if pd.Instrument == nil || pd.Instrument.Credential == nil || pd.Instrument.Credential.Token == "" {
		return pay, badRequest("missing", "payment_data.instrument.credential.token is required", "$.payment_data.instrument.credential.token")
	}
	if pd.Instrument.Credential.Type != "spt" {
		return pay, badRequest("invalid", "only Shared Payment Token credentials (type spt) are accepted", "$.payment_data.instrument.credential.type")
	}
	pay.Provider = "stripe_spt"
	pay.SPTToken = pd.Instrument.Credential.Token
	return pay, nil
}

// ---- HTTP ----

func acpProblem(w http.ResponseWriter, p *Problem) {
	setRetryAfter(w, p.RetryAfter)
	typ := p.Type
	if typ == "" {
		typ = "invalid_request"
	}
	writeJSON(w, p.Status, acpError{Type: typ, Code: p.Code, Message: p.Message, Param: p.Param})
}

// acpKeyHash returns the hash of a presented Bearer key if it is allowed.
func (c *Core) acpKeyHash(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) < 8 || !strings.EqualFold(h[:7], "bearer ") {
		return "", false
	}
	tok := strings.TrimSpace(h[7:])
	if tok == "" {
		return "", false
	}
	ok := false
	for _, k := range strings.Split(os.Getenv(c.Cfg.ACP.AllowedKeysEnv), ",") {
		k = strings.TrimSpace(k)
		if k != "" && subtle.ConstantTimeCompare([]byte(k), []byte(tok)) == 1 {
			ok = true
		}
	}
	if !ok {
		return "", false
	}
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:]), true
}

// ServeACPDiscovery serves /.well-known/acp.json (RFC-DISC; digest §9).
func (c *Core) ServeACPDiscovery(w http.ResponseWriter, r *http.Request) {
	doc := map[string]any{
		"protocol":     map[string]any{"name": "acp", "version": ACPVersion, "supported_versions": []string{ACPVersion}},
		"api_base_url": c.base() + ACPBase,
		"transports":   []string{"rest"},
		"capabilities": map[string]any{"services": []string{"checkout", "orders"}},
	}
	if c.Cfg.Currency != "" {
		doc["capabilities"].(map[string]any)["supported_currencies"] = []string{strings.ToLower(c.Cfg.Currency)}
	}
	if c.MCPEnabled {
		doc["transports"] = []string{"rest", "mcp"}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	b, _ := json.Marshal(doc)
	_, _ = w.Write(b)
}

// ServeACP handles /acp/checkout_sessions[...] .
func (c *Core) ServeACP(w http.ResponseWriter, r *http.Request, rc *gateway.ReqCtx) {
	rc.Protocol = "acp"
	if id := r.Header.Get("Request-Id"); id != "" && len(id) <= 255 {
		w.Header().Set("Request-Id", id)
	}
	keyHash, ok := c.acpKeyHash(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="acp"`)
		rc.ErrorCode = "unauthorized"
		acpProblem(w, &Problem{Status: 401, Type: "invalid_request", Code: "unauthorized", Message: "a valid Bearer API key is required"})
		return
	}
	switch v := r.Header.Get("API-Version"); {
	case v == "":
		writeJSON(w, 400, acpError{Type: "invalid_request", Code: "missing_api_version", Message: "the API-Version header is required",
			SupportedVersions: []string{ACPVersion}})
		return
	case v != ACPVersion:
		writeJSON(w, 400, acpError{Type: "invalid_request", Code: "unsupported_api_version",
			Message: fmt.Sprintf("API version %s is not supported", v), SupportedVersions: []string{ACPVersion}})
		return
	}
	actor := Actor{Protocol: ProtoACP, ID: keyHash, WebhookTarget: c.Cfg.ACP.WebhookURL}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, ACPBase), "/")
	parts := strings.Split(rest, "/")
	if parts[0] != "checkout_sessions" || len(parts) > 3 || (len(parts) == 3 && parts[2] != "complete" && parts[2] != "cancel") {
		acpProblem(w, &Problem{Status: 404, Type: "invalid_request", Code: "not_found", Message: "unknown endpoint"})
		return
	}
	if r.Method == http.MethodGet && len(parts) == 2 {
		s, p := c.Get(r.Context(), actor, parts[1])
		if p != nil {
			acpProblem(w, p)
			return
		}
		writeJSON(w, 200, c.ACPSession(s))
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		acpProblem(w, &Problem{Status: 405, Type: "invalid_request", Code: "method_not_allowed", Message: "method not allowed"})
		return
	}
	body, err := readBody(r)
	if err != nil || len(body) > maxBody {
		acpProblem(w, badRequest("invalid", "request body too large or unreadable", ""))
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		acpProblem(w, &Problem{Status: 400, Type: "invalid_request", Code: "idempotency_key_required",
			Message: "the Idempotency-Key header is required on POST requests (1-255 characters)"})
		return
	}
	w.Header().Set("Idempotency-Key", key)
	endpoint := r.URL.Path
	scope := ProtoACP + ":" + actor.Hash() + ":" + endpoint
	c.idempotent(w, r, scope, key, endpoint, SemanticHash(body), acpProblem, func(w http.ResponseWriter) {
		c.acpPost(w, r.Context(), actor, parts, body)
	})
}

// idempotent runs fn under an idempotency key (SPEC §4.7, SPEC_LOCK_NOTES A7).
func (c *Core) idempotent(w http.ResponseWriter, r *http.Request, scope, key, endpoint, hash string, perr func(http.ResponseWriter, *Problem), fn func(http.ResponseWriter)) {
	replay, err := idemBegin(r.Context(), c.DB, scope, key, endpoint, hash)
	switch {
	case err == errIdemConflict:
		perr(w, &Problem{Status: 422, Type: "invalid_request", Code: "idempotency_conflict",
			Message: "this Idempotency-Key was used with a different request body"})
		return
	case err == errIdemInFlight:
		perr(w, &Problem{Status: 409, Type: "invalid_request", Code: "idempotency_in_flight",
			Message: "a request with this Idempotency-Key is still being processed", RetryAfter: 2})
		return
	case err != nil:
		perr(w, internalError("idempotency store unavailable"))
		return
	case replay != nil:
		for k, v := range replay.Headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Idempotent-Replayed", "true")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(replay.Status)
		_, _ = w.Write(replay.Body)
		return
	}
	cw := newCapture()
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				idemAbort(r.Context(), c.DB, scope, key)
				panic(rec)
			}
		}()
		fn(cw)
	}()
	hdrs := map[string]string{}
	for _, k := range []string{"Location", "Retry-After"} {
		if v := cw.hdr.Get(k); v != "" {
			hdrs[k] = v
		}
	}
	idemFinish(detached(r.Context()), c.DB, scope, key, IdemResponse{Status: cw.status, Headers: hdrs, Body: cw.buf.Bytes()})
	cw.flushTo(w)
}

func (c *Core) acpPost(w http.ResponseWriter, ctx context.Context, a Actor, parts []string, body []byte) {
	raw := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &raw); err != nil {
			acpProblem(w, badRequest("invalid", "the request body must be a JSON object", ""))
			return
		}
	}
	ctx = detached(ctx)
	var s *Session
	var p *Problem
	status := 200
	switch {
	case len(parts) == 1:
		in, pp := parseACPInput(raw)
		if pp != nil {
			acpProblem(w, pp)
			return
		}
		if in.Currency == "" {
			acpProblem(w, badRequest("missing", "currency is required", "$.currency"))
			return
		}
		s, p = c.Create(ctx, a, in)
		status = 201
	case len(parts) == 2:
		in, pp := parseACPInput(raw)
		if pp != nil {
			acpProblem(w, pp)
			return
		}
		s, p = c.Update(ctx, a, parts[1], in)
	case parts[2] == "complete":
		pay, pp := parseACPPayment(raw)
		if pp != nil {
			acpProblem(w, pp)
			return
		}
		s, p = c.Complete(ctx, a, parts[1], pay)
	default:
		s, p = c.Cancel(ctx, a, parts[1])
	}
	if p != nil {
		acpProblem(w, p)
		return
	}
	writeJSON(w, status, c.ACPSession(s))
}
