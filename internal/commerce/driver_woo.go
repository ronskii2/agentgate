package commerce

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ronskii2/agentgate/internal/store"
	"github.com/ronskii2/agentgate/internal/upstream"
)

// WooCommerce driver (SPEC §5.5, §6; digest stripe-woocommerce.md §3-4).
//
//   - catalog: REST v3 products and variations → offers "wc_{product}_{variation}"
//     (variation 0 for simple products, SPEC §4.2);
//   - quotes: Store API cart with a Cart-Token (no nonce, no /checkout route);
//   - orders: REST v3, pending + set_paid:false, then processing after the charge.
//
// Authentication: HTTP Basic over https, OAuth 1.0a one-legged (HMAC-SHA256) over
// plain http (wc3/_authentication.md:160-169, :295-369).
type wooBackend struct {
	db          *store.DB
	base        string // without trailing slash
	host        string // Host header for internal FastCGI loopback
	bypassToken string // sidecar bypass token
	keyEnv      string
	secretEnv   string
	currency    string // configured store currency (optional)
	client      *http.Client
	now         func() time.Time
}

const (
	wooREST  = "/wp-json/wc/v3"
	wooStore = "/wp-json/wc/store/v1"
	// MetaSessionID links a WooCommerce order to its checkout session.
	MetaSessionID = "_agentgate_session_id"
)

func (w *wooBackend) Name() string         { return "woocommerce" }
func (w *wooBackend) Stateless() bool      { return false }
func (w *wooBackend) LocalStock() bool     { return false }
func (w *wooBackend) Orders() OrderBackend { return w }

type wooError struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *wooError) Error() string {
	return fmt.Sprintf("woocommerce %d %s: %s", e.Status, e.Code, e.Message)
}

