package commerce

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"sort"
	"strings"
)

// ACP product feed export (SPEC_LOCK_NOTES A1, D5): gzipped JSON Lines whose lines
// are ACP Product objects (schema.feed.json), protected by a Bearer token, with an
// RFC 9530 Content-Digest and an ETag.

type feedPrice struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

type feedLink struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

type feedSeller struct {
	Name  string     `json:"name,omitempty"`
	Links []feedLink `json:"links,omitempty"`
}

type feedVariant struct {
	ID             string              `json:"id"`
	Title          string              `json:"title"`
	Description    map[string]string   `json:"description,omitempty"`
	URL            string              `json:"url,omitempty"`
	Barcodes       []map[string]string `json:"barcodes,omitempty"`
	Price          *feedPrice          `json:"price,omitempty"`
	Availability   map[string]any      `json:"availability,omitempty"`
	Categories     []map[string]string `json:"categories,omitempty"`
	Condition      []string            `json:"condition,omitempty"`
	VariantOptions []map[string]string `json:"variant_options,omitempty"`
	Media          []map[string]string `json:"media,omitempty"`
	Seller         *feedSeller         `json:"seller,omitempty"`
}

type feedProduct struct {
	ID          string            `json:"id"`
	Title       string            `json:"title,omitempty"`
	Description map[string]string `json:"description,omitempty"`
	URL         string            `json:"url,omitempty"`
	Variants    []feedVariant     `json:"variants"`
}

func (c *Core) feedSeller() *feedSeller {
	m := c.Cfg.Merchant
	s := &feedSeller{Name: m.DisplayName}
	for _, l := range []feedLink{{"terms_of_service", m.TermsURL}, {"privacy_policy", m.PrivacyURL}, {"refund_policy", m.ReturnPolicyURL}} {
		if l.URL != "" {
			s.Links = append(s.Links, l)
		}
	}
	return s
}

