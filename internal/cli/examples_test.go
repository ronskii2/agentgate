package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronskii2/agentgate/internal/commerce"
)

// Every shipped example must pass validate as is (P4.7).
func TestExamplesValidate(t *testing.T) {
	cfgs, _ := filepath.Glob("../../examples/*/agentgate.yaml")
	if len(cfgs) < 4 {
		t.Fatalf("expected at least 4 examples, found %v", cfgs)
	}
	for _, cfg := range cfgs {
		name := filepath.Base(filepath.Dir(cfg))
		t.Run(name, func(t *testing.T) {
			code, out := run(t, "validate", "--config", cfg)
			if code != 0 || !strings.Contains(out, "VALID") {
				t.Fatalf("validate %s: %d\n%s", cfg, code, out)
			}
		})
	}
	raw, err := os.ReadFile("../../examples/04-digital-store/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var offers []commerce.Offer
	if err := json.Unmarshal(raw, &offers); err != nil || len(offers) == 0 {
		t.Fatalf("digital catalog example: %v", err)
	}
	for _, o := range offers {
		if o.OfferID == "" || o.PriceMinor <= 0 || o.Currency == "" {
			t.Fatalf("incomplete catalog entry: %+v", o)
		}
	}
}