// rest calls REST v3 with consumer key authentication.
func (w *wooBackend) rest(ctx context.Context, method, path string, query url.Values, in, out any) error {
	u, err := url.Parse(w.base + wooREST + path)
	if err != nil {
		return err
	}
	if query == nil {
		query = url.Values{}
	}
	key, secret := os.Getenv(w.keyEnv), os.Getenv(w.secretEnv)
	if u.Scheme == "http" {
		signURL := *u
		if w.host != "" {
			signURL.Host = w.host
		}
		oauthSign(method, &signURL, query, key, secret, w.now())
	}
	u.RawQuery = query.Encode()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	if w.host != "" {
		req.Host = w.host
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if u.Scheme == "https" {
		req.SetBasicAuth(key, secret)
	}
	upstream.Tag(req.Header, 1, w.bypassToken)
	return w.do(req, out, nil)
}

func (w *wooBackend) do(req *http.Request, out any, hdr *http.Header) error {
	resp, err := w.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if hdr != nil {
		*hdr = resp.Header
	}
	if resp.StatusCode/100 != 2 {
		e := &wooError{Status: resp.StatusCode}
		_ = json.Unmarshal(b, e)
		return e
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// WooAuthorize authenticates a WooCommerce REST v3 request the way the driver
// does: HTTP Basic over https, OAuth 1.0a over http. The live conformance tests
// use it to inspect orders and issue refunds.
func WooAuthorize(req *http.Request, key, secret string) {
	if req.URL.Scheme == "https" {
		req.SetBasicAuth(key, secret)
		return
	}
	q := req.URL.Query()
	oauthSign(req.Method, req.URL, q, key, secret, time.Now())
	req.URL.RawQuery = q.Encode()
}

// oauthSign adds OAuth 1.0a one-legged parameters (wc3/_authentication.md:295-369):
// HMAC-SHA256, key = secret + "&", base = METHOD&enc(URL)&enc(sorted params),
// oauth_version omitted, body not signed.
func oauthSign(method string, u *url.URL, q url.Values, key, secret string, now time.Time) {
	var nb [16]byte
	_, _ = rand.Read(nb[:])
	q.Set("oauth_consumer_key", key)
	q.Set("oauth_timestamp", strconv.FormatInt(now.Unix(), 10))
	q.Set("oauth_nonce", hex.EncodeToString(nb[:]))
	q.Set("oauth_signature_method", "HMAC-SHA256")
	var pairs []string
	for k, vs := range q {
		for _, v := range vs {
			pairs = append(pairs, oauthEscape(k)+"="+oauthEscape(v))
		}
	}
	sort.Strings(pairs)
	baseURL := u.Scheme + "://" + u.Host + u.Path
	base := strings.ToUpper(method) + "&" + oauthEscape(baseURL) + "&" + oauthEscape(strings.Join(pairs, "&"))
	m := hmac.New(sha256.New, []byte(secret+"&"))
	m.Write([]byte(base))
	q.Set("oauth_signature", base64.StdEncoding.EncodeToString(m.Sum(nil)))
}

// oauthEscape is RFC 3986 percent-encoding.
func oauthEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ---- catalog ----

type wooTerm struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type wooImage struct {
	Src string `json:"src"`
}

type wooAttr struct {
	Name   string `json:"name"`
	Option string `json:"option"`
}

type wooProduct struct {
	ID               int64      `json:"id"`
	Name             string     `json:"name"`
	Permalink        string     `json:"permalink"`
	Type             string     `json:"type"`
	Status           string     `json:"status"`
	Description      string     `json:"description"`
	ShortDescription string     `json:"short_description"`
	SKU              string     `json:"sku"`
	GlobalUniqueID   string     `json:"global_unique_id"`
	Price            string     `json:"price"`
	Purchasable      bool       `json:"purchasable"`
	Virtual          bool       `json:"virtual"`
	Downloadable     bool       `json:"downloadable"`
	StockQuantity    *int64     `json:"stock_quantity"`
	StockStatus      string     `json:"stock_status"`
	Categories       []wooTerm  `json:"categories"`
	Brands           []wooTerm  `json:"brands"`
	Images           []wooImage `json:"images"`
	Image            *wooImage  `json:"image"` // variations
	Attributes       []wooAttr  `json:"attributes"`
	Variations       []int64    `json:"variations"`
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

func stripHTML(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(s, " "))), " ")
}

func wooAvailability(s string) string {
	switch s {
	case "outofstock":
		return "out_of_stock"
	case "onbackorder":
		return "backorder"
	default:
		return "in_stock"
	}
}

func (w *wooBackend) storeCurrency(ctx context.Context) (string, int, error) {
	if w.currency != "" {
		return strings.ToUpper(w.currency), MinorUnit(w.currency), nil
	}
	var cart wooCart
	if _, err := w.storeCall(ctx, http.MethodGet, "/cart", "", nil, &cart); err != nil {
		return "", 0, err
	}
	return strings.ToUpper(cart.Totals.CurrencyCode), cart.Totals.CurrencyMinorUnit, nil
}

func (w *wooBackend) SyncCatalog(ctx context.Context) ([]Offer, error) {
	cur, minor, err := w.storeCurrency(ctx)
	if err != nil {
		return nil, fmt.Errorf("store currency: %w", err)
	}
	var out []Offer
	for page := 1; page <= 500; page++ {
		var ps []wooProduct
		q := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}, "status": {"publish"}}
		if err := w.rest(ctx, http.MethodGet, "/products", q, nil, &ps); err != nil {
			return nil, err
		}
		for _, p := range ps {
			switch p.Type {
			case "variable":
				for vpage := 1; vpage <= 100; vpage++ {
					var vs []wooProduct
					vq := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(vpage)}}
					if err := w.rest(ctx, http.MethodGet, fmt.Sprintf("/products/%d/variations", p.ID), vq, nil, &vs); err != nil {
						return nil, err
					}
					for _, v := range vs {
						if o, ok := w.offer(p, &v, cur, minor); ok {
							out = append(out, o)
						}
					}
					if len(vs) < 100 {
						break
					}
				}
			case "simple":
				if o, ok := w.offer(p, nil, cur, minor); ok {
					out = append(out, o)
				}
			}
		}
		if len(out) >= 50000 {
			return nil, fmt.Errorf("woocommerce: catalog reached 50000 offer cap; refusing partial sync")
		}
		if len(ps) < 100 {
			break
		}
		if page == 500 {
			return nil, fmt.Errorf("woocommerce: catalog exceeded 500 pages; refusing partial sync")
		}
	}
	return out, nil
}

