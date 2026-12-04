package e2e

import (
	"net/http"
	"testing"
)

// SPEC §5.1.4: link-preview bots get free HTML under a strict per-subnet token bucket;
// browsers and non-public resources are not affected by that bucket.
func TestPreviewBotSubnetBucket(t *testing.T) {
	o := NewOrigin(t)
	g := Start(t, o.URL, `content:
  enabled: false
identity:
  preview_bot_rate_per_minute: 2`)
	tg := map[string]string{"User-Agent": "TelegramBot (like TwitterBot)"}
	for i := 0; i < 2; i++ {
		if r, _ := g.Get("/blog/hello", tg); r.StatusCode != http.StatusOK {
			t.Fatalf("preview %d: %d", i, r.StatusCode)
		}
	}
	r, _ := g.Get("/blog/hello", tg)
	if r.StatusCode != http.StatusTooManyRequests || r.Header.Get("Retry-After") == "" {
		t.Fatalf("third preview in the same subnet: %d", r.StatusCode)
	}
	if r, _ := g.Get("/blog/hello", map[string]string{"User-Agent": "Mozilla/5.0 Firefox/140.0"}); r.StatusCode != http.StatusOK {
		t.Fatalf("browser was rate limited: %d", r.StatusCode)
	}
}
