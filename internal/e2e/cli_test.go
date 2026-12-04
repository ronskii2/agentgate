package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ronskii2/agentgate/internal/cli"
	"github.com/ronskii2/agentgate/internal/store"
)

func runCLI(t *testing.T, args ...string) (int, string) {
	t.Helper()
	cmd, ok := cli.Lookup(args[0])
	if !ok {
		t.Fatalf("no command %s", args[0])
	}
	var buf bytes.Buffer
	code := cmd.Run(args[1:], &buf)
	return code, buf.String()
}

func cfgPath(g *Gateway) string { return filepath.Join(g.Config.Global.DataDir, "agentgate.yaml") }

// P4.1: audit a real AgentGate deployment (json_ld store with content, ACP, UCP, MCP).
func TestCLIAuditAgainstGateway(t *testing.T) {
	g := startJSONLDShop(t, "mcp:\n  enabled: true\n  path: \"/mcp\"")
	_, port, _ := net.SplitHostPort(g.Addr)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, g.Addr)
	}}}
	r, err := cli.RunAudit(context.Background(), "http://"+g.Host+":"+port+"/", cli.AuditOptions{Profile: "auto", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	status := map[string]string{}
	for _, c := range r.Checks {
		status[c.ID] = c.Status
	}
	for id, want := range map[string]string{"llms_txt": "pass", "markdown": "pass", "sitemap": "pass", "jsonld_product": "pass",
		"ucp": "pass", "acp": "pass", "mcp": "pass", "https": "fail", "x402": "skip", "robots_ai": "info"} {
		if status[id] != want {
			t.Errorf("check %s = %s, want %s (%+v)", id, status[id], want, r.Checks)
		}
	}
	if r.Detected != cli.ProfileStore || r.Profile != cli.ProfileStore || r.Scores[cli.ProfileStore] < 80 {
		t.Fatalf("profile %s/%s scores %v", r.Detected, r.Profile, r.Scores)
	}
	var out bytes.Buffer
	r.Print(&out)
	for _, want := range []string{"Honest boundaries", "Google Merchant Center", "imitates Chrome", "n/a for store, not scored", "agentgate init --domain"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("audit output lacks %q:\n%s", want, out.String())
		}
	}
	// Profiles score only what applies to them: the docs profile does not need a
	// checkout, the store profile does not need an OpenAPI file.
	for _, c := range r.Checks {
		if c.ID == "ucp" && contains(c.Profiles, cli.ProfileDocs) {
			t.Error("UCP must not be scored for the docs profile")
		}
		if c.ID == "openapi" && contains(c.Profiles, cli.ProfileStore) {
			t.Error("OpenAPI must not be scored for the store profile")
		}
	}
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// P4.4: sync through the admin API of the running gateway, then push the catalog
// to an agent-hosted ACP Feed API.
func TestCLISyncAndFeedPush(t *testing.T) {
	g := startJSONLDShop(t, "")
	code, out := runCLI(t, "sync", "--config", cfgPath(g))
	if code != 0 || !strings.Contains(out, "catalog: 1 offer(s)") || !strings.Contains(out, "content: ") {
		t.Fatalf("sync: %d\n%s", code, out)
	}
	var got struct {
		Products []map[string]any `json:"products"`
	}
	feed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer agent-feed-token" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /feeds":
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":"feed_1","target_country":"US"}`))
		case "PATCH /feeds/feed_1/products":
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(`{"id":"feed_1","accepted":true}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer feed.Close()
	old := cli.FeedPushClient
	cli.FeedPushClient = feed.Client
	defer func() { cli.FeedPushClient = old }()
	t.Setenv("AGENT_FEED_TOKEN", "agent-feed-token")
	code, out = runCLI(t, "sync", "--config", cfgPath(g), "--content=false", "--catalog=false", "--acp-feed-push", feed.URL,
		"--feed-token-env", "AGENT_FEED_TOKEN", "--target-country", "US")
	if code != 0 || !strings.Contains(out, "created feed feed_1") || !strings.Contains(out, "pushed 1 product(s)") {
		t.Fatalf("feed push: %d\n%s", code, out)
	}
	if len(got.Products) != 1 {
		t.Fatalf("pushed products: %v", got.Products)
	}
	validateProto(t, "acp-feed.json#/$defs/Product", got.Products[0])
	// Without a running gateway the command says so.
	code, out = runCLI(t, "sync", "--config", writeConfigCopy(t, g, "unix/"+filepath.Join(t.TempDir(), "none.sock")))
	if code == 0 || !strings.Contains(out, "is agentgate running") {
		t.Fatalf("sync without a gateway: %d %s", code, out)
	}
}

// writeConfigCopy writes the gateway's config with another admin socket.
func writeConfigCopy(t *testing.T, g *Gateway, admin string) string {
	t.Helper()
	raw, err := osReadFile(cfgPath(g))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "admin_socket:") {
			l = "  admin_socket: \"" + admin + "\""
		}
		lines = append(lines, l)
	}
	p := filepath.Join(t.TempDir(), "agentgate.yaml")
	if err := osWriteFile(p, []byte(strings.Join(lines, "\n"))); err != nil {
		t.Fatal(err)
	}
	return p
}

// P4.5 and P4.6: refunds ledger and the top monitor over a live site database.
func TestCLIRefundsAndTop(t *testing.T) {
	g := startJSONLDShop(t, "")
	db := g.Site().DB
	now := store.Now()
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, payer := range []string{"0x1111111111111111111111111111111111111111", "0x2222222222222222222222222222222222222222"} {
		mustExec(`INSERT INTO payment_receipts (network, asset, payer_address, client_nonce, pay_to, amount_atomic, state, route_target, lease_expires_at, created_at, updated_at)
			VALUES ('eip155:84532', '0x036cbd53842c5426634e7929541ec2318f3dcf7e', ?, ?, '0x3333333333333333333333333333333333333333', '50000', 'settled', '/api/v1/report', 0, ?, ?)`,
			payer, "0x"+strings.Repeat(string(rune('a'+i)), 64), now, now)
		mustExec(`INSERT INTO refund_ledger (receipt_id, network, asset, payer_address, amount_atomic, original_tx, reason, created_at)
			VALUES (last_insert_rowid(), 'eip155:84532', '0x036cbd53842c5426634e7929541ec2318f3dcf7e', ?, '50000', '0xabc', 'client_requested_refund', ?)`, payer, now)
	}
	code, out := runCLI(t, "refunds", "list", "--config", cfgPath(g))
	if code != 0 || !strings.Contains(out, "0.05 USDC") || strings.Count(out, "client_requested_refund") != 2 {
		t.Fatalf("list: %d\n%s", code, out)
	}
	tx := "0x" + strings.Repeat("ab", 32)
	if code, out = runCLI(t, "refunds", "mark", "1", "--tx", "0x123", "--config", cfgPath(g)); code != 2 {
		t.Fatalf("bad tx accepted: %d %s", code, out)
	}
	if code, out = runCLI(t, "refunds", "mark", "1", "--tx", tx, "--config", cfgPath(g)); code != 0 {
		t.Fatalf("mark: %d %s", code, out)
	}
	if code, out = runCLI(t, "refunds", "mark", "1", "--tx", tx, "--config", cfgPath(g)); code != 1 || !strings.Contains(out, "already refunded_manually") {
		t.Fatalf("second mark: %d %s", code, out)
	}
	code, out = runCLI(t, "refunds", "list", "--status", "all", "--json", "--config", cfgPath(g))
	var entries []cli.RefundEntry
	if code != 0 || json.Unmarshal([]byte(out), &entries) != nil || len(entries) != 2 || entries[0].Status != "refunded_manually" ||
		entries[0].RefundTx != tx || entries[1].Status != "refund_due" {
		t.Fatalf("json list: %d %s", code, out)
	}

	for i := 0; i < 30; i++ {
		agent, tier, proto := "gptbot", "search_verified", "markdown"
		if i%3 == 0 {
			agent, tier, proto = "0xpayer", "x402", "x402"
		}
		mustExec(`INSERT INTO agent_events (ts, agent_id, auth_tier, protocol, method, path, status_code, bytes_sent, estimated_tokens, html_bytes_saved, revenue_usd_micros, latency_us)
			VALUES (?, ?, ?, ?, 'GET', ?, 200, 1000, 250, 4000, ?, ?)`, time.Now().Unix()-int64(i), agent, tier, proto, "/docs/page-"+string(rune('a'+i%5)), map[bool]int{true: 50000, false: 0}[proto == "x402"], 1000+i*10)
	}
	code, out = runCLI(t, "top", "--once", "--config", cfgPath(g))
	for _, want := range []string{"requests 30", "agents 2", "tokens served 7500", "x402 revenue $0.5000", "gptbot", "0xpayer", "/docs/page-a"} {
		if !strings.Contains(out, want) {
			t.Errorf("top lacks %q:\n%s", want, out)
		}
	}
	if code != 0 {
		t.Fatalf("top: %d", code)
	}
}

var (
	osReadFile  = func(p string) ([]byte, error) { return os.ReadFile(p) }
	osWriteFile = func(p string, b []byte) error { return os.WriteFile(p, b, 0o600) }
)
