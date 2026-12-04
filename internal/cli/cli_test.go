package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/caddyserver/caddy/v2/modules/standard"

	_ "github.com/ronskii2/agentgate/internal/commerce"
	_ "github.com/ronskii2/agentgate/internal/gateway"
	_ "github.com/ronskii2/agentgate/internal/mcpserver"
	_ "github.com/ronskii2/agentgate/internal/pay402"
)

func run(t *testing.T, args ...string) (int, string) {
	t.Helper()
	c, ok := Lookup(args[0])
	if !ok {
		t.Fatalf("no command %s", args[0])
	}
	var b bytes.Buffer
	code := c.Run(args[1:], &b)
	return code, b.String()
}

// P4.2 + P4.3: every init variant produces a configuration that validate accepts,
// and validate refuses the placeholder pay_to once dry_run is off.
func TestInitVariantsValidate(t *testing.T) {
	cases := [][]string{
		{"--mode", "front_proxy", "--profile", "docs"},
		{"--mode", "front_proxy", "--profile", "api"},
		{"--mode", "front_proxy", "--profile", "wordpress", "--fastcgi", "unix//run/php/php8.3-fpm.sock"},
		{"--mode", "sidecar", "--server", "nginx", "--profile", "store"},
		{"--mode", "sidecar", "--server", "apache", "--profile", "docs"},
		{"--mode", "sidecar", "--server", "litespeed", "--profile", "wordpress"},
	}
	for _, c := range cases {
		t.Run(strings.Join(c, " "), func(t *testing.T) {
			dir := t.TempDir()
			args := append([]string{"init", "--domain", "shop.example.com", "--out", dir, "--data-dir", filepath.Join(dir, "data")}, c...)
			code, out := run(t, args...)
			if code != 0 {
				t.Fatalf("init: %d\n%s", code, out)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "*"))
			if c[1] == "sidecar" && len(files) < 2 {
				t.Fatalf("sidecar init wrote no web-server snippet: %v", files)
			}
			cfg := filepath.Join(dir, "agentgate.yaml")
			// Only operator-supplied data may be missing: the merchant profile and
			// the OpenAPI file. validate names each of them.
			code, out = run(t, "validate", "--config", cfg)
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "error:") && !strings.Contains(line, "commerce.merchant.") && !strings.Contains(line, "mcp.openapi_spec") {
					t.Errorf("unexpected validation error in generated config: %s", line)
				}
			}
			raw, _ := os.ReadFile(cfg)
			filled := strings.NewReplacer(
				`legal_name: ""`, `legal_name: "Example Goods LLC"`,
				`display_name: ""`, `display_name: "Example Goods"`,
				`support_email: ""`, `support_email: "help@shop.example.com"`,
				`terms_url: ""`, `terms_url: "https://shop.example.com/terms"`,
				`privacy_url: ""`, `privacy_url: "https://shop.example.com/privacy"`,
				`return_policy_url: ""`, `return_policy_url: "https://shop.example.com/returns"`,
				`shipping_countries: []`, `shipping_countries: ["US"]`).Replace(string(raw))
			if err := os.WriteFile(cfg, []byte(filled), 0o600); err != nil {
				t.Fatal(err)
			}
			// openapi_spec "./openapi.json" resolves next to the config file.
			spec := `{"openapi":"3.1.0","info":{"title":"t","version":"1"},"paths":{"/v1/items":{"get":{"operationId":"listItems","responses":{"200":{"description":"ok"}}}}}}`
			if err := os.WriteFile(filepath.Join(dir, "openapi.json"), []byte(spec), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out = run(t, "validate", "--config", cfg)
			if code != 0 || !strings.Contains(out, "VALID") {
				t.Fatalf("validate of completed generated config: %d\n%s", code, out)
			}
			if c[3] == "api" {
				raw, _ := os.ReadFile(cfg)
				live := strings.Replace(string(raw), "dry_run: true", "dry_run: false", 1)
				if err := os.WriteFile(cfg, []byte(live), 0o600); err != nil {
					t.Fatal(err)
				}
				code, out = run(t, "validate", "--config", cfg)
				if code != 1 || !strings.Contains(out, "pay_to") {
					t.Fatalf("placeholder pay_to with dry_run:false must be refused: %d\n%s", code, out)
				}
			}
		})
	}
	if code, _ := run(t, "init", "--out", t.TempDir()); code != 2 {
		t.Fatal("init without --domain must fail")
	}
}

func abiString(s string) string {
	b := make([]byte, 64+((len(s)+31)/32)*32)
	b[31] = 32
	b[63] = byte(len(s))
	copy(b[64:], s)
	return "0x" + hex.EncodeToString(b)
}

