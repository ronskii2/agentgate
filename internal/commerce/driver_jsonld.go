package commerce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/ronskii2/agentgate/internal/store"
)

// jsonldBackend reads schema.org Product markup from the site's public pages. It is
// stateless (SPEC §5.5): checkout ends with a browser hand-off to the merchant's
// own product or checkout page (continue_url); no carts, orders or payments.
type jsonldBackend struct {
	db       *store.DB
	currency string
	// pages lists public page paths (the content index).
	pages func(ctx context.Context) ([]string, error)
	// fetch returns an upstream page body.
	fetch func(ctx context.Context, path string) (*http.Response, error)
	base  string // public base URL for relative URLs
}

func (j *jsonldBackend) Name() string         { return "json_ld" }
func (j *jsonldBackend) Stateless() bool      { return true }
func (j *jsonldBackend) LocalStock() bool     { return false }
func (j *jsonldBackend) Orders() OrderBackend { return nil }

func (j *jsonldBackend) Quote(ctx context.Context, s *Session) error {
	if err := localQuote(ctx, j.db, s, func(*Offer) *int64 { return nil }, false); err != nil {
		return err
	}
	if s.NeedsShipping() {
		s.Messages = append(s.Messages, Message{Type: MsgInfo, Content: "Shipping and taxes are calculated on the merchant's checkout page."})
	}
	return nil
}

