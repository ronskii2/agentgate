package commerce

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/memory"
)

// Layer is the commerce layer of a site (SPEC §5.5): ACP and UCP REST endpoints,
// discovery documents, the ACP feed export, inbound order webhooks, order pages and
// the commerce workers.
type Layer struct {
	site *gateway.Site
	core *Core
}

var cores sync.Map // *gateway.Site -> *Core

// For returns the commerce core of a site (nil when commerce is disabled). Used by
// the MCP server for the ACP MCP binding.
func For(s *gateway.Site) *Core {
	if v, ok := cores.Load(s); ok {
		return v.(*Core)
	}
	return nil
}

func init() {
	gateway.RegisterLayer(newLayer)
	gateway.RegisterCatalogSync(func(ctx context.Context, s *gateway.Site) (int, bool, error) {
		c := For(s)
		if c == nil {
			return 0, false, nil
		}
		n, err := c.SyncCatalog(ctx)
		return n, true, err
	})
}

func newLayer(_ caddy.Context, s *gateway.Site) (gateway.Layer, error) {
	cm := &s.Cfg.Commerce
	if !cm.Enabled {
		return nil, nil
	}
	c, err := NewCore(s)
	if err != nil {
		return nil, fmt.Errorf("site %s: commerce: %w", s.ID, err)
	}
	cores.Store(s, c)
	s.AddWorker(gateway.WorkerStaleLeaseReaper, "commerce", func(ctx context.Context) error {
		err := c.Reconcile(ctx)
		if rerr := c.RetryFailedFulfillments(ctx); err == nil {
			err = rerr
		}
		return err
	})
	s.AddWorker(gateway.WorkerSessionVoucherGC, "commerce", c.ExpireSessions)
	return &Layer{site: s, core: c}, nil
}

// NewCore builds the commerce core of a site.
func NewCore(s *gateway.Site) (*Core, error) {
	cm := &s.Cfg.Commerce
	host := "localhost"
	if len(s.Cfg.Domains) > 0 {
		host = s.Cfg.Domains[0]
	}
	c := &Core{SiteID: s.ID, Cfg: cm, DB: s.DB, Log: s.Log.Named("commerce"), BaseURL: "https://" + host, domains: append([]string(nil), s.Cfg.Domains...)}
	c.Events = c.Enqueue
	c.MCPEnabled = s.Cfg.MCP.Enabled && cm.HasProtocol(ProtoMCP)
	c.X402Digital = s.Cfg.X402.Enabled && c.MCPEnabled
	switch cm.Driver {
	case config.DriverWooCommerce:
		wooBase := strings.TrimRight(cm.WooCommerce.BaseURL, "/")
		wooHost := ""
		wooBypass := ""
		if s.Upstream != nil && sameOriginURL(wooBase, s.Upstream.Base.String()) {
			if s.Cfg.UpstreamFastCGI != "" {
				wooHost = s.Upstream.Host
			}
			wooBypass = s.BypassToken
		}
		c.Backend = &wooBackend{db: s.DB, base: wooBase, host: wooHost, bypassToken: wooBypass,
			keyEnv: cm.WooCommerce.ConsumerKeyEnv, secretEnv: cm.WooCommerce.ConsumerSecretEnv,
			currency: cm.Currency, client: &http.Client{Timeout: 30 * time.Second}, now: time.Now}
	case "webhook":
		c.Backend = &webhookBackend{db: s.DB, orderURL: cm.Webhook.OrderURL, catalogURL: cm.Webhook.CatalogURL, secretEnv: cm.Webhook.SecretEnv,
			client: &http.Client{Timeout: 30 * time.Second}}
	case "digital":
		c.Backend = &digitalBackend{db: s.DB, file: cm.Digital.CatalogFile}
	default: // json_ld
		c.Backend = &jsonldBackend{db: s.DB, currency: cm.Currency, base: c.BaseURL,
			pages: func(ctx context.Context) ([]string, error) {
				rows, err := s.DB.QueryContext(ctx, `SELECT path FROM resources WHERE render_status = 'ok' AND access_policy = 'public' ORDER BY priority DESC, path`)
				if err != nil {
					return nil, err
				}
				defer rows.Close()
				var out []string
				for rows.Next() {
					var p string
					if rows.Scan(&p) == nil {
						out = append(out, p)
					}
				}
				return out, rows.Err()
			},
			fetch: func(ctx context.Context, p string) (*http.Response, error) { return s.Upstream.Get(ctx, p, nil) },
		}
	}
	if cm.Stripe.Enabled && !c.Backend.Stateless() {
		c.Stripe = &Stripe{Base: cm.Stripe.BaseURL, KeyEnv: cm.Stripe.RestrictedKeyEnv, APIVersion: cm.Stripe.APIVersionHeader,
			HTTP: &http.Client{Timeout: 60 * time.Second}, ManualCapture: cm.Stripe.ManualCapture}
	}
	if cm.HasProtocol(ProtoUCP) {
		if p := s.Cfg.Identity.UCPSigningKeyFile; p != "" {
			signer, err := LoadOrCreateSigner(p)
			if err != nil {
				return nil, fmt.Errorf("identity.ucp_signing_key_file: %w", err)
			}
			c.Signer = signer
		}
		auth, err := NewUCPAuth(s.Cfg.Identity.TrustedKeyDirectories, cm.UCP.TrustedPlatformKeys)
		if err != nil {
			return nil, err
		}
		c.UCPAuth = auth
	}
	return c, nil
}

// Name implements gateway.Layer.
func (l *Layer) Name() string { return "commerce" }

// Priority implements gateway.HTTPLayer (access matrix step 3).
func (l *Layer) Priority() int { return gateway.PriorityCommerce }