// offer maps a product (and variation) to an offer (SPEC §4.2 offer_id rules).
func (w *wooBackend) offer(p wooProduct, v *wooProduct, cur string, minor int) (Offer, bool) {
	src := p
	var vid int64
	title := p.Name
	if v != nil {
		src = *v
		vid = v.ID
		var opts []string
		for _, a := range v.Attributes {
			opts = append(opts, a.Option)
		}
		if len(opts) > 0 {
			title += " - " + strings.Join(opts, ", ")
		}
	}
	if src.Price == "" || (src.Status != "" && src.Status != "publish") {
		return Offer{}, false
	}
	price, err := ParseDecimal(src.Price, minor)
	if err != nil {
		return Offer{}, false
	}
	desc := stripHTML(p.ShortDescription)
	if desc == "" {
		desc = stripHTML(p.Description)
	}
	if v != nil && stripHTML(v.Description) != "" {
		desc = stripHTML(v.Description)
	}
	o := Offer{
		OfferID: fmt.Sprintf("wc_%d_%d", p.ID, vid), SKU: src.SKU, GTIN: src.GlobalUniqueID, Title: title, Description: desc,
		PriceMinor: price, Currency: cur, Availability: wooAvailability(src.StockStatus), StockQty: src.StockQuantity,
		FulfillmentKind: KindPhysical, SourceURL: src.Permalink, Condition: "new",
	}
	if v != nil {
		o.ParentGroupID = fmt.Sprintf("wc_%d", p.ID)
		o.Attributes = map[string]string{}
		for _, a := range v.Attributes {
			o.Attributes[a.Name] = a.Option
		}
	}
	if o.SourceURL == "" {
		o.SourceURL = p.Permalink
	}
	if src.Virtual || src.Downloadable {
		o.FulfillmentKind = KindDigital
	}
	if !src.Purchasable {
		o.Availability = "out_of_stock"
	}
	if len(p.Categories) > 0 {
		o.Category = p.Categories[0].Name
	}
	if len(p.Brands) > 0 {
		o.Brand = p.Brands[0].Name
	}
	if v != nil && v.Image != nil && v.Image.Src != "" {
		o.Images = append(o.Images, v.Image.Src)
	}
	for _, im := range p.Images {
		o.Images = append(o.Images, im.Src)
	}
	return o, true
}

// parseOfferID splits "wc_{pid}_{vid}".
func parseOfferID(id string) (pid, vid int64, ok bool) {
	parts := strings.Split(id, "_")
	if len(parts) != 3 || parts[0] != "wc" {
		return 0, 0, false
	}
	p, err1 := strconv.ParseInt(parts[1], 10, 64)
	v, err2 := strconv.ParseInt(parts[2], 10, 64)
	return p, v, err1 == nil && err2 == nil && p > 0
}

// ---- Store API quote ----

type wooCartTotals struct {
	TotalItems        string `json:"total_items"`
	TotalItemsTax     string `json:"total_items_tax"`
	TotalDiscount     string `json:"total_discount"`
	TotalShipping     string `json:"total_shipping"`
	TotalShippingTax  string `json:"total_shipping_tax"`
	TotalPrice        string `json:"total_price"`
	TotalTax          string `json:"total_tax"`
	CurrencyCode      string `json:"currency_code"`
	CurrencyMinorUnit int    `json:"currency_minor_unit"`
}

type wooCartItem struct {
	Key      string `json:"key"`
	ID       int64  `json:"id"`
	Quantity int64  `json:"quantity"`
	Name     string `json:"name"`
	Prices   struct {
		Price string `json:"price"`
	} `json:"prices"`
	Totals struct {
		LineTotal    string `json:"line_total"`
		LineTotalTax string `json:"line_total_tax"`
	} `json:"totals"`
}

