package gateway

import (
	"context"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/botauth"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/content"
	"github.com/ronskii2/agentgate/internal/memory"
	"github.com/ronskii2/agentgate/internal/store"
	"github.com/ronskii2/agentgate/internal/telemetry"
	"github.com/ronskii2/agentgate/internal/upstream"
)

// Site is the runtime state of one configured site.
type Site struct {
	ID     string
	Cfg    *config.Site
	Global *config.Global
	DB     *store.DB
	Log    *zap.Logger

	Upstream    *upstream.Client
	BypassToken string
	Content     *content.Service
	Syncer      *content.Syncer
	Ident       *access.Identifier
	BotAuth     *botauth.Verifier // nil unless identity.verify_web_bot_auth
	Telemetry   *telemetry.Recorder
	Layers      []Layer

	workers workerSet

	syncMu sync.Mutex
}

// Layer is an optional protocol layer (x402, MCP, ACP, UCP) plugged into a site.
type Layer interface {
	// Name identifies the layer in logs.
	Name() string
	// Start launches the layer's background workers; they must stop when ctx ends.
	Start(ctx context.Context, wg *sync.WaitGroup)
	// Close releases resources.
	Close()
}

// LayerFactory builds a layer for a site; registered by protocol packages.
type LayerFactory func(ctx caddy.Context, s *Site) (Layer, error)

var layerFactories []LayerFactory

// RegisterLayer registers a layer factory. Called from init functions.
func RegisterLayer(f LayerFactory) { layerFactories = append(layerFactories, f) }

func newSite(ctx caddy.Context, log *zap.Logger, g *config.Global, sc *config.Site, mgr *store.Manager) (*Site, error) {
	db, err := mgr.Get(context.Background(), sc.ID)
	if err != nil {
		return nil, err
	}
	s := &Site{ID: sc.ID, Cfg: sc, Global: g, DB: db, Log: log}
	if g.Mode == config.ModeSidecar {
		s.BypassToken = upstream.ReadBypassToken(g.InternalBypassTokenFile)
	}
	base := sc.Upstream
	if sc.UpstreamFastCGI != "" {
		_, port, _ := net.SplitHostPort(adapter.DefaultInternalListen)
		base = "http://127.0.0.1:" + port
	}
	host := ""
	if len(sc.Domains) > 0 {
		host = sc.Domains[0]
	}
	s.Upstream, err = upstream.New(base, host, s.BypassToken, 30*time.Second)
	if err != nil {
		return nil, err
	}
	s.Content = content.NewService(db, sc.Content.MaxFullBytes, sc.Content.Title, sc.Content.Description)
	s.Content.Policy = s.PathPolicy
	_ = s.Content.Reload(context.Background())
	s.Syncer = &content.Syncer{
		DB: db, Upstream: s.Upstream, Domains: sc.Domains, SitemapURL: sc.Content.SitemapURL,
		MaxPages: sc.Content.MaxPages, Policy: s.PathPolicy, Log: log,
	}
	s.Ident = access.NewIdentifier(access.Options{
		VerifySearchRDNS: sc.Identity.VerifySearchRDNS,
		PreviewPerMinute: sc.Identity.PreviewBotRate,
	})
	if sc.Identity.VerifyWebBotAuth {
		s.BotAuth, err = botauth.New(sc.Identity.TrustedKeyDirectories, sc.Identity.TrustedKeys)
		if err != nil {
			return nil, err
		}
	}
	s.Telemetry = telemetry.NewRecorder(db, log)
	s.registerCoreWorkers()
	for _, f := range layerFactories {
		l, err := f(ctx, s)
		if err != nil {
			return nil, err
		}
		if l != nil {
			s.Layers = append(s.Layers, l)
		}
	}
	return s, nil
}

// NormalizePath cleans a URL path for rule matching: collapses duplicate slashes
// and resolves "." / ".." segments while preserving a single trailing slash on
// non-root paths.
func NormalizePath(p string) string {
	if p == "" {
		return "/"
	}
	hadSlash := strings.HasSuffix(p, "/")
	c := path.Clean("/" + p)
	if hadSlash && c != "/" {
		return c + "/"
	}
	return c
}

// PathPolicy classifies a page path against the site's active exclude and x402 rules.
func (s *Site) PathPolicy(p string) string { return s.pathPolicy(p) }

// pathPolicy classifies a page path for the content index.
func (s *Site) pathPolicy(p string) string {
	clean := NormalizePath(p)
	trimmed := strings.TrimSuffix(clean, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	cands := []string{clean}
	if trimmed != clean {
		cands = append(cands, trimmed)
	}
	for _, pat := range s.Cfg.Content.ExcludePaths {
		for _, c := range cands {
			if GlobMatch(pat, c) {
				return "excluded"
			}
		}
	}
	if s.Cfg.X402.Enabled {
		for _, r := range s.Cfg.X402.Rules {
			if r.MatchPath == "" {
				continue
			}
			for _, c := range cands {
				if GlobMatch(r.MatchPath, c) {
					return "x402"
				}
			}
		}
	}
	return "public"
}

// GlobMatch matches a path against a pattern where "*" matches any sequence of
// characters, including "/". A pattern without "*" must match exactly.
func GlobMatch(pattern, p string) bool {
	if !strings.Contains(pattern, "*") {
		return pattern == p
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(p, parts[0]) {
		return false
	}
	p = p[len(parts[0]):]
	for i := 1; i < len(parts); i++ {
		part := parts[i]
		if i == len(parts)-1 {
			return strings.HasSuffix(p, part)
		}
		idx := strings.Index(p, part)
		if idx < 0 {
			return false
		}
		p = p[idx+len(part):]
	}
	return true
}

// SyncContent runs one content sync and reloads the serving index.
func (s *Site) SyncContent(ctx context.Context) (content.SyncResult, error) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	res, err := s.Syncer.Run(ctx)
	s.Content.Reload(ctx)
	memory.Release()
	return res, err
}

func (s *Site) startWorkers(ctx context.Context, wg *sync.WaitGroup) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.Telemetry.Run(ctx, s.Cfg.Telemetry.RetentionDays)
	}()
	if s.Cfg.Content.Enabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			every(ctx, s.Cfg.Content.DocsSyncInterval.D(), 5*time.Second, func() {
				res, err := s.SyncContent(ctx)
				if err != nil && ctx.Err() == nil {
					s.Log.Warn("content sync failed", zap.Error(err))
					return
				}
				s.Log.Info("content sync done", zap.Int("seen", res.Seen), zap.Int("updated", res.Updated),
					zap.Int("unchanged", res.Unchanged), zap.Int("removed", res.Removed), zap.Int("csr_shells", res.CSR), zap.Int("errors", res.Errors))
			})
		}()
	}
	for _, l := range s.Layers {
		l.Start(ctx, wg)
	}
	// SPEC §5.6: system workers run immediately at start and then every 60 s.
	wg.Add(1)
	go func() {
		defer wg.Done()
		every(ctx, WorkerInterval, 0, func() { s.RunWorkers(ctx) })
	}()
}

func (s *Site) close() {
	for _, l := range s.Layers {
		l.Close()
	}
	s.Telemetry.Flush()
}

// every runs fn after initialDelay and then every interval until ctx ends.
func every(ctx context.Context, interval, initialDelay time.Duration, fn func()) {
	t := time.NewTimer(initialDelay)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn()
			t.Reset(interval)
		}
	}
}

// Every is exported for protocol layers.
func Every(ctx context.Context, interval, initialDelay time.Duration, fn func()) {
	every(ctx, interval, initialDelay, fn)
}