// Close implements gateway.Layer.
func (l *Layer) Close() { cores.Delete(l.site) }

// Start launches the catalog sync and the outbox dispatcher.
func (l *Layer) Start(ctx context.Context, wg *sync.WaitGroup) {
	c := l.core
	wg.Add(2)
	go func() {
		defer wg.Done()
		gateway.Every(ctx, c.Cfg.CatalogSyncInterval.D(), 3*time.Second, func() {
			if n, err := c.SyncCatalog(ctx); err != nil {
				if ctx.Err() == nil {
					c.Log.Warn("commerce: catalog sync failed", zap.String("driver", c.Backend.Name()), zap.Error(err))
				}
			} else {
				c.Log.Info("commerce: catalog synced", zap.String("driver", c.Backend.Name()), zap.Int("offers", n))
			}
		})
	}()
	go func() {
		defer wg.Done()
		gateway.Every(ctx, 5*time.Second, 2*time.Second, func() {
			if _, err := c.DispatchOutbox(ctx); err != nil && ctx.Err() == nil {
				c.Log.Warn("commerce: outbox dispatch failed", zap.Error(err))
			}
		})
	}()
}

var syncMu sync.Map // site id -> *sync.Mutex

// SyncCatalog pulls the full catalog from the driver and stores it.
func (c *Core) SyncCatalog(ctx context.Context) (int, error) {
	m, _ := syncMu.LoadOrStore(c.SiteID, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	defer memory.Release()
	offers, err := c.Backend.SyncCatalog(ctx)
	if err != nil {
		return 0, err
	}
	n, err := ReplaceOffers(ctx, c.DB, offers)
	if err == nil {
		c.invalidateFeedCache()
	}
	return n, err
}

// base returns the public origin last seen on a commerce request, else
// https://<first domain>.
func (c *Core) base() string {
	if p := c.seenBase.Load(); p != nil {
		return *p
	}
	return c.BaseURL
}

// maybeUpdateBase records the observed public origin only when its host matches a
// configured site domain (or loopback for local test servers) and never downgrades
// an https base to http on an unauthenticated request.
func (c *Core) maybeUpdateBase(raw string) {
	if raw == "" || raw == c.base() {
		return
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return
	}
	h := strings.ToLower(u.Hostname())
	allowed := false
	for _, d := range c.domains {
		if strings.EqualFold(d, h) {
			allowed = true
			break
		}
	}
	isLoopback := h == "127.0.0.1" || h == "localhost" || h == "::1"
	if !allowed && !isLoopback {
		return
	}
	// Never downgrade a configured non-loopback https site to http (e.g. sidecar
	// missing X-Forwarded-Proto or spoofed request).
	if u.Scheme == "http" && !isLoopback {
		return
	}
	b := u.Scheme + "://" + strings.ToLower(u.Host)
	c.seenBase.Store(&b)
}

// Handle routes commerce requests.
func (l *Layer) Handle(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler, rc *gateway.ReqCtx) (bool, error) {
	c := l.core
	p := r.URL.Path
	cm := c.Cfg
	match := func() bool {
		switch {
		case cm.HasProtocol(ProtoACP) && (p == "/.well-known/acp.json" || p == ACPBase || strings.HasPrefix(p, ACPBase+"/") || p == cm.ACP.FeedExportPath):
			return true
		case cm.HasProtocol(ProtoUCP) && (p == "/.well-known/ucp" || p == "/.well-known/jwks.json" || strings.HasPrefix(p, UCPBase+"/")):
			return true
		case p == WooWebhookPath && cm.Driver == config.DriverWooCommerce, p == MerchantWebhookPath && cm.Driver == "webhook":
			return true
		case strings.HasPrefix(p, "/_agentgate/orders/"):
			return true
		}
		return false
	}
	if !match() {
		return false, nil
	}
	c.maybeUpdateBase(rc.BaseURL)
	switch {
	case p == "/.well-known/acp.json":
		rc.Protocol = "acp"
		c.ServeACPDiscovery(w, r)
	case p == cm.ACP.FeedExportPath:
		rc.Protocol = "acp_feed"
		c.ServeFeed(w, r)
	case p == ACPBase || strings.HasPrefix(p, ACPBase+"/"):
		c.ServeACP(w, r, rc)
	case p == "/.well-known/ucp":
		rc.Protocol = "ucp"
		c.ServeUCPProfile(w, r, false)
	case p == "/.well-known/jwks.json":
		rc.Protocol = "ucp"
		c.ServeUCPProfile(w, r, true)
	case strings.HasPrefix(p, UCPBase+"/"):
		c.ServeUCP(w, r, rc)
	case p == WooWebhookPath:
		rc.Protocol = "webhook"
		c.ServeWooWebhook(w, r)
	case p == MerchantWebhookPath:
		rc.Protocol = "webhook"
		c.ServeMerchantWebhook(w, r)
	default:
		c.ServeOrderPage(w, r, strings.TrimPrefix(p, "/_agentgate/orders/"))
	}
	return true, nil
}

// sameOriginURL reports whether two HTTP(S) URLs share the same scheme, hostname
// and effective port so internal sidecar bypass tokens are never sent to external hosts.
func sameOriginURL(a, b string) bool {
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	if ea != nil || eb != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	sa, sb := strings.ToLower(ua.Scheme), strings.ToLower(ub.Scheme)
	if sa != sb {
		return false
	}
	normPort := func(scheme, p string) string {
		if p != "" {
			return p
		}
		if scheme == "https" {
			return "443"
		}
		if scheme == "http" {
			return "80"
		}
		return ""
	}
	return strings.EqualFold(ua.Hostname(), ub.Hostname()) &&
		normPort(sa, ua.Port()) == normPort(sb, ub.Port())
}