// P4.3 --online: name(), version() and decimals() of the asset contract.
func TestValidateOnline(t *testing.T) {
	name := "USDC"
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		res := ""
		switch req.Method {
		case "eth_chainId":
			res = "0x14a34"
		case "eth_call":
			p := string(req.Params[0])
			switch {
			case strings.Contains(p, "06fdde03"):
				res = abiString(name)
			case strings.Contains(p, "54fd4d50"):
				res = abiString("2")
			case strings.Contains(p, "313ce567"):
				res = fmt.Sprintf("0x%064x", 6)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
	defer rpc.Close()
	dir := t.TempDir()
	if code, out := run(t, "init", "--domain", "api.example.com", "--profile", "api", "--out", dir, "--data-dir", filepath.Join(dir, "data")); code != 0 {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(dir, "openapi.json"), []byte(`{"openapi":"3.1.0","info":{"title":"t","version":"1"},"paths":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "agentgate.yaml")
	if code, out := run(t, "validate", "--config", cfg, "--online", "--rpc", rpc.URL); code != 0 {
		t.Fatalf("online validate: %d\n%s", code, out)
	}
	name = "USD Coin" // the mainnet EIP-712 name on a testnet contract
	if code, out := run(t, "validate", "--config", cfg, "--online", "--rpc", rpc.URL); code != 1 || !strings.Contains(out, "USD Coin") {
		t.Fatalf("name mismatch must fail: %d\n%s", code, out)
	}
	if code, out := run(t, "validate", "--config", cfg, "--online", "--rpc", ""); code != 1 || !strings.Contains(out, "--rpc") {
		t.Fatalf("--online without RPC: %d\n%s", code, out)
	}
}

func TestRobotsBlocked(t *testing.T) {
	robots := `User-agent: *
Disallow: /wp-admin/

User-agent: GPTBot
User-agent: CCBot
Disallow: /

User-agent: ClaudeBot
Allow: /
`
	got := strings.Join(robotsBlocked(robots), ",")
	if got != "GPTBot,CCBot" {
		t.Fatalf("blocked: %s", got)
	}
	if got := strings.Join(robotsBlocked("User-agent: *\nDisallow: /\n\nUser-agent: ClaudeBot\nDisallow:\n"), ","); strings.Contains(got, "ClaudeBot") || !strings.Contains(got, "GPTBot") {
		t.Fatalf("wildcard block with an explicit allow: %s", got)
	}
}

func TestFormatAtomic(t *testing.T) {
	for in, want := range map[string]string{"50000": "0.05 USDC", "1000000": "1 USDC", "1234567": "1.234567 USDC", "7": "0.000007 USDC"} {
		if got := formatAtomic(in, 6, "USDC"); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if got := formatAtomic("42", 0, "atomic units"); got != "42 atomic units" {
		t.Error(got)
	}
}

// "No manipulative penalties": blocking AI crawlers is reported, never scored,
// and a docs site is not marked down for having no checkout.
func TestAuditBareDocsSite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: GPTBot\nDisallow: /\n")
		case "/":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body><h1>Docs</h1></body></html>")
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<urlset><url><loc>http://%s/guide</loc></url></urlset>`, r.Host)
		case "/guide":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><body>guide</body></html>")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	r, err := RunAudit(context.Background(), srv.URL, AuditOptions{Profile: "auto", Client: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if r.Detected != ProfileDocs {
		t.Fatalf("detected %s", r.Detected)
	}
	var robotsAI AuditCheck
	for _, c := range r.Checks {
		if c.ID == "robots_ai" {
			robotsAI = c
		}
		if (c.ID == "ucp" || c.ID == "acp" || c.ID == "jsonld_product") && contains(c.Profiles, ProfileDocs) {
			t.Errorf("%s scored for docs", c.ID)
		}
	}
	if robotsAI.Status != StatusInfo || !strings.Contains(robotsAI.Detail, "GPTBot") || robotsAI.Weight != 0 {
		t.Fatalf("robots AI check: %+v", robotsAI)
	}
	// Adding the commerce endpoints changes nothing for the docs score.
	before := r.Scores[ProfileDocs]
	var out bytes.Buffer
	r.Print(&out)
	if !strings.Contains(out.String(), "Honest boundaries") || !strings.Contains(out.String(), "not scored") {
		t.Fatalf("output:\n%s", out.String())
	}
	if before <= 0 || before >= 100 {
		t.Fatalf("docs score %d", before)
	}
	if code, out := run(t, "audit", "--profile", "shop", srv.URL); code != 2 || !strings.Contains(out, "--profile") {
		t.Fatalf("bad profile: %d %s", code, out)
	}
}