type wooRate struct {
	RateID      string `json:"rate_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Price       string `json:"price"`
	Taxes       string `json:"taxes"`
	MethodID    string `json:"method_id"`
	Selected    bool   `json:"selected"`
}

type wooPackage struct {
	PackageID     int64     `json:"package_id"`
	ShippingRates []wooRate `json:"shipping_rates"`
}

type wooCart struct {
	Items         []wooCartItem `json:"items"`
	Totals        wooCartTotals `json:"totals"`
	NeedsShipping bool          `json:"needs_shipping"`
	ShippingRates []wooPackage  `json:"shipping_rates"`
}

// storeCall calls a Store API cart route with a Cart-Token and returns the newest token.
func (w *wooBackend) storeCall(ctx context.Context, method, path, token string, in, out any) (string, error) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, w.base+wooStore+path, body)
	if err != nil {
		return token, err
	}
	if w.host != "" {
		req.Host = w.host
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Cart-Token", token)
	}
	upstream.Tag(req.Header, 1, w.bypassToken)
	var hdr http.Header
	err = w.do(req, out, &hdr)
	if t := hdr.Get("Cart-Token"); t != "" {
		token = t
	}
	return token, err
}

func wooAddress(a *Address, b *Buyer) map[string]string {
	m := map[string]string{}
	if a != nil {
		first, last := a.FirstName, a.LastName
		if first == "" && last == "" {
			first, last, _ = strings.Cut(a.Name, " ")
		}
		m = map[string]string{"first_name": first, "last_name": last, "address_1": a.Line1, "address_2": a.Line2,
			"city": a.City, "state": a.State, "postcode": a.PostalCode, "country": a.Country}
		if a.Phone != "" {
			m["phone"] = a.Phone
		}
	}
	if b != nil {
		if b.Email != "" {
			m["email"] = b.Email
		}
		if m["first_name"] == "" {
			m["first_name"], m["last_name"] = b.FirstName, b.LastName
		}
		if b.Phone != "" && m["phone"] == "" {
			m["phone"] = b.Phone
		}
	}
	return m
}

// Quote builds a fresh Store API cart for the session (SPEC §5.5 step 2 reference
// total). Line totals come from the cart; total_price is never recomputed.
func (w *wooBackend) Quote(ctx context.Context, s *Session) error {
	_ = localQuote(ctx, w.db, s, func(*Offer) *int64 { return nil }, true)
	s.Messages = nil
	token, err := w.storeCall(ctx, http.MethodGet, "/cart", "", nil, nil)
	if err != nil {
		return err
	}
	var cart wooCart
	for i := range s.Lines {
		l := &s.Lines[i]
		pid, vid, ok := parseOfferID(l.OfferID)
		if !ok {
			l.Available = false
			s.Messages = append(s.Messages, Message{Type: MsgError, Code: "not_found", Content: "Unknown item.", Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
			continue
		}
		id := pid
		if vid != 0 {
			id = vid
		}
		token, err = w.storeCall(ctx, http.MethodPost, "/cart/add-item", token, map[string]any{"id": id, "quantity": l.Quantity}, &cart)
		if err != nil {
			var we *wooError
			if errorsAs(err, &we) && we.Status < 500 {
				l.Available = false
				s.Messages = append(s.Messages, Message{Type: MsgError, Code: "out_of_stock", Content: l.Title + " cannot be added: " + we.Message,
					Param: fmt.Sprintf("$.line_items[%d]", i), Severity: SevRecoverable})
				continue
			}
			return err
		}
		l.Available = true
	}
	if s.Shipping != nil || s.Buyer != nil {
		in := map[string]any{"billing_address": wooAddress(s.Shipping, s.Buyer)}
		if s.Shipping != nil {
			sh := wooAddress(s.Shipping, nil)
			delete(sh, "email")
			in["shipping_address"] = sh
		}
		if token, err = w.storeCall(ctx, http.MethodPost, "/cart/update-customer", token, in, &cart); err != nil {
			return err
		}
	}
	// The selection is resolved against the rates of this cart: the address may
	// have arrived in the same update, so the previous quote had no rates yet.
	if sel := wooSelectedRate(cart, s.Selected); sel != nil {
		if token, err = w.storeCall(ctx, http.MethodPost, "/cart/select-shipping-rate", token,
			map[string]any{"package_id": sel.pkg, "rate_id": sel.id}, &cart); err != nil {
			return err
		}
	}
	if token, err = w.storeCall(ctx, http.MethodGet, "/cart", token, nil, &cart); err != nil {
		return err
	}
	s.CartToken = token
	minor := cart.Totals.CurrencyMinorUnit
	s.Currency = strings.ToUpper(cart.Totals.CurrencyCode)
	s.Meta.MinorUnit = minor
	parse := func(v string) int64 { n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64); return n } // Store API: minor-unit strings
	items := map[int64]wooCartItem{}
	for _, it := range cart.Items {
		items[it.ID] = it
	}
	for i := range s.Lines {
		l := &s.Lines[i]
		pid, vid, _ := parseOfferID(l.OfferID)
		id := pid
		if vid != 0 {
			id = vid
		}
		if it, ok := items[id]; ok && l.Available {
			l.UnitMinor = parse(it.Prices.Price)
			l.TotalMinor = parse(it.Totals.LineTotal)
			l.TaxMinor = parse(it.Totals.LineTotalTax)
			if it.Quantity != l.Quantity {
				s.Messages = append(s.Messages, Message{Type: MsgWarning, Code: "quantity_exceeded", Content: fmt.Sprintf("Only %d available.", it.Quantity),
					Param: fmt.Sprintf("$.line_items[%d]", i)})
				l.Quantity = it.Quantity
			}
		}
	}
	s.Options = nil
	selected := s.Selected
	s.Selected = nil
	for _, pkg := range cart.ShippingRates {
		for _, r := range pkg.ShippingRates {
			s.Options = append(s.Options, Option{ID: r.RateID, Type: "shipping", Title: r.Name, Description: stripHTML(r.Description),
				AmountMinor: parse(r.Price), TaxMinor: parse(r.Taxes), PackageID: pkg.PackageID, MethodID: r.MethodID})
			if r.Selected && len(selected) > 0 {
				s.Selected = append(s.Selected, r.RateID)
			}
		}
	}
	if !cart.NeedsShipping {
		for _, l := range s.Lines {
			if l.Kind == KindDigital {
				s.Options = append(s.Options, Option{ID: "digital", Type: "digital", Title: "Digital delivery"})
				break
			}
		}
	}
	t := cart.Totals
	s.Totals = Totals{Subtotal: parse(t.TotalItems), Discount: parse(t.TotalDiscount), Fulfillment: parse(t.TotalShipping),
		Tax: parse(t.TotalTax), Total: parse(t.TotalPrice), Exact: true}
	return nil
}

type wooRateRef struct {
	pkg any
	id  string
}

func wooSelectedRate(cart wooCart, selected []string) *wooRateRef {
	for _, id := range selected {
		for _, pkg := range cart.ShippingRates {
			for _, r := range pkg.ShippingRates {
				if r.RateID == id {
					return &wooRateRef{pkg: pkg.PackageID, id: id}
				}
			}
		}
	}
	return nil
}

// ---- REST v3 orders ----

type wooMeta struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

type wooOrder struct {
	ID       int64     `json:"id"`
	Number   string    `json:"number"`
	Status   string    `json:"status"`
	Currency string    `json:"currency"`
	Total    string    `json:"total"`
	MetaData []wooMeta `json:"meta_data"`
}

func (w *wooBackend) toUpstream(o *wooOrder, minor int) *UpstreamOrder {
	total, _ := ParseDecimal(o.Total, minor)
	return &UpstreamOrder{ID: strconv.FormatInt(o.ID, 10), Number: o.Number, Status: o.Status, Currency: strings.ToUpper(o.Currency), TotalMinor: total}
}

func minorOf(s *Session) int {
	if s.Meta.MinorUnit > 0 || s.Currency == "" {
		return s.Meta.MinorUnit
	}
	return MinorUnit(s.Currency)
}

// FindPendingOrder lists recent pending orders and matches the session meta
// client-side: REST v3 has no meta filter (SPEC_LOCK_NOTES S3).
func (w *wooBackend) FindPendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error) {
	after := time.Unix(s.CreatedAt-300, 0).UTC().Format("2006-01-02T15:04:05")
	for page := 1; page <= 10; page++ {
		var os []wooOrder
		q := url.Values{"status": {"pending"}, "after": {after}, "dates_are_gmt": {"true"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := w.rest(ctx, http.MethodGet, "/orders", q, nil, &os); err != nil {
			return nil, err
		}
		for i := range os {
			for _, m := range os[i].MetaData {
				if v, _ := m.Value.(string); m.Key == MetaSessionID && v == s.ID {
					return w.toUpstream(&os[i], minorOf(s)), nil
				}
			}
		}
		if len(os) < 100 {
			break
		}
	}
	return nil, nil
}

func (w *wooBackend) CreatePendingOrder(ctx context.Context, s *Session) (*UpstreamOrder, error) {
	minor := minorOf(s)
	var items []map[string]any
	for _, l := range s.Lines {
		pid, vid, ok := parseOfferID(l.OfferID)
		if !ok {
			return nil, fmt.Errorf("offer %s is not a WooCommerce offer", l.OfferID)
		}
		it := map[string]any{"product_id": pid, "quantity": l.Quantity}
		if vid != 0 {
			it["variation_id"] = vid
		}
		items = append(items, it)
	}
	body := map[string]any{
		"status": "pending", "set_paid": false, "currency": strings.ToUpper(s.Currency),
		"payment_method": "stripe", "payment_method_title": "Stripe (agentic checkout)",
		"billing":    wooAddress(s.Shipping, s.Buyer),
		"line_items": items,
		"meta_data":  []wooMeta{{Key: MetaSessionID, Value: s.ID}},
	}
	if s.Shipping != nil {
		sh := wooAddress(s.Shipping, nil)
		delete(sh, "email")
		body["shipping"] = sh
	}
	if opt := s.SelectedOption(); opt != nil && opt.Type == "shipping" {
		body["shipping_lines"] = []map[string]any{{"method_id": opt.MethodID, "method_title": opt.Title, "total": FormatDecimal(opt.AmountMinor, minor)}}
	}
	var o wooOrder
	if err := w.rest(ctx, http.MethodPost, "/orders", nil, body, &o); err != nil {
		return nil, err
	}
	return w.toUpstream(&o, minor), nil
}

func (w *wooBackend) CancelOrder(ctx context.Context, _ *Session, id string) error {
	return w.rest(ctx, http.MethodPut, "/orders/"+url.PathEscape(id), nil, map[string]any{"status": "cancelled"}, nil)
}

// MarkPaid moves the order to processing with the Stripe or x402 payment proof
// (SPEC §5.5 step 4). set_paid:true also records the payment date and reduces stock
// (wc3/_orders.md:50; SPEC_LOCK_NOTES S7).
func (w *wooBackend) MarkPaid(ctx context.Context, _ *Session, id, pi, ch string) error {
	payload := map[string]any{
		"status": "processing", "set_paid": true, "transaction_id": ch,
	}
	if strings.HasPrefix(pi, "x402:") {
		payload["payment_method"] = "x402"
		payload["payment_method_title"] = "x402 (USDC)"
		payload["meta_data"] = []wooMeta{{Key: "_x402_payment_ref", Value: pi}, {Key: "_x402_tx_hash", Value: ch}}
	} else {
		payload["meta_data"] = []wooMeta{{Key: "_stripe_intent_id", Value: pi}, {Key: "_stripe_charge_captured", Value: "yes"}}
	}
	return w.rest(ctx, http.MethodPut, "/orders/"+url.PathEscape(id), nil, payload, nil)
}

func (w *wooBackend) GetOrder(ctx context.Context, id string) (*UpstreamOrder, error) {
	var o wooOrder
	err := w.rest(ctx, http.MethodGet, "/orders/"+url.PathEscape(id), nil, nil, &o)
	var we *wooError
	if errorsAs(err, &we) && (we.Status == http.StatusNotFound || we.Status == http.StatusGone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if o.Status == "trash" {
		return nil, nil
	}
	cur := o.Currency
	if cur == "" {
		cur = w.currency
	}
	return w.toUpstream(&o, MinorUnit(cur)), nil
}
