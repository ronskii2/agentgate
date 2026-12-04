package commerce

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/gateway"
)

// UCP 2026-08-25 REST binding (digest ucp.md §1-7; SPEC_LOCK_NOTES U1-U8). Base path
// /ucp/v1 (U3); operation paths are fixed by UCP.

// UCPVersion is the protocol version served.
const UCPVersion = "2026-08-25"

// UCPBase is the REST endpoint advertised in the profile.
const UCPBase = "/ucp/v1"

// UCP payment handler for Stripe SPT, namespaced under AgentGate's reverse domain (U8).
const (
	ucpHandlerName = "io.github.ronskii2.agentgate.stripe_spt"
	ucpHandlerID   = "stripe_spt"
)

const (
	capCheckout    = "dev.ucp.shopping.checkout"
	capOrder       = "dev.ucp.shopping.order"
	capFulfillment = "dev.ucp.shopping.fulfillment"
)

// ---- wire types ----

type ucpVersionEntry struct {
	Version string `json:"version"`
}

type ucpHandlerEntry struct {
	ID                   string           `json:"id"`
	Version              string           `json:"version"`
	AvailableInstruments []map[string]any `json:"available_instruments,omitempty"`
	Config               map[string]any   `json:"config,omitempty"`
}

type ucpMeta struct {
	Version      string                       `json:"version"`
	Status       string                       `json:"status,omitempty"`
	Capabilities map[string][]ucpVersionEntry `json:"capabilities,omitempty"`
	// PaymentHandlers is required (possibly empty) on checkout responses
	// (ucp.json#/$defs/response_checkout_schema) and absent elsewhere.
	PaymentHandlers *map[string][]ucpHandlerEntry `json:"payment_handlers,omitempty"`
}

type ucpTotal struct {
	Type        string `json:"type"`
	DisplayText string `json:"display_text,omitempty"`
	Amount      int64  `json:"amount"`
}

type ucpItem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Price    int64  `json:"price"`
	ImageURL string `json:"image_url,omitempty"`
}

type ucpLineItem struct {
	ID       string     `json:"id"`
	Item     ucpItem    `json:"item"`
	Quantity int64      `json:"quantity"`
	Totals   []ucpTotal `json:"totals"`
}

