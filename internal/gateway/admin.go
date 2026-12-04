package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// The "admin.api.agentgate" module adds AgentGate endpoints to Caddy's admin API
// (global.admin_socket). `agentgate sync` uses them so that a sync runs inside the
// serving process, which owns the SQLite handles and the in-memory indexes.

func init() {
	caddy.RegisterModule(adminAPI{})
}

// CatalogSyncFunc syncs the catalog of a site and returns the number of offers.
// ok is false when the site has no catalog (commerce disabled).
type CatalogSyncFunc func(ctx context.Context, s *Site) (offers int, ok bool, err error)

var (
	catalogSyncMu sync.Mutex
	catalogSyncs  []CatalogSyncFunc
)

// RegisterCatalogSync registers the catalog sync of a protocol package.
func RegisterCatalogSync(f CatalogSyncFunc) {
	catalogSyncMu.Lock()
	catalogSyncs = append(catalogSyncs, f)
	catalogSyncMu.Unlock()
}

// SyncRequest is the body of POST /agentgate/sync.
type SyncRequest struct {
	Site    string `json:"site,omitempty"` // empty: every site
	Content bool   `json:"content"`
	Catalog bool   `json:"catalog"`
}

// SyncResult reports one site.
type SyncResult struct {
	Site    string        `json:"site"`
	Content *ContentStats `json:"content,omitempty"`
	Offers  *int          `json:"offers,omitempty"`
	Notes   []string      `json:"notes,omitempty"`
	Errors  []string      `json:"errors,omitempty"`
	Seconds float64       `json:"seconds"`
}

// ContentStats summarizes a content sync.
type ContentStats struct {
	Seen, Updated, Unchanged, Removed, CSRShells, Errors int
}

type adminAPI struct{}

func (adminAPI) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "admin.api.agentgate", New: func() caddy.Module { return new(adminAPI) }}
}

func (adminAPI) Routes() []caddy.AdminRoute {
	return []caddy.AdminRoute{
		{Pattern: "/agentgate/sync", Handler: caddy.AdminHandlerFunc(handleSync)},
		{Pattern: "/agentgate/sites", Handler: caddy.AdminHandlerFunc(handleSites)},
	}
}

func activeApp() (*App, error) {
	ctx := caddy.ActiveContext()
	if ctx.Context == nil {
		return nil, fmt.Errorf("no active configuration")
	}
	a, err := ctx.App("agentgate")
	if err != nil {
		return nil, err
	}
	return a.(*App), nil
}

func handleSites(w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodGet {
		return caddy.APIError{HTTPStatus: http.StatusMethodNotAllowed, Err: fmt.Errorf("method not allowed")}
	}
	a, err := activeApp()
	if err != nil {
		return caddy.APIError{HTTPStatus: http.StatusServiceUnavailable, Err: err}
	}
	ids := make([]string, 0, len(a.sites))
	for id := range a.sites {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]any{"sites": ids})
}

func handleSync(w http.ResponseWriter, r *http.Request) error {
	if r.Method != http.MethodPost {
		return caddy.APIError{HTTPStatus: http.StatusMethodNotAllowed, Err: fmt.Errorf("method not allowed")}
	}
	var req SyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		return caddy.APIError{HTTPStatus: http.StatusBadRequest, Err: fmt.Errorf("invalid body: %w", err)}
	}
	a, err := activeApp()
	if err != nil {
		return caddy.APIError{HTTPStatus: http.StatusServiceUnavailable, Err: err}
	}
	var sites []*Site
	if req.Site != "" {
		s := a.Site(req.Site)
		if s == nil {
			return caddy.APIError{HTTPStatus: http.StatusNotFound, Err: fmt.Errorf("unknown site %q", req.Site)}
		}
		sites = []*Site{s}
	} else {
		for _, s := range a.sites {
			sites = append(sites, s)
		}
		sort.Slice(sites, func(i, j int) bool { return sites[i].ID < sites[j].ID })
	}
	out := make([]SyncResult, 0, len(sites))
	for _, s := range sites {
		out = append(out, a.syncSite(r.Context(), s, req))
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]any{"results": out})
}

func (a *App) syncSite(ctx context.Context, s *Site, req SyncRequest) SyncResult {
	start := time.Now()
	res := SyncResult{Site: s.ID}
	if req.Content {
		if !s.Cfg.Content.Enabled {
			res.Notes = append(res.Notes, "content: skipped (content layer disabled)")
		} else {
			cr, err := s.SyncContent(ctx)
			res.Content = &ContentStats{Seen: cr.Seen, Updated: cr.Updated, Unchanged: cr.Unchanged, Removed: cr.Removed, CSRShells: cr.CSR, Errors: cr.Errors}
			if err != nil {
				res.Errors = append(res.Errors, "content: "+err.Error())
			}
		}
	}
	if req.Catalog {
		catalogSyncMu.Lock()
		fns := append([]CatalogSyncFunc(nil), catalogSyncs...)
		catalogSyncMu.Unlock()
		for _, f := range fns {
			n, ok, err := f(ctx, s)
			if !ok {
				continue
			}
			res.Offers = &n
			if err != nil {
				res.Errors = append(res.Errors, "catalog: "+err.Error())
			}
		}
		if res.Offers == nil {
			res.Notes = append(res.Notes, "catalog: skipped (commerce disabled)")
		}
	}
	res.Seconds = time.Since(start).Seconds()
	return res
}

var _ caddy.AdminRouter = adminAPI{}
