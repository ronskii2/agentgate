//go:build linux || darwin

package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/ronskii2/agentgate/internal/commerce"
)

// P3.26 (SPEC §5.6.3): the Caddy access log never carries credentials, payment
// proofs, signatures or buyer data. Caddy opens its stderr writer when the config
// loads, so stderr is redirected to a file for the lifetime of this gateway.
func TestAccessLogMasksSecretsAndBuyerData(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "access.log")
	f, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	// Caddy keeps its stderr writer in a process-wide pool, so the file
	// descriptor itself is redirected while this gateway runs.
	saved, err := unix.Dup(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Dup2(int(f.Fd()), 2); err != nil {
		t.Fatal(err)
	}
	restored := false
	restore := func() {
		if !restored {
			_ = unix.Dup2(saved, 2)
			_ = unix.Close(saved)
			restored = true
		}
	}
	defer restore()
	t.Cleanup(func() { restore(); f.Close() })

	s := startShop(t, "")
	id := s.readyACPSession()
	if _, cs := s.acp("POST", "/checkout_sessions/"+id+"/complete", newIdem(), spt("spt_ok")); cs["status"] != "completed" {
		t.Fatalf("complete: %v", cs)
	}
	body := []byte(`{"id":1001,"status":"completed","refunds":[]}`)
	s.g.Do("POST", commerce.WooWebhookPath, map[string]string{"X-WC-Webhook-Signature": wooSign(wooHookSec, body), "X-WC-Webhook-Delivery-ID": "d9"}, bytes.NewReader(body))
	s.g.Get("/_agentgate/feeds/acp.ndjson.gz", map[string]string{"Authorization": "Bearer " + feedToken})
	s.g.Get("/llms.txt?token=query-secret-1&oauth_signature=oauth-secret-2&oauth_consumer_key=ck_query_3", map[string]string{
		"Cookie": "session=cookie-secret-4", "Payment-Signature": "payment-proof-5", "X-Api-Key": "api-key-6", "Signature": "sig1=:c2lnLXNlY3JldA==:"})
	restore()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	if !strings.Contains(log, `"handled request"`) || !strings.Contains(log, "/acp/checkout_sessions") {
		t.Fatalf("access log not captured (%d bytes)", len(raw))
	}
	for _, secret := range []string{acpKey, feedToken, "spt_ok", "jane@example.test", testAddress, "15551234567",
		wooSign(wooHookSec, body), "query-secret-1", "oauth-secret-2", "ck_query_3", "cookie-secret-4", "payment-proof-5", "api-key-6",
		"c2lnLXNlY3JldA", "cart_1"} {
		if strings.Contains(log, secret) {
			i := strings.Index(log, secret)
			lo := max(0, i-200)
			t.Errorf("access log contains %q: …%s…", secret, log[lo:min(len(log), i+100)])
		}
	}
}
