package adapter_test

import (
	"encoding/json"
	"strings"
	"testing"

	_ "github.com/caddyserver/caddy/v2/modules/standard"

	"github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/config"
	_ "github.com/ronskii2/agentgate/internal/gateway"
)

func build(t *testing.T, y string) (string, map[string]any) {
	t.Helper()
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate().Err(); err != nil {
		t.Fatal(err)
	}
	out, _, err := adapter.Build(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	json.Unmarshal(out, &doc)
	return string(out), doc
}

func TestFrontProxyFastCGI(t *testing.T) {
	js, doc := build(t, `
global: {mode: front_proxy, data_dir: /tmp/ag, admin_socket: "unix//tmp/ag.sock", trusted_proxies: ["10.0.0.0/8"]}
sites:
  - id: wp
    domains: [blog.example.test]
    upstream_fastcgi: "unix//run/php/php8.3-fpm.sock"
    document_root: /var/www/html
`)
	for _, want := range []string{`"transport":{"protocol":"fastcgi"`, `"handler":"agentgate"`, `"site_id":"wp"`, `"10.0.0.0/8"`, `"blog.example.test"`, `"listen":"unix//tmp/ag.sock"`} {
		if !strings.Contains(js, want) {
			t.Errorf("adapted JSON missing %s", want)
		}
	}
	if _, ok := doc["apps"].(map[string]any)["agentgate"]; !ok {
		t.Error("agentgate app missing")
	}
	// The internal loopback listener for AgentGate's own fetches of PHP sites.
	if !strings.Contains(js, `"127.0.0.1:8788"`) && !strings.Contains(js, `:8788`) {
		t.Error("internal listener missing")
	}
}

func TestSidecarBindsLoopbackWithoutTLS(t *testing.T) {
	js, _ := build(t, `
global: {mode: sidecar, sidecar_listen: "127.0.0.1:8787", data_dir: /tmp/ag, metrics_listen: "127.0.0.1:9187"}
sites:
  - id: s
    domains: [shop.example.test]
    upstream: "http://127.0.0.1:8089"
`)
	for _, want := range []string{`"listen":["127.0.0.1:8787"]`, `"automatic_https":{"disable":true}`, `"handler":"metrics"`, `"127.0.0.1:9187"`, `"dial":"127.0.0.1:8089"`} {
		if !strings.Contains(js, want) {
			t.Errorf("adapted JSON missing %s\n%s", want, js)
		}
	}
	// Credentials and payment proofs never reach access logs.
	for _, h := range []string{"Authorization", "Payment-Signature", "X-Payment", "Cookie"} {
		if !strings.Contains(strings.ReplaceAll(js, "\\u003e", ">"), `"request>headers>`+h+`"`) {
			t.Errorf("log filter for %s missing", h)
		}
	}
}

func TestMultipleSitesOneProcess(t *testing.T) {
	js, _ := build(t, `
global: {mode: sidecar, data_dir: /tmp/ag}
sites:
  - {id: a, domains: [a.example.test, www.a.example.test], upstream: "http://127.0.0.1:9001"}
  - {id: b, domains: [b.example.test], upstream: "http://127.0.0.1:9002"}
`)
	for _, want := range []string{`"site_id":"a"`, `"site_id":"b"`, `"www.a.example.test"`, `"dial":"127.0.0.1:9001"`, `"dial":"127.0.0.1:9002"`} {
		if !strings.Contains(js, want) {
			t.Errorf("missing %s", want)
		}
	}
}
