package commerce

import (
	"strings"
	"testing"
)

// SPEC §4.2: offer_id is gtin, else sku, else @id, else a hash of the URL.
func TestExtractJSONLDOfferIDs(t *testing.T) {
	page := `<html><head>
<script type="application/ld+json">{"@context":"https://schema.org","@graph":[
 {"@type":"Product","name":"With GTIN","gtin13":"4006381333931","sku":"S-1","offers":{"@type":"Offer","price":"10.00","priceCurrency":"USD","availability":"https://schema.org/InStock"}},
 {"@type":"Product","name":"With SKU","sku":"S 2/x","offers":{"@type":"Offer","price":"5","priceCurrency":"EUR","availability":"https://schema.org/OutOfStock"}},
 {"@type":"Product","@id":"https://shop.example.test/p/3#product","name":"With ID","offers":[{"@type":"Offer","price":"1.50"},{"@type":"Offer","price":"2.50"}]},
 {"@type":"Product","name":"Hash only","offers":{"@type":"AggregateOffer","lowPrice":"7.25","priceCurrency":"USD"}},
 {"@type":"Product","name":"No price","offers":{"@type":"Offer"}}
]}</script>
<script type="application/ld+json">{"@type":"ProductGroup","name":"Tee","hasVariant":[{"@type":"Product","name":"Tee L","sku":"TEE-L","inProductGroupWithID":"TEE","offers":{"price":"20","priceCurrency":"USD","itemCondition":"https://schema.org/UsedCondition"}}]}</script>
<script type="application/ld+json">not json</script>
</head><body></body></html>`
	offers := ExtractJSONLD([]byte(page), "https://shop.example.test/p/all", "USD")
	got := map[string]Offer{}
	for _, o := range offers {
		got[o.OfferID] = o
	}
	want := []string{"gtin_4006381333931", "sku_S_2_x", "id_https_shop.example.test_p_3_product_0", "id_https_shop.example.test_p_3_product_1", "sku_TEE-L"}
	for _, id := range want {
		if _, ok := got[id]; !ok {
			t.Errorf("missing offer %s (have %v)", id, keys(got))
		}
	}
	if len(offers) != 6 {
		t.Fatalf("offers: %d %v", len(offers), keys(got))
	}
	var hashed *Offer
	for i := range offers {
		if strings.HasPrefix(offers[i].OfferID, "url_") {
			hashed = &offers[i]
		}
	}
	if hashed == nil || hashed.PriceMinor != 725 || len(hashed.OfferID) != len("url_")+16 {
		t.Fatalf("URL-hash offer: %+v", hashed)
	}
	if o := got["gtin_4006381333931"]; o.PriceMinor != 1000 || o.Availability != "in_stock" || o.SourceURL != "https://shop.example.test/p/all" {
		t.Errorf("gtin offer: %+v", o)
	}
	if o := got["sku_S_2_x"]; o.Currency != "EUR" || o.PriceMinor != 500 || o.Availability != "out_of_stock" {
		t.Errorf("sku offer: %+v", o)
	}
	if o := got["id_https_shop.example.test_p_3_product_1"]; o.Currency != "USD" || o.PriceMinor != 250 {
		t.Errorf("default currency: %+v", o)
	}
	if o := got["sku_TEE-L"]; o.ParentGroupID != "TEE" || o.Condition != "used" {
		t.Errorf("variant: %+v", o)
	}
	// Stable across runs.
	again := ExtractJSONLD([]byte(page), "https://shop.example.test/p/all", "USD")
	for i := range again {
		if again[i].OfferID != offers[i].OfferID {
			t.Fatal("offer ids are not deterministic")
		}
	}
}

func keys(m map[string]Offer) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