func (j *jsonldBackend) SyncCatalog(ctx context.Context) ([]Offer, error) {
	paths, err := j.pages(ctx)
	if err != nil {
		return nil, err
	}
	var out []Offer
	for _, p := range paths {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		resp, err := j.fetch(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("json_ld: fetch %s: %w", p, err)
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("json_ld: read %s: %w", p, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("json_ld: fetch %s: status %d", p, resp.StatusCode)
		}
		if !strings.Contains(resp.Header.Get("Content-Type"), "html") {
			continue
		}
		out = append(out, ExtractJSONLD(b, j.base+p, j.currency)...)
	}
	return out, nil
}

// ExtractJSONLD returns the offers described by schema.org Product objects in the
// application/ld+json blocks of a page. offer_id follows SPEC §4.2: gtin, else sku,
// else @id, else a hash of the URL.
func ExtractJSONLD(page []byte, pageURL, defaultCurrency string) []Offer {
	doc, err := html.Parse(bytes.NewReader(page))
	if err != nil {
		return nil
	}
	var blocks []string
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "script" {
			for _, a := range n.Attr {
				if a.Key == "type" && strings.EqualFold(strings.TrimSpace(a.Val), "application/ld+json") && n.FirstChild != nil {
					blocks = append(blocks, n.FirstChild.Data)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	var out []Offer
	for _, b := range blocks {
		var v any
		if json.Unmarshal([]byte(b), &v) != nil {
			continue
		}
		for _, p := range findProducts(v) {
			out = append(out, productOffers(p, pageURL, defaultCurrency)...)
		}
	}
	return out
}

func hasType(m map[string]any, t string) bool {
	switch x := m["@type"].(type) {
	case string:
		return strings.EqualFold(x, t) || strings.HasSuffix(x, "/"+t)
	case []any:
		for _, e := range x {
			if s, ok := e.(string); ok && strings.EqualFold(s, t) {
				return true
			}
		}
	}
	return false
}

func findProducts(v any) []map[string]any {
	var out []map[string]any
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			out = append(out, findProducts(e)...)
		}
	case map[string]any:
		if hasType(x, "Product") {
			out = append(out, x)
		}
		if g, ok := x["@graph"]; ok {
			out = append(out, findProducts(g)...)
		}
		if hasType(x, "ProductGroup") {
			out = append(out, findProducts(x["hasVariant"])...)
		}
	}
	return out
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.6f", x), "0"), ".")
	case map[string]any:
		if s := str(x["name"]); s != "" {
			return s
		}
		return str(x["@id"])
	case []any:
		if len(x) > 0 {
			return str(x[0])
		}
	}
	return ""
}

func strs(v any) []string {
	switch x := v.(type) {
	case []any:
		var out []string
		for _, e := range x {
			if s := str(e); s != "" {
				if m, ok := e.(map[string]any); ok && str(m["url"]) != "" {
					s = str(m["url"])
				}
				out = append(out, s)
			}
		}
		return out
	case map[string]any:
		if u := str(x["url"]); u != "" {
			return []string{u}
		}
	}
	if s := str(v); s != "" {
		return []string{s}
	}
	return nil
}

var nonIDRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func schemaAvailability(s string) string {
	s = strings.ToLower(s[strings.LastIndex(s, "/")+1:])
	switch s {
	case "outofstock", "soldout", "discontinued":
		return "out_of_stock"
	case "preorder", "presale":
		return "preorder"
	case "backorder":
		return "backorder"
	default:
		return "in_stock"
	}
}

func productOffers(p map[string]any, pageURL, defaultCurrency string) []Offer {
	var offers []map[string]any
	switch x := p["offers"].(type) {
	case map[string]any:
		if hasType(x, "AggregateOffer") {
			if inner, ok := x["offers"]; ok {
				if arr, ok := inner.([]any); ok {
					for _, e := range arr {
						if m, ok := e.(map[string]any); ok {
							offers = append(offers, m)
						}
					}
				} else if m, ok := inner.(map[string]any); ok {
					offers = append(offers, m)
				}
			}
			if len(offers) == 0 {
				x2 := map[string]any{}
				for k, v := range x {
					x2[k] = v
				}
				x2["price"] = x["lowPrice"]
				offers = append(offers, x2)
			}
		} else {
			offers = append(offers, x)
		}
	case []any:
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				offers = append(offers, m)
			}
		}
	}
	var out []Offer
	for i, of := range offers {
		cur := strings.ToUpper(str(of["priceCurrency"]))
		if cur == "" {
			if ps, ok := of["priceSpecification"].(map[string]any); ok {
				cur = strings.ToUpper(str(ps["priceCurrency"]))
				if of["price"] == nil {
					of["price"] = ps["price"]
				}
			}
		}
		if cur == "" {
			cur = strings.ToUpper(defaultCurrency)
		}
		priceStr := str(of["price"])
		if cur == "" || priceStr == "" {
			continue
		}
		price, err := ParseDecimal(priceStr, MinorUnit(cur))
		if err != nil {
			continue
		}
		gtin := ""
		gtinFromProduct := false
		for _, k := range []string{"gtin", "gtin14", "gtin13", "gtin12", "gtin8"} {
			if gtin = str(of[k]); gtin != "" {
				break
			}
			if gtin = str(p[k]); gtin != "" {
				gtinFromProduct = true
				break
			}
		}
		sku := str(of["sku"])
		skuFromProduct := false
		if sku == "" {
			sku = str(p["sku"])
			skuFromProduct = sku != ""
		}
		url := str(of["url"])
		if url == "" {
			url = str(p["url"])
		}
		if url == "" {
			url = pageURL
		}
		var id string
		switch {
		case gtin != "":
			id = "gtin_" + gtin
			if gtinFromProduct && len(offers) > 1 {
				id += fmt.Sprintf("_%d", i)
			}
		case sku != "":
			id = "sku_" + sku
			if skuFromProduct && len(offers) > 1 {
				id += fmt.Sprintf("_%d", i)
			}
		case str(of["@id"]) != "":
			id = "id_" + str(of["@id"])
		case str(p["@id"]) != "":
			id = "id_" + str(p["@id"])
			if len(offers) > 1 {
				id += fmt.Sprintf("_%d", i)
			}
		default:
			sum := sha256.Sum256([]byte(fmt.Sprintf("%s#%d", url, i)))
			id = "url_" + hex.EncodeToString(sum[:8])
		}
		if skuFromProduct && len(offers) > 1 {
			sku = "" // avoid unique-SKU collisions across variants sharing a parent SKU
		}
		id = strings.Trim(nonIDRe.ReplaceAllString(id, "_"), "_")
		if len(id) > 128 {
			sum := sha256.Sum256([]byte(id))
			id = id[:100] + "_" + hex.EncodeToString(sum[:6])
		}
		o := Offer{
			OfferID: id, SKU: sku, GTIN: gtin, Title: str(p["name"]), Description: stripHTML(str(p["description"])),
			Brand: str(p["brand"]), Category: str(p["category"]), PriceMinor: price, Currency: cur,
			Availability: schemaAvailability(str(of["availability"])), Condition: "new", FulfillmentKind: KindPhysical,
			Images: strs(p["image"]), SourceURL: url, CheckoutURL: url,
		}
		if g := str(p["inProductGroupWithID"]); g != "" {
			o.ParentGroupID = g
		}
		if c := strings.ToLower(str(of["itemCondition"])); strings.Contains(c, "used") {
			o.Condition = "used"
		} else if strings.Contains(c, "refurbished") {
			o.Condition = "refurbished"
		}
		if o.Title == "" {
			continue
		}
		out = append(out, o)
	}
	return out
}
