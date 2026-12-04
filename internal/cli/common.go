package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/store"
)

// loadConfig finds, parses and defaults the configuration.
func loadConfig(explicit string) (*config.Config, string, error) {
	path, err := FindConfig(explicit)
	if err != nil {
		return nil, "", err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, path, err
	}
	cfg.ApplyDefaults()
	return cfg, path, nil
}

// selectSites returns the configured sites, or the one named by id.
func selectSites(cfg *config.Config, id string) ([]*config.Site, error) {
	var out []*config.Site
	for i := range cfg.Sites {
		if id == "" || cfg.Sites[i].ID == id {
			out = append(out, &cfg.Sites[i])
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("unknown site %q", id)
	}
	return out, nil
}

// openSiteDB opens an existing site database. It never creates one: a missing file
// means the gateway has not run for this site yet.
func openSiteDB(ctx context.Context, cfg *config.Config, siteID string) (*store.DB, error) {
	path := store.NewManager(cfg.Global.DataDir).PathFor(siteID)
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("site %s: no database at %s (has agentgate run with this config?)", siteID, path)
	}
	return store.Open(ctx, path, siteID)
}

// adminEndpoint returns an HTTP client and base URL for Caddy's admin API
// (global.admin_socket, default localhost:2019).
func adminEndpoint(cfg *config.Config) (*http.Client, string) {
	addr := cfg.Global.AdminSocket
	if addr == "" {
		addr = "localhost:2019"
	}
	if p, ok := strings.CutPrefix(addr, "unix/"); ok {
		// Strip optional Caddy socket permission suffix (e.g. unix//run/agentgate.sock|0600).
		if i := strings.IndexByte(p, '|'); i >= 0 {
			p = p[:i]
		}
		tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p)
		}}
		return &http.Client{Transport: tr, Timeout: 30 * time.Minute}, "http://localhost"
	}
	return &http.Client{Timeout: 30 * time.Minute}, "http://" + strings.TrimPrefix(addr, "tcp/")
}