type ucpMessage struct {
	Type        string `json:"type"`
	Code        string `json:"code,omitempty"`
	Path        string `json:"path,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Content     string `json:"content"`
	Severity    string `json:"severity,omitempty"`
}

type ucpLink struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type ucpBuyer struct {
	FirstName   string `json:"first_name,omitempty"`
	LastName    string `json:"last_name,omitempty"`
	Email       string `json:"email,omitempty"`
	PhoneNumber string `json:"phone_number,omitempty"`
}

type ucpPostal struct {
	ID              string `json:"id,omitempty"`
	Type            string `json:"type,omitempty"`
	StreetAddress   string `json:"street_address,omitempty"`
	ExtendedAddress string `json:"extended_address,omitempty"`
	AddressLocality string `json:"address_locality,omitempty"`
	AddressRegion   string `json:"address_region,omitempty"`
	AddressCountry  string `json:"address_country,omitempty"`
	PostalCode      string `json:"postal_code,omitempty"`
	FirstName       string `json:"first_name,omitempty"`
	LastName        string `json:"last_name,omitempty"`
	PhoneNumber     string `json:"phone_number,omitempty"`
}

type ucpOption struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Carrier     string     `json:"carrier,omitempty"`
	Totals      []ucpTotal `json:"totals"`
}

type ucpGroup struct {
	ID               string      `json:"id"`
	LineItemIDs      []string    `json:"line_item_ids"`
	Options          []ucpOption `json:"options,omitempty"`
	SelectedOptionID *string     `json:"selected_option_id"`
}

type ucpMethod struct {
	ID                    string      `json:"id"`
	Type                  string      `json:"type"`
	LineItemIDs           []string    `json:"line_item_ids"`
	Destinations          []ucpPostal `json:"destinations,omitempty"`
	SelectedDestinationID *string     `json:"selected_destination_id"`
	Groups                []ucpGroup  `json:"groups,omitempty"`
}

type ucpFulfillment struct {
	Methods []ucpMethod `json:"methods"`
}

type ucpOrderConfirmation struct {
	ID           string `json:"id"`
	Label        string `json:"label,omitempty"`
	PermalinkURL string `json:"permalink_url"`
}

type ucpCheckout struct {
	UCP         ucpMeta               `json:"ucp"`
	ID          string                `json:"id"`
	LineItems   []ucpLineItem         `json:"line_items"`
	Buyer       *ucpBuyer             `json:"buyer,omitempty"`
	Status      string                `json:"status"`
	Currency    string                `json:"currency"`
	Totals      []ucpTotal            `json:"totals"`
	Messages    []ucpMessage          `json:"messages,omitempty"`
	Links       []ucpLink             `json:"links"`
	ExpiresAt   string                `json:"expires_at,omitempty"`
	ContinueURL string                `json:"continue_url,omitempty"`
	Fulfillment *ucpFulfillment       `json:"fulfillment,omitempty"`
	Order       *ucpOrderConfirmation `json:"order,omitempty"`
}

type ucpErrorResponse struct {
	UCP         ucpMeta      `json:"ucp"`
	Messages    []ucpMessage `json:"messages"`
	ContinueURL string       `json:"continue_url,omitempty"`
}

// ---- mapping ----

func ucpStatus(s *Session) string {
	switch s.State {
	case StateReady:
		return "ready_for_complete"
	case StateEscalated:
		return "requires_escalation"
	case StateProcessing:
		return "complete_in_progress"
	case StateCompleted:
		return "completed"
	case StateCanceled:
		return "canceled"
	default:
		return "incomplete"
	}
}

func ucpCode(m Message) string {
	switch m.Code {
	case "region_restricted":
		return "address_undeliverable"
	case "payment_declined":
		return "payment_failed"
	case "not_found":
		return "item_unavailable"
	case "requires_buyer_input":
		return "checkout_handoff"
	}
	return m.Code
}

func ucpMessages(s *Session) []ucpMessage {
	var out []ucpMessage
	for _, m := range s.Messages {
		um := ucpMessage{Type: m.Type, Code: ucpCode(m), Path: m.Param, ContentType: "plain", Content: m.Content}
		switch m.Type {
		case MsgError:
			um.Severity = m.Severity
			if um.Severity == "" {
				um.Severity = SevRecoverable
			}
			if um.Code == "" {
				um.Code = "invalid"
			}
		case MsgWarning:
			if um.Code == "" {
				um.Type = MsgInfo
			}
		default:
			um.Type = MsgInfo
		}
		out = append(out, um)
	}
	return out
}

func ucpTotals(t Totals) []ucpTotal {
	out := []ucpTotal{{Type: "subtotal", DisplayText: "Subtotal", Amount: t.Subtotal}}
	if t.Discount > 0 {
		out = append(out, ucpTotal{Type: "discount", DisplayText: "Discount", Amount: -t.Discount})
	}
	if t.Fulfillment > 0 || t.Exact {
		out = append(out, ucpTotal{Type: "fulfillment", DisplayText: "Shipping", Amount: t.Fulfillment})
	}
	out = append(out, ucpTotal{Type: "tax", DisplayText: "Tax", Amount: t.Tax})
	text := "Total"
	if !t.Exact {
		text = "Estimated total (shipping and taxes on the merchant's checkout page)"
	}
	return append(out, ucpTotal{Type: "total", DisplayText: text, Amount: t.Total})
}

func (c *Core) ucpLinks() []ucpLink {
	m := c.Cfg.Merchant
	out := []ucpLink{}
	if m.TermsURL != "" {
		out = append(out, ucpLink{Type: "terms_of_service", URL: m.TermsURL})
	}
	if m.PrivacyURL != "" {
		out = append(out, ucpLink{Type: "privacy_policy", URL: m.PrivacyURL})
	}
	if m.ReturnPolicyURL != "" {
		out = append(out, ucpLink{Type: "refund_policy", URL: m.ReturnPolicyURL})
	}
	return out
}

func (c *Core) ucpHandlers() map[string][]ucpHandlerEntry {
	out := map[string][]ucpHandlerEntry{}
	if c.Stripe != nil && !c.Backend.Stateless() {
		cfg := map[string]any{"psp": "stripe", "credential_type": "spt"}
		if c.Cfg.Stripe.AccountID != "" {
			cfg["merchant_id"] = c.Cfg.Stripe.AccountID
		}
		out[ucpHandlerName] = []ucpHandlerEntry{{ID: ucpHandlerID, Version: UCPVersion,
			AvailableInstruments: []map[string]any{{"type": "card"}}, Config: cfg}}
	}
	return out
}

// ourCaps are the capabilities the business supports.
func (c *Core) ourCaps() []string { return []string{capCheckout, capFulfillment, capOrder} }

// negotiated returns the active capabilities for an operation group.
func negotiatedCaps(s *Session, group string) map[string][]ucpVersionEntry {
	out := map[string][]ucpVersionEntry{}
	caps := s.Meta.UCPCaps
	if len(caps) == 0 {
		caps = []string{capCheckout, capFulfillment, capOrder}
	}
	for _, name := range caps {
		switch {
		case group == capOrder && name == capOrder:
			out[name] = []ucpVersionEntry{{Version: UCPVersion}}
		case group == capCheckout && (name == capCheckout || name == capFulfillment):
			out[name] = []ucpVersionEntry{{Version: UCPVersion}}
		}
	}
	return out
}

func hasCap(s *Session, name string) bool {
	if len(s.Meta.UCPCaps) == 0 {
		return true
	}
	for _, c := range s.Meta.UCPCaps {
		if c == name {
			return true
		}
	}
	return false
}

// UCPCheckout renders a session as a UCP checkout.
func (c *Core) UCPCheckout(s *Session) *ucpCheckout {
	out := &ucpCheckout{UCP: ucpMeta{Version: UCPVersion, Capabilities: negotiatedCaps(s, capCheckout), PaymentHandlers: ptr(c.ucpHandlers())},
		ID: s.ID, LineItems: []ucpLineItem{}, Status: ucpStatus(s), Currency: strings.ToUpper(s.Currency),
		Totals: ucpTotals(s.Totals), Messages: ucpMessages(s), Links: c.ucpLinks()}
	for _, l := range s.Lines {
		out.LineItems = append(out.LineItems, ucpLineItem{ID: l.ID, Item: ucpItem{ID: l.OfferID, Title: l.Title, Price: l.UnitMinor, ImageURL: l.ImageURL},
			Quantity: l.Quantity, Totals: []ucpTotal{{Type: "subtotal", Amount: l.TotalMinor}, {Type: "tax", Amount: l.TaxMinor}, {Type: "total", Amount: l.TotalMinor + l.TaxMinor}}})
	}
	if s.Buyer != nil {
		out.Buyer = &ucpBuyer{FirstName: s.Buyer.FirstName, LastName: s.Buyer.LastName, Email: s.Buyer.Email, PhoneNumber: s.Buyer.Phone}
	}
	switch s.State {
	case StateIncomplete, StateReady, StateEscalated:
		out.ExpiresAt = rfc3339(s.ExpiresAt)
		out.ContinueURL = s.ContinueURL
	}
	if s.NeedsShipping() && hasCap(s, capFulfillment) {
		var ids []string
		for _, l := range s.Lines {
			if l.Kind != KindDigital {
				ids = append(ids, l.ID)
			}
		}
		m := ucpMethod{ID: "shipping_1", Type: "shipping", LineItemIDs: ids}
		if a := s.Shipping; a != nil {
			dest := "dest_1"
			m.Destinations = []ucpPostal{{ID: dest, Type: "shipping_address", StreetAddress: a.Line1, ExtendedAddress: a.Line2,
				AddressLocality: a.City, AddressRegion: a.State, AddressCountry: a.Country, PostalCode: a.PostalCode,
				FirstName: a.FirstName, LastName: a.LastName, PhoneNumber: a.Phone}}
			m.SelectedDestinationID = &dest
		}
		g := ucpGroup{ID: "group_1", LineItemIDs: ids}
		for _, o := range s.Options {
			if o.Type != "shipping" {
				continue
			}
			g.Options = append(g.Options, ucpOption{ID: o.ID, Title: o.Title, Description: o.Description, Carrier: o.Carrier,
				Totals: []ucpTotal{{Type: "fulfillment", Amount: o.AmountMinor}, {Type: "tax", Amount: o.TaxMinor}, {Type: "total", Amount: o.AmountMinor + o.TaxMinor}}})
		}
		if sel := s.SelectedOption(); sel != nil && sel.Type == "shipping" {
			id := sel.ID
			g.SelectedOptionID = &id
		}
		m.Groups = []ucpGroup{g}
		out.Fulfillment = &ucpFulfillment{Methods: []ucpMethod{m}}
	}
	if s.State == StateCompleted && s.Order != nil {
		out.Order = &ucpOrderConfirmation{ID: s.Order.OrderID, Label: s.Meta.OrderNumber, PermalinkURL: c.permalink(s.Order)}
	}
	return out
}

type ucpOrderLine struct {
	ID       string     `json:"id"`
	Item     ucpItem    `json:"item"`
	Quantity ucpOrdQty  `json:"quantity"`
	Totals   []ucpTotal `json:"totals"`
	Status   string     `json:"status"`
}

type ucpOrdQty struct {
	Original  int64 `json:"original"`
	Total     int64 `json:"total"`
	Fulfilled int64 `json:"fulfilled"`
}

type ucpLineRef struct {
	ID       string `json:"id"`
	Quantity int64  `json:"quantity"`
}

type ucpExpectation struct {
	ID          string       `json:"id"`
	LineItems   []ucpLineRef `json:"line_items"`
	MethodType  string       `json:"method_type"`
	Destination ucpPostal    `json:"destination"`
}

type ucpEvent struct {
	ID             string       `json:"id"`
	OccurredAt     string       `json:"occurred_at"`
	Type           string       `json:"type"`
	LineItems      []ucpLineRef `json:"line_items"`
	TrackingNumber string       `json:"tracking_number,omitempty"`
	TrackingURL    string       `json:"tracking_url,omitempty"`
	Carrier        string       `json:"carrier,omitempty"`
	Description    string       `json:"description,omitempty"`
}

type ucpAdjustment struct {
	ID         string     `json:"id"`
	Type       string     `json:"type"`
	OccurredAt string     `json:"occurred_at"`
	Status     string     `json:"status"`
	Totals     []ucpTotal `json:"totals,omitempty"`
}

type ucpOrder struct {
	UCP          ucpMeta         `json:"ucp"`
	ID           string          `json:"id"`
	Label        string          `json:"label,omitempty"`
	CheckoutID   string          `json:"checkout_id"`
	PermalinkURL string          `json:"permalink_url"`
	LineItems    []ucpOrderLine  `json:"line_items"`
	Fulfillment  ucpFulfillOrder `json:"fulfillment"`
	Adjustments  []ucpAdjustment `json:"adjustments,omitempty"`
	Currency     string          `json:"currency"`
	Totals       []ucpTotal      `json:"totals"`
}

type ucpFulfillOrder struct {
	Expectations []ucpExpectation `json:"expectations"`
	Events       []ucpEvent       `json:"events"`
}

// UCPOrder renders the full order entity (order.json): GET /orders/{id} and webhooks.
func (c *Core) UCPOrder(s *Session, o *Order) *ucpOrder {
	out := &ucpOrder{UCP: ucpMeta{Version: UCPVersion, Capabilities: map[string][]ucpVersionEntry{capOrder: {{Version: UCPVersion}}}},
		ID: o.OrderID, CheckoutID: o.SessionID, PermalinkURL: c.permalink(o), LineItems: []ucpOrderLine{},
		Fulfillment: ucpFulfillOrder{Expectations: []ucpExpectation{}, Events: []ucpEvent{}}, Totals: ucpTotals(o.Totals)}
	var refs, physical []ucpLineRef
	if s != nil {
		out.Label = s.Meta.OrderNumber
		out.Currency = strings.ToUpper(s.Currency)
		for _, l := range s.Lines {
			total := l.Quantity
			if o.Status == OrderCanceled || o.Status == OrderRefunded {
				total = 0
			}
			fulfilled := int64(0)
			if o.Status == OrderDelivered || o.Status == OrderShipped || (l.Kind == KindDigital && total > 0) {
				fulfilled = total
			}
			st := "processing"
			switch {
			case total == 0:
				st = "removed"
			case fulfilled == total:
				st = "fulfilled"
			}
			out.LineItems = append(out.LineItems, ucpOrderLine{ID: l.ID, Item: ucpItem{ID: l.OfferID, Title: l.Title, Price: l.UnitMinor, ImageURL: l.ImageURL},
				Quantity: ucpOrdQty{Original: l.Quantity, Total: total, Fulfilled: fulfilled},
				Totals:   []ucpTotal{{Type: "subtotal", Amount: l.TotalMinor}, {Type: "total", Amount: l.TotalMinor + l.TaxMinor}}, Status: st})
			refs = append(refs, ucpLineRef{ID: l.ID, Quantity: l.Quantity})
			if l.Kind != KindDigital {
				physical = append(physical, ucpLineRef{ID: l.ID, Quantity: l.Quantity})
			} else {
				out.Fulfillment.Expectations = append(out.Fulfillment.Expectations, ucpExpectation{ID: "exp_" + l.ID,
					LineItems: []ucpLineRef{{ID: l.ID, Quantity: l.Quantity}}, MethodType: "digital", Destination: ucpPostal{}})
			}
		}
		if len(physical) > 0 {
			e := ucpExpectation{ID: "exp_shipping", LineItems: physical, MethodType: "shipping"}
			if a := s.Shipping; a != nil {
				e.Destination = ucpPostal{StreetAddress: a.Line1, ExtendedAddress: a.Line2, AddressLocality: a.City, AddressRegion: a.State,
					AddressCountry: a.Country, PostalCode: a.PostalCode, FirstName: a.FirstName, LastName: a.LastName}
			}
			out.Fulfillment.Expectations = append(out.Fulfillment.Expectations, e)
		}
	}
	out.Fulfillment.Events = append(out.Fulfillment.Events, ucpEvent{ID: "evt_" + o.OrderID + "_processing", OccurredAt: rfc3339(o.CreatedAt),
		Type: "processing", LineItems: nonEmptyRefs(refs)})
	if s != nil && o.Status != OrderCanceled && o.Status != OrderRefunded {
		for _, l := range s.Lines {
			if l.Kind != KindDigital {
				continue
			}
			if u := c.deliveryURL(o, l.OfferID); u != "" {
				out.Fulfillment.Events = append(out.Fulfillment.Events, ucpEvent{
					ID: "evt_" + o.OrderID + "_digital_" + l.ID, OccurredAt: rfc3339(o.CreatedAt),
					Type: "delivered", LineItems: []ucpLineRef{{ID: l.ID, Quantity: l.Quantity}},
					TrackingURL: u, Description: "Digital delivery",
				})
			}
		}
	}
	var refunded int64
	for i, t := range o.Tracking {
		if t.Kind == "refund" {
			refunded += t.AmountMinor
			out.Adjustments = append(out.Adjustments, ucpAdjustment{ID: fmt.Sprintf("adj_%s_%d", o.OrderID, i), Type: "refund",
				OccurredAt: rfc3339(t.OccurredAt), Status: "completed", Totals: []ucpTotal{{Type: "total", Amount: -t.AmountMinor}}})
			continue
		}
		typ := "shipped"
		if t.Status == OrderDelivered {
			typ = "delivered"
		}
		lines := physical
		if len(lines) == 0 {
			lines = refs
		}
		out.Fulfillment.Events = append(out.Fulfillment.Events, ucpEvent{ID: fmt.Sprintf("evt_%s_%d", o.OrderID, i), OccurredAt: rfc3339(t.OccurredAt),
			Type: typ, LineItems: nonEmptyRefs(lines), TrackingNumber: t.Number, TrackingURL: t.URL, Carrier: t.Carrier})
	}
	if o.Status == OrderCanceled {
		out.Fulfillment.Events = append(out.Fulfillment.Events, ucpEvent{ID: "evt_" + o.OrderID + "_canceled", OccurredAt: rfc3339(o.UpdatedAt),
			Type: "canceled", LineItems: nonEmptyRefs(refs)})
	}
	return out
}

func nonEmptyRefs(r []ucpLineRef) []ucpLineRef {
	if r == nil {
		return []ucpLineRef{}
	}
	return r
}

// ---- request parsing ----

func parseUCPInput(raw map[string]json.RawMessage, update bool) (SessionInput, *Problem) {
	var in SessionInput
	if present(raw, "line_items") && !isNull(raw, "line_items") {
		var items []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
			Quantity int64 `json:"quantity"`
		}
		if err := json.Unmarshal(raw["line_items"], &items); err != nil {
			return in, badRequest("invalid", "line_items is malformed", "$.line_items")
		}
		for i, it := range items {
			if it.Item.ID == "" {
				return in, badRequest("missing", "item.id is required", fmt.Sprintf("$.line_items[%d].item.id", i))
			}
			if it.Quantity < 1 {
				return in, badRequest("invalid", "quantity must be at least 1", fmt.Sprintf("$.line_items[%d].quantity", i))
			}
			in.Lines = append(in.Lines, LineInput{OfferID: it.Item.ID, Quantity: it.Quantity})
		}
		in.LinesSet = true
	} else if update {
		return in, badRequest("missing", "line_items is required (update is a full replacement)", "$.line_items")
	}
	if present(raw, "buyer") && !isNull(raw, "buyer") {
		var b ucpBuyer
		if p := decodeField(raw, "buyer", &b); p != nil {
			return in, p
		}
		in.Buyer = &Buyer{Email: strings.TrimSpace(b.Email), FirstName: b.FirstName, LastName: b.LastName, Phone: b.PhoneNumber}
	} else if update {
		in.ClearBuyer = true // full replacement (checkout/index.md:1078-1084)
	}
	if present(raw, "fulfillment") && !isNull(raw, "fulfillment") {
		var f struct {
			Methods []struct {
				Type                  string      `json:"type"`
				Destinations          []ucpPostal `json:"destinations"`
				SelectedDestinationID *string     `json:"selected_destination_id"`
				Groups                []struct {
					SelectedOptionID *string `json:"selected_option_id"`
				} `json:"groups"`
			} `json:"methods"`
		}
		if p := decodeField(raw, "fulfillment", &f); p != nil {
			return in, p
		}
		for _, m := range f.Methods {
			if m.Type != "" && m.Type != "shipping" {
				continue
			}
			var dest *ucpPostal
			for i := range m.Destinations {
				d := &m.Destinations[i]
				if dest == nil || (m.SelectedDestinationID != nil && d.ID == *m.SelectedDestinationID) {
					dest = d
				}
			}
			if dest != nil {
				name := strings.TrimSpace(dest.FirstName + " " + dest.LastName)
				in.Shipping = &Address{Name: name, FirstName: dest.FirstName, LastName: dest.LastName, Line1: dest.StreetAddress,
					Line2: dest.ExtendedAddress, City: dest.AddressLocality, State: dest.AddressRegion, Country: dest.AddressCountry,
					PostalCode: dest.PostalCode, Phone: dest.PhoneNumber}
			} else if update {
				in.ClearShipping = true
			}
			in.SelectedSet = true
			in.Selected = []string{}
			for _, g := range m.Groups {
				if g.SelectedOptionID != nil && *g.SelectedOptionID != "" {
					in.Selected = append(in.Selected, *g.SelectedOptionID)
				}
			}
		}
	} else if update {
		in.ClearShipping = true
		in.SelectedSet, in.Selected = true, []string{}
	}
	return in, nil
}

func parseUCPPayment(raw map[string]json.RawMessage) (PaymentInput, *Problem) {
	var pay PaymentInput
	if !present(raw, "payment") || isNull(raw, "payment") {
		return pay, nil
	}
	var p struct {
		Instruments []struct {
			ID         string `json:"id"`
			HandlerID  string `json:"handler_id"`
			Type       string `json:"type"`
			Credential *struct {
				Type  string `json:"type"`
				Token string `json:"token"`
			} `json:"credential"`
		} `json:"instruments"`
	}
	if pp := decodeField(raw, "payment", &p); pp != nil {
		return pay, pp
	}
	if len(p.Instruments) == 0 {
		return pay, nil
	}
	if len(p.Instruments) > 1 {
		return pay, badRequest("payment_failed", "exactly one payment instrument is accepted", "$.payment.instruments")
	}
	in := p.Instruments[0]
	if in.HandlerID != ucpHandlerID {
		return pay, badRequest("payment_failed", fmt.Sprintf("unknown payment handler %q", in.HandlerID), "$.payment.instruments[0].handler_id")
	}
	if in.Credential == nil || in.Credential.Token == "" {
		return pay, badRequest("payment_failed", "the instrument credential token is required", "$.payment.instruments[0].credential.token")
	}
	pay.Provider = "stripe_spt"
	pay.SPTToken = in.Credential.Token
	return pay, nil
}

// ---- HTTP ----

func ucpProtocolError(w http.ResponseWriter, status int, code, content string, retry int) {
	setRetryAfter(w, retry)
	writeJSON(w, status, map[string]string{"code": code, "content": content})
}

func (c *Core) ucpErrorResponse(w http.ResponseWriter, code, content, path string) {
	writeJSON(w, http.StatusOK, ucpErrorResponse{UCP: ucpMeta{Version: UCPVersion, Status: "error"},
		Messages:    []ucpMessage{{Type: MsgError, Code: code, Path: path, ContentType: "plain", Content: content, Severity: SevUnrecoverable}},
		ContinueURL: c.base() + "/"})
}

// ucpProblem maps core problems onto UCP (checkout/rest.md:1323-1408).
func (c *Core) ucpProblem(w http.ResponseWriter, p *Problem) {
	switch p.Code {
	case "not_found":
		c.ucpErrorResponse(w, "not_found", p.Message, "")
		return
	case "invalid_item_id":
		c.ucpErrorResponse(w, "item_unavailable", p.Message, p.Param)
		return
	case "idempotency_conflict":
		ucpProtocolError(w, http.StatusConflict, p.Code, p.Message, 0)
		return
	case "not_cancelable":
		ucpProtocolError(w, http.StatusConflict, p.Code, p.Message, 0)
		return
	}
	ucpProtocolError(w, p.Status, p.Code, p.Message, p.RetryAfter)
}

// ServeUCPProfile serves /.well-known/ucp (and /.well-known/jwks.json, U1).
func (c *Core) ServeUCPProfile(w http.ResponseWriter, r *http.Request, jwks bool) {
	keys := []map[string]string{}
	if c.Signer != nil {
		keys = append(keys, c.Signer.PublicJWK())
	}
	var doc any
	if jwks {
		doc = map[string]any{"keys": keys}
	} else {
		spec := "https://ucp.dev/" + UCPVersion + "/specification/"
		schema := "https://ucp.dev/" + UCPVersion + "/schemas/shopping/"
		handlers := map[string][]ucpHandlerEntry{}
		for k, v := range c.ucpHandlers() {
			handlers[k] = v
		}
		doc = map[string]any{
			"ucp": map[string]any{
				"version": UCPVersion,
				"services": map[string]any{"dev.ucp.shopping": []map[string]any{{"version": UCPVersion, "spec": spec + "overview/",
					"transport": "rest", "endpoint": c.base() + UCPBase, "schema": "https://ucp.dev/" + UCPVersion + "/services/shopping/rest.openapi.json"}}},
				"capabilities": map[string]any{
					capCheckout:    []map[string]any{{"version": UCPVersion, "spec": spec + "shopping/checkout", "schema": schema + "checkout.json"}},
					capFulfillment: []map[string]any{{"version": UCPVersion, "spec": spec + "shopping/fulfillment", "schema": schema + "fulfillment.json", "extends": capCheckout}},
					capOrder:       []map[string]any{{"version": UCPVersion, "spec": spec + "shopping/order", "schema": schema + "order.json"}},
				},
				"payment_handlers": handlers,
			},
			"keys": keys,
		}
	}
	b, _ := json.Marshal(doc)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("ETag", `"`+RawHash(b)[4:20]+`"`)
	_, _ = w.Write(b)
}

// ServeUCP handles /ucp/v1/... .
func (c *Core) ServeUCP(w http.ResponseWriter, r *http.Request, rc *gateway.ReqCtx) {
	rc.Protocol = "ucp"
	body, err := readBody(r)
	if err != nil || len(body) > maxBody {
		ucpProtocolError(w, 400, "invalid", "request body too large or unreadable", 0)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, UCPBase), "/")
	parts := strings.Split(rest, "/")
	isOrder := parts[0] == "orders" && len(parts) == 2
	if !isOrder && (parts[0] != "checkout-sessions" || len(parts) > 3 || (len(parts) == 3 && parts[2] != "complete" && parts[2] != "cancel")) {
		ucpProtocolError(w, 404, "not_found", "unknown endpoint", 0)
		return
	}
	actor, fail := c.ucpActor(r, rc, body)
	if fail != nil {
		rc.ErrorCode = fail.Code
		ucpProtocolError(w, fail.Status, fail.Code, fail.Msg, 0)
		return
	}
	if isOrder {
		if r.Method != http.MethodGet {
			ucpProtocolError(w, 405, "method_not_allowed", "method not allowed", 0)
			return
		}
		c.serveUCPOrder(w, r.Context(), actor, parts[1])
		return
	}
	if r.Method == http.MethodGet && len(parts) == 2 {
		s, p := c.Get(r.Context(), actor, parts[1])
		if p != nil {
			c.ucpProblem(w, p)
			return
		}
		writeJSON(w, 200, c.UCPCheckout(s))
		return
	}
	want := http.MethodPost
	if len(parts) == 2 {
		want = http.MethodPut
	}
	if r.Method != want {
		w.Header().Set("Allow", want)
		ucpProtocolError(w, 405, "method_not_allowed", "method not allowed", 0)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 255 {
		ucpProtocolError(w, 400, "idempotency_key_required", "the Idempotency-Key header is required", 0)
		return
	}
	scope := ProtoUCP + ":" + actor.Hash() + ":" + r.URL.Path
	c.idempotent(w, r, scope, key, r.URL.Path, RawHash(body), c.ucpProblem, func(w http.ResponseWriter) {
		c.ucpMutate(w, r.Context(), actor, parts, body)
	})
}

// ucpActor authenticates the platform (U2). json_ld sites only hand off, so
// unsigned callers are accepted there and identified by their profile URL.
func (c *Core) ucpActor(r *http.Request, rc *gateway.ReqCtx, body []byte) (Actor, *ucpFailure) {
	scheme := "http"
	if strings.HasPrefix(rc.BaseURL, "https://") {
		scheme = "https"
	}
	a := Actor{Protocol: ProtoUCP, WebhookTarget: c.Cfg.UCP.WebhookURL, UCPVersion: UCPVersion}
	if c.Backend.Stateless() {
		agent, ok := ParseUCPAgent(r.Header.Get("UCP-Agent"))
		if !ok {
			return a, &ucpFailure{400, "invalid_profile_url", "the UCP-Agent header must carry profile=\"https://...\""}
		}
		// Never trust an unsigned UCP-Agent header for open-session quotas (a spoofed
		// header could otherwise exhaust another platform's session limit).
		a.ID = "net:" + access.Subnet(gateway.ClientIP(r)).String()
		a.UCPAgent = agent
		return a, nil
	}
	if c.UCPAuth == nil {
		return a, &ucpFailure{403, "profile_not_trusted", "no trusted UCP platforms are configured"}
	}
	v, fail := c.UCPAuth.Verify(r.Context(), r, scheme, body)
	if fail != nil {
		return a, fail
	}
	a.ID, a.UCPAgent = v.identity, v.identity
	rc.Identity.AgentID = v.identity
	if p := v.profile; p != nil {
		if p.UCP.Version != "" && p.UCP.Version != UCPVersion {
			return a, &ucpFailure{422, "version_unsupported", fmt.Sprintf("UCP version %s is not supported; this business speaks %s", p.UCP.Version, UCPVersion)}
		}
		for _, name := range c.ourCaps() {
			for _, v := range p.capabilityVersions(name) {
				if v == UCPVersion {
					a.UCPCaps = append(a.UCPCaps, name)
					break
				}
			}
		}
		if u := p.webhookURL(); u != "" {
			a.WebhookTarget = u
		}
	}
	return a, nil
}

func (c *Core) ucpMutate(w http.ResponseWriter, ctx context.Context, a Actor, parts []string, body []byte) {
	raw := map[string]json.RawMessage{}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &raw); err != nil {
			ucpProtocolError(w, 400, "invalid", "the request body must be a JSON object", 0)
			return
		}
	}
	ctx = detached(ctx)
	if len(parts) == 1 && len(a.UCPCaps) == 0 && a.UCPAgent != "" && !strings.HasPrefix(a.UCPAgent, "key:") && !c.Backend.Stateless() {
		// Profile fetched but no shared checkout capability (overview/index.md:1089).
		if _, err := c.UCPAuth.profile(ctx, a.UCPAgent, false); err == nil {
			writeJSON(w, 200, ucpErrorResponse{UCP: ucpMeta{Version: UCPVersion, Status: "error"}, Messages: []ucpMessage{{Type: MsgError,
				Code: "capabilities_incompatible", Content: "no mutually supported checkout capability version", Severity: SevUnrecoverable}}})
			return
		}
	}
	var s *Session
	var p *Problem
	status := 200
	switch {
	case len(parts) == 1:
		in, pp := parseUCPInput(raw, false)
		if pp != nil {
			c.ucpProblem(w, pp)
			return
		}
		s, p = c.Create(ctx, a, in)
		status = 201
	case len(parts) == 2:
		in, pp := parseUCPInput(raw, true)
		if pp != nil {
			c.ucpProblem(w, pp)
			return
		}
		s, p = c.Update(ctx, a, parts[1], in)
		if p != nil && p.Code == "conflict" {
			// complete_in_progress: unchanged checkout + recoverable error (rest.md:233-238).
			if cur, gp := c.Get(ctx, a, parts[1]); gp == nil {
				cur.Messages = append(cur.Messages, Message{Type: MsgError, Code: "conflict", Severity: SevRecoverable,
					Content: "The checkout is being completed and cannot be updated."})
				s, p = cur, nil
			}
		}
	case parts[2] == "complete":
		pay, pp := parseUCPPayment(raw)
		if pp != nil {
			c.ucpProblem(w, pp)
			return
		}
		s, p = c.Complete(ctx, a, parts[1], pay)
	default:
		s, p = c.Cancel(ctx, a, parts[1])
	}
	if p != nil {
		c.ucpProblem(w, p)
		return
	}
	writeJSON(w, status, c.UCPCheckout(s))
}

func (c *Core) serveUCPOrder(w http.ResponseWriter, ctx context.Context, a Actor, id string) {
	o, s := c.OrderByID(ctx, id)
	if o == nil || s == nil || s.ActorHash != a.Hash() {
		c.ucpErrorResponse(w, "not_found", "order not found", "")
		return
	}
	writeJSON(w, 200, c.UCPOrder(s, o))
}

func ptr[T any](v T) *T { return &v }