// FeedProducts groups offers into ACP products (parent_group_id, else offer_id).
func (c *Core) FeedProducts(ctx context.Context) ([]feedProduct, error) {
	offers, err := ListOffers(ctx, c.DB)
	if err != nil {
		return nil, err
	}
	seller := c.feedSeller()
	byID := map[string]*feedProduct{}
	var order []string
	for _, o := range offers {
		pid := o.ParentGroupID
		if pid == "" {
			pid = o.OfferID
		}
		p, ok := byID[pid]
		if !ok {
			p = &feedProduct{ID: pid, Title: o.Title, URL: o.SourceURL}
			if o.Description != "" {
				p.Description = map[string]string{"plain": o.Description}
			}
			byID[pid] = p
			order = append(order, pid)
		}
		v := feedVariant{ID: o.OfferID, Title: o.Title, URL: o.SourceURL, Seller: seller,
			Price: &feedPrice{Amount: o.PriceMinor, Currency: strings.ToUpper(o.Currency)}}
		if o.Description != "" {
			v.Description = map[string]string{"plain": o.Description}
		}
		if o.GTIN != "" {
			v.Barcodes = []map[string]string{{"type": "GTIN", "value": o.GTIN}}
		}
		v.Availability = map[string]any{"available": o.Availability != "out_of_stock", "status": o.Availability}
		if o.Category != "" {
			v.Categories = []map[string]string{{"value": o.Category, "taxonomy": "merchant"}}
		}
		if o.Condition != "" {
			v.Condition = []string{o.Condition}
		}
		keys := make([]string, 0, len(o.Attributes))
		for k := range o.Attributes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v.VariantOptions = append(v.VariantOptions, map[string]string{"name": k, "value": o.Attributes[k]})
		}
		for _, img := range o.Images {
			v.Media = append(v.Media, map[string]string{"type": "image", "url": img})
		}
		p.Variants = append(p.Variants, v)
	}
	out := make([]feedProduct, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

type cachedFeed struct {
	body   []byte
	etag   string
	digest string
}

func (c *Core) invalidateFeedCache() {
	c.feedMu.Lock()
	c.feedCache = nil
	c.feedMu.Unlock()
}

func (c *Core) buildFeed(ctx context.Context) (*cachedFeed, error) {
	c.feedMu.Lock()
	if c.feedCache != nil {
		cf := c.feedCache
		c.feedMu.Unlock()
		return cf, nil
	}
	c.feedMu.Unlock()

	products, err := c.FeedProducts(ctx)
	if err != nil {
		return nil, err
	}
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	for _, p := range products {
		_ = enc.Encode(p)
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.DefaultCompression)
	zw.Header.ModTime = zw.Header.ModTime.UTC() // zero time: deterministic output
	_, _ = zw.Write(raw.Bytes())
	_ = zw.Close()
	body := gz.Bytes()
	cf := &cachedFeed{
		body:   body,
		etag:   `"` + RawHash(raw.Bytes())[4:36] + `"`,
		digest: ContentDigest(body),
	}
	c.feedMu.Lock()
	c.feedCache = cf
	c.feedMu.Unlock()
	return cf, nil
}

// ServeFeed serves the ACP feed export.
func (c *Core) ServeFeed(w http.ResponseWriter, r *http.Request) {
	tok := os.Getenv(c.Cfg.ACP.FeedReadTokenEnv)
	h := r.Header.Get("Authorization")
	if tok == "" || len(h) < 8 || !strings.EqualFold(h[:7], "bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimSpace(h[7:])), []byte(tok)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="acp-feed"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"type": "invalid_request", "code": "unauthorized", "message": "a valid feed Bearer token is required"})
		return
	}
	cf, err := c.buildFeed(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"type": "service_unavailable", "code": "catalog_unavailable", "message": "catalog unavailable"})
		return
	}
	if r.Header.Get("If-None-Match") == cf.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="acp.ndjson.gz"`)
	w.Header().Set("Content-Digest", cf.digest)
	w.Header().Set("ETag", cf.etag)
	w.Header().Set("Cache-Control", "private, max-age=300")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(cf.body)
}

// ServeOrderPage serves the order permalink (no buyer data or download links:
// order ids are unauthenticated capabilities, the page shows status, items and totals only).
func (c *Core) ServeOrderPage(w http.ResponseWriter, r *http.Request, id string) {
	o, s := c.OrderByID(r.Context(), id)
	if o == nil {
		http.NotFound(w, r)
		return
	}
	cur := ""
	var lines []Line
	if s != nil {
		cur, lines = s.Currency, s.Lines
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		type line struct {
			Title    string `json:"title"`
			Quantity int64  `json:"quantity"`
			Total    int64  `json:"total"`
		}
		var ls []line
		for _, l := range lines {
			ls = append(ls, line{l.Title, l.Quantity, l.TotalMinor})
		}
		writeJSON(w, 200, map[string]any{"order_id": o.OrderID, "status": o.Status, "currency": cur, "line_items": ls, "totals": o.Totals})
		return
	}
	d := MinorUnit(cur)
	var b strings.Builder
	fmt.Fprintf(&b, "<!doctype html><meta charset=utf-8><meta name=robots content=noindex><title>Order %s</title>", html.EscapeString(o.OrderID))
	fmt.Fprintf(&b, "<h1>Order %s</h1><p>Status: <strong>%s</strong></p><table>", html.EscapeString(o.OrderID), html.EscapeString(o.Status))
	for _, l := range lines {
		fmt.Fprintf(&b, "<tr><td>%s</td><td>× %d</td><td>%s %s</td></tr>", html.EscapeString(l.Title), l.Quantity, FormatDecimal(l.TotalMinor, d), html.EscapeString(cur))
	}
	fmt.Fprintf(&b, "</table><p>Total: %s %s</p>", FormatDecimal(o.Totals.Total, d), html.EscapeString(cur))
	if e := c.Cfg.Merchant.SupportEmail; e != "" {
		fmt.Fprintf(&b, "<p>Questions? <a href=\"mailto:%s\">%s</a></p>", html.EscapeString(e), html.EscapeString(e))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	_, _ = w.Write([]byte(b.String()))
}
