// Package gateway contains the Caddy modules that make up AgentGate: the
// "agentgate" app (process-wide state, background workers) and the
// "http.handlers.agentgate" middleware that serves the agent-facing interfaces.
package gateway

import (
	"context"
	"fmt"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/store"
)

func init() {
	caddy.RegisterModule(App{})
}

// App is the "agentgate" Caddy app. It owns the per-site runtimes.
type App struct {
	Config *config.Config `json:"config"`

	ctx    caddy.Context
	log    *zap.Logger
	sites  map[string]*Site
	cancel context.CancelFunc
	wg     *sync.WaitGroup
}

// CaddyModule returns module information.
func (App) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "agentgate",
		New: func() caddy.Module { return new(App) },
	}
}

// stores are shared across config reloads: a reload creates a new App, but the
// SQLite handles stay open.
var (
	storesMu sync.Mutex
	stores   = map[string]*store.Manager{}
)

func storeManager(dataDir string) *store.Manager {
	storesMu.Lock()
	defer storesMu.Unlock()
	m, ok := stores[dataDir]
	if !ok {
		m = store.NewManager(dataDir)
		stores[dataDir] = m
	}
	return m
}

// Provision builds every site runtime.
func (a *App) Provision(ctx caddy.Context) error {
	a.ctx = ctx
	a.log = ctx.Logger()
	if a.Config == nil {
		return fmt.Errorf("agentgate: missing config")
	}
	a.Config.ApplyDefaults()
	if err := a.Config.Validate().Err(); err != nil {
		return err
	}
	mgr := storeManager(a.Config.Global.DataDir)
	a.wg = &sync.WaitGroup{}
	a.sites = map[string]*Site{}
	for i := range a.Config.Sites {
		sc := &a.Config.Sites[i]
		s, err := newSite(ctx, a.log.With(zap.String("site", sc.ID)), &a.Config.Global, sc, mgr)
		if err != nil {
			return fmt.Errorf("site %s: %w", sc.ID, err)
		}
		a.sites[sc.ID] = s
	}
	return registerMetrics(ctx, a)
}

// Start launches background workers.
func (a *App) Start() error {
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	for _, s := range a.sites {
		s.startWorkers(ctx, a.wg)
	}
	a.log.Info("agentgate started", zap.Int("sites", len(a.sites)), zap.String("mode", a.Config.Global.Mode))
	return nil
}

// Stop stops background workers. Databases stay open for the next config.
func (a *App) Stop() error {
	if a.cancel != nil {
		a.cancel()
	}
	a.wg.Wait()
	for _, s := range a.sites {
		s.close()
	}
	return nil
}

// Site returns a site runtime by id.
func (a *App) Site(id string) *Site { return a.sites[id] }

var (
	_ caddy.App         = (*App)(nil)
	_ caddy.Provisioner = (*App)(nil)
)
