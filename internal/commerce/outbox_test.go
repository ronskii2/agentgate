package commerce

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ronskii2/agentgate/internal/config"
)

// SPEC_LOCK_NOTES C6: configured receivers may be private or loopback; URLs that
// came from a platform profile only reach public addresses.
func TestWebhookClientForTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	c := &Core{Cfg: &config.Commerce{ACP: config.ACP{WebhookURL: srv.URL + "/acp"}}, webhookClient: NewWebhookClient()}
	if c.clientFor(srv.URL+"/acp") != operatorClient {
		t.Fatal("configured ACP receiver must use the operator client")
	}
	resp, err := c.clientFor(srv.URL+"/acp").Post(srv.URL+"/acp", "application/json", nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("configured loopback receiver: %v", err)
	}
	resp.Body.Close()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer tls.Close()
	_, err = c.clientFor(tls.URL+"/platform").Post(tls.URL+"/platform", "application/json", nil)
	if err == nil {
		t.Fatal("a platform-supplied loopback URL must be refused")
	}
	t.Logf("refused: %v", err)
}
