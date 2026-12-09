package sidecar

import (
	"strings"
	"testing"
)

func TestApacheAndLiteSpeedHardening(t *testing.T) {
	tok := strings.Repeat("a", 64)
	for _, srv := range []string{"apache", "litespeed"} {
		out, err := Generate(Params{
			Server:      srv,
			Domains:     []string{"shop.example.test"},
			BypassToken: tok,
			MCPPath:     "/mcp",
			PaidPaths:   []string{"/api/v1/market-report"},
		})
		if err != nil {
			t.Fatalf("%s: %v", srv, err)
		}
		for _, want := range []string{
			"RewriteRule ^/*(",
			"[P,L,NE]",
			"RequestHeader unset X-AgentGate-Internal-Bypass",
			"RequestHeader set X-Forwarded-Proto",
			`Header always merge Vary "Accept"`,
			"api/v1/market-report",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s snippet missing %q:\n%s", srv, want, out)
			}
		}
		if srv == "apache" && strings.Contains(out, "(or a .htaccess file)") {
			t.Errorf("apache snippet must not recommend .htaccess with ProxyPreserveHost")
		}
		if srv == "apache" && strings.Contains(out, "%{REQUEST_URI}e.md") {
			t.Errorf("apache snippet must not emit broken </.md> Link header via %%{REQUEST_URI}e.md")
		}
	}
}

func TestNginxSidecarHidesDuplicateUpstreamHeaders(t *testing.T) {
	files, err := GenerateFiles(Params{
		Server:  "nginx",
		Domains: []string{"shop.example.test"},
		MCPPath: "/mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	locs := files["agentgate-locations.conf"]
	for _, want := range []string{"proxy_hide_header CDN-Cache-Control;", "proxy_hide_header Cache-Control;", "proxy_hide_header Vary;"} {
		if !strings.Contains(locs, want) {
			t.Errorf("nginx @agentgate_md missing %q:\n%s", want, locs)
		}
	}
}

func TestSidecarExactPaidPathMatchesTrailingSlash(t *testing.T) {
	p := Params{
		Server:      "nginx",
		Domains:     []string{"shop.example.test"},
		BypassToken: strings.Repeat("a", 64),
		MCPPath:     "/mcp",
		PaidPaths:   []string{"/v1/report"},
	}
	files, err := GenerateFiles(p)
	if err != nil {
		t.Fatal(err)
	}
	locs := files["agentgate-locations.conf"]
	for _, want := range []string{"location = /v1/report {", "location = /v1/report/ {"} {
		if !strings.Contains(locs, want) {
			t.Errorf("nginx locations missing %q:\n%s", want, locs)
		}
	}
	alt := regexAlternation(p)
	if !strings.Contains(alt, `v1/report/*`) {
		t.Errorf("apache/litespeed regex alternation must allow trailing slash on /v1/report, got %q", alt)
	}
}
