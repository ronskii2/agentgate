// Package e2e runs AgentGate inside a real in-process Caddy instance against mock
// origins. These tests are part of `make test` and `make conformance-offline`: they
// use only loopback sockets.
package e2e

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	"github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/gateway"
	_ "github.com/ronskii2/agentgate/internal/mcpserver"
)

// Gateway is a running AgentGate instance.
type Gateway struct {
	t      *testing.T
	Addr   string // host:port of the sidecar listener
	Host   string // site domain
	Config *config.Config
	App    *gateway.App
	Client *http.Client
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// Start runs AgentGate in sidecar mode (plain HTTP on loopback). siteYAML is the
// YAML of one site without the leading "- "; placeholders {{UPSTREAM}} and
// {{DATA}} are replaced.
func Start(t *testing.T, upstreamURL, siteYAML string) *Gateway {
	t.Helper()
	return StartWith(t, upstreamURL, siteYAML, nil)
}

// StartWith is Start with a hook that runs on the data directory before startup.
func StartWith(t *testing.T, upstreamURL, siteYAML string, prepare func(dataDir string)) *Gateway {
	t.Helper()
	return StartFull(t, upstreamURL, "", siteYAML, prepare)
}

// StartFull is StartWith with extra global YAML lines (e.g. "metrics_listen: ...").
func StartFull(t *testing.T, upstreamURL, globalExtra, siteYAML string, prepare func(dataDir string)) *Gateway {
	t.Helper()
	dir := t.TempDir()
	if prepare != nil {
		prepare(dir)
	}
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	host := "shop.example.test"
	sock := filepath.Join(dir, "admin.sock")
	y := fmt.Sprintf(`global:
  mode: sidecar
  sidecar_listen: %q
  data_dir: %q
  admin_socket: "unix/%s"
%ssites:
  - id: test_site
    domains: [%q]
    upstream: %q
`, addr, dir, sock, indent(globalExtra, "  "), host, upstreamURL)
	for _, line := range strings.Split(strings.ReplaceAll(siteYAML, "{{DATA}}", dir), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		y += "    " + line + "\n"
	}
	os.WriteFile(filepath.Join(dir, "agentgate.yaml"), []byte(y), 0o600)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, y)
	}
	if err := cfg.Validate().Err(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	js, _, err := adapter.Build(cfg)
	if err != nil {
		t.Fatalf("adapt: %v", err)
	}
	if err := caddy.Load(js, true); err != nil {
		t.Fatalf("caddy load: %v", err)
	}
	t.Cleanup(func() {
		caddy.Stop()
	})
	appIface, err := caddy.ActiveContext().App("agentgate")
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{t: t, Addr: addr, Host: host, Config: cfg, App: appIface.(*gateway.App),
		Client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	// Wait for the listener.
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return g
}

func indent(s, prefix string) string {
	var b strings.Builder
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			b.WriteString(prefix + l + "\n")
		}
	}
	return b.String()
}

// Site returns the runtime of the test site.
func (g *Gateway) Site() *gateway.Site { return g.App.Site("test_site") }

// Sync runs a content sync synchronously.
func (g *Gateway) Sync() {
	g.t.Helper()
	if _, err := g.Site().SyncContent(context.Background()); err != nil {
		g.t.Fatalf("sync: %v", err)
	}
}

// Do sends a request to the gateway with the site Host header.
func (g *Gateway) Do(method, target string, hdr map[string]string, body io.Reader) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, "http://"+g.Addr+target, body)
	if err != nil {
		g.t.Fatal(err)
	}
	req.Host = g.Host
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := g.Client.Do(req)
	if err != nil {
		g.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(b)
}

// Get is a GET shortcut.
func (g *Gateway) Get(target string, hdr map[string]string) (*http.Response, string) {
	return g.Do(http.MethodGet, target, hdr, nil)
}
