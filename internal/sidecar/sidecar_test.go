package sidecar

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func params(server string) Params {
	tok, _ := NewBypassToken()
	return Params{Server: server, Domains: []string{"shop.example.test"}, SidecarListen: "127.0.0.1:8787",
		BypassToken: tok, MCPPath: "/mcp", PaidPaths: []string{"/api/v1/market-report", "/exports/*"}, FeedPath: "/_agentgate/feeds/acp.ndjson.gz"}
}

func TestNginxDedicatedListenerNeverForwards(t *testing.T) {
	files, err := GenerateFiles(params("nginx"))
	if err != nil {
		t.Fatal(err)
	}
	out := files["nginx-agentgate.conf"] + files["agentgate-locations.conf"]
	if !strings.Contains(out, "listen 127.0.0.1:8089;") {
		t.Fatal("dedicated listener missing")
	}
	// The dedicated server block must not contain proxy_pass to AgentGate.
	start := strings.Index(out, "listen 127.0.0.1:8089;")
	end := strings.Index(out[start:], "\n}\n")
	block := out[start : start+end]
	if strings.Contains(block, "8787") || strings.Contains(block, "proxy_pass") {
		t.Fatalf("dedicated listener forwards to AgentGate:\n%s", block)
	}
	for _, want := range []string{"map $http_accept $agentgate_wants_md", `CDN-Cache-Control "no-store"`, "location = /mcp", "location ^~ /ucp/", "location = /api/v1/market-report", "location ^~ /exports/", `location ~ \.md$`} {
		if !strings.Contains(out, want) {
			t.Errorf("nginx snippet missing %q", want)
		}
	}
}

func TestRewriteRulesAlwaysCheckBypassToken(t *testing.T) {
	for _, server := range []string{"apache", "litespeed"} {
		p := params(server)
		out, err := Generate(p)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(out, "\n")
		rules := 0
		for i, l := range lines {
			if !strings.HasPrefix(l, "RewriteRule") {
				continue
			}
			rules++
			// Walk back over the RewriteCond lines of this rule.
			found := false
			for j := i - 1; j >= 0 && strings.HasPrefix(lines[j], "RewriteCond"); j-- {
				if lines[j] == "RewriteCond %{HTTP:X-AgentGate-Internal-Bypass} !="+p.BypassToken {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: rule without bypass condition: %s", server, l)
			}
		}
		if rules != 3 {
			t.Errorf("%s: expected 3 rules, got %d", server, rules)
		}
	}
}

func TestRegexAlternationMatchesAgentPaths(t *testing.T) {
	p := params("apache")
	re := regexp.MustCompile(`^/?(` + regexAlternation(p) + `)$`)
	for path, want := range map[string]bool{
		"/llms.txt": true, "/llms-full.txt": true, "/llms-docs.txt": true, "/mcp": true, "/ucp/v1/checkout-sessions": true,
		"/.well-known/ucp": true, "/acp/checkout_sessions": true, "/_agentgate/webhooks/woocommerce": true,
		"/api/v1/market-report": true, "/exports/2026.csv": true, "/": false, "/shop/item": false, "/mcpx": false,
	} {
		if got := re.MatchString(path); got != want {
			t.Errorf("%s: %v want %v", path, got, want)
		}
	}
}

func TestTokenRequired(t *testing.T) {
	p := params("apache")
	p.BypassToken = ""
	if _, err := Generate(p); err == nil {
		t.Fatal("apache without token must fail")
	}
}

// Validates the generated Nginx files with the real nginx binary when available.
func TestNginxSyntax(t *testing.T) {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("nginx not installed")
	}
	dir := t.TempDir()
	p := params("nginx")
	files, err := GenerateFiles(p)
	if err != nil {
		t.Fatal(err)
	}
	snip := filepath.Join(dir, "snippets")
	os.MkdirAll(snip, 0o755)
	os.WriteFile(filepath.Join(dir, "fastcgi_params"), []byte("fastcgi_param QUERY_STRING $query_string;\n"), 0o644)
	for name, body := range files {
		body = strings.ReplaceAll(body, "/etc/nginx/snippets/", snip+"/")
		target := filepath.Join(snip, name)
		if name == "nginx-agentgate.conf" {
			target = filepath.Join(dir, name)
		}
		os.WriteFile(target, []byte(body), 0o644)
	}
	conf := fmt.Sprintf(`error_log %[1]s/error.log;
pid %[1]s/nginx.pid;
events {}
http {
    access_log off;
    client_body_temp_path %[1]s/tmp; proxy_temp_path %[1]s/tmp; fastcgi_temp_path %[1]s/tmp; uwsgi_temp_path %[1]s/tmp; scgi_temp_path %[1]s/tmp;
    include %[1]s/nginx-agentgate.conf;
    server {
        listen 127.0.0.1:18080;
        server_name shop.example.test;
        include %[2]s/agentgate-locations.conf;
        location / {
            error_page 418 = @agentgate_md;
            if ($agentgate_wants_md) { return 418; }
            root /tmp;
        }
    }
}
`, dir, snip)
	cpath := filepath.Join(dir, "nginx.conf")
	os.WriteFile(cpath, []byte(conf), 0o644)
	out, err := exec.Command(bin, "-t", "-p", dir, "-c", cpath).CombinedOutput()
	if err != nil {
		t.Fatalf("nginx -t failed: %v\n%s", err, out)
	}
}
