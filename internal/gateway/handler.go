package gateway

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/botauth"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/content"
	"github.com/ronskii2/agentgate/internal/telemetry"
	"github.com/ronskii2/agentgate/internal/upstream"
)

func init() {
	caddy.RegisterModule(Handler{})
	httpcaddyfile.RegisterHandlerDirective("agentgate_site", parseCaddyfile)
	httpcaddyfile.RegisterDirectiveOrder("agentgate_site", httpcaddyfile.Before, "header")
}

// Handler is the http.handlers.agentgate middleware. It runs in front of the
// origin handlers (reverse_proxy or php_fastcgi) of one site.
type Handler struct {
	SiteID string `json:"site_id"`

	site   *Site
	layers []HTTPLayer
	log    *zap.Logger
}

// Pipeline priorities of the access matrix (SPEC §5.1). Step 1 (header scrubbing)
// and identification run before any layer; the public-web allowlist (step 4) and
// the content layer run after all layers.
const (
	PriorityX402     = 10 // step 2: explicit x402 rules apply to every client
	PriorityCommerce = 20 // step 3: ACP/UCP platform authentication and quotas
	PriorityMCP      = 30 // MCP endpoint (paid tools are checked inside the tool call)
)

// HTTPLayer is a Layer that serves part of the request space. Layers are tried in
// Priority order; rest continues the AgentGate pipeline (remaining layers, the
// content layer, then the origin).
type HTTPLayer interface {
	Layer
	Priority() int
	Handle(w http.ResponseWriter, r *http.Request, rest caddyhttp.Handler, rc *ReqCtx) (handled bool, err error)
}

// ReqCtx carries per-request state across layers.
type ReqCtx struct {
	Site     *Site
	Identity access.Identity
	Start    time.Time
	// Hop is the incoming X-AgentGate-Hop value.
	Hop int
	// BaseURL is the public scheme://host of the request.
	BaseURL string
	// Telemetry fields set by layers.
	Protocol         string
	EstimatedTokens  int
	HTMLBytesSaved   int
	RevenueUSDMicros int64
	ShadowUSDMicros  int64
	ErrorCode        string
	Payer            string
	// BotAuth is the Web Bot Auth verification result (Outcome "none" when unsigned).
	BotAuth botauth.Result
}

// CaddyModule returns module information.
func (Handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.agentgate",
		New: func() caddy.Module { return new(Handler) },
	}
}

// Provision binds the handler to its site runtime.
func (h *Handler) Provision(ctx caddy.Context) error {
	h.log = ctx.Logger()
	appIface, err := ctx.App("agentgate")
	if err != nil {
		return err
	}
	app := appIface.(*App)
	h.site = app.Site(h.SiteID)
	if h.site == nil {
		return fmt.Errorf("agentgate: unknown site %q", h.SiteID)
	}
	for _, l := range h.site.Layers {
		if hl, ok := l.(HTTPLayer); ok {
			h.layers = append(h.layers, hl)
		}
	}
	sort.SliceStable(h.layers, func(i, j int) bool { return h.layers[i].Priority() < h.layers[j].Priority() })
	return nil
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	s := h.site
	// Loop breaker (SPEC §3.2): read the hop counter before scrubbing.
	hop, _ := strconv.Atoi(strings.TrimSpace(r.Header.Get(upstream.HeaderHop)))
	if hop >= upstream.MaxHop {
		genuine := strings.Contains(strings.ToLower(r.Header.Get("Via")), "agentgate") ||
			(s.BypassToken != "" && r.Header.Get(upstream.HeaderBypass) == s.BypassToken)
		if genuine {
			s.Log.Error("proxy loop detected: AgentGate received its own upstream request back",
				zap.Int("hop", hop), zap.String("path", r.URL.Path), zap.String("host", r.Host),
				zap.String("fix", loopFix(s)))
		} else {
			s.Log.Warn("request rejected by loop breaker: client sent X-AgentGate-Hop >= max without AgentGate Via/bypass",
				zap.Int("hop", hop), zap.String("path", r.URL.Path), zap.String("host", r.Host))
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusLoopDetected)
		fmt.Fprintln(w, "508 Loop Detected: the origin routed AgentGate's upstream request back to AgentGate. See the AgentGate log for the fix.")
		return nil
	}
	// Step 1 of the access matrix: drop every client-supplied X-AgentGate-* header.
	for k := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-agentgate-") {
			delete(r.Header, k)
		}
	}
	// Tag the request for the origin.
	upstream.Tag(r.Header, hop+1, s.BypassToken)

	rc := &ReqCtx{Site: s, Start: time.Now(), Hop: hop, BaseURL: baseURL(r)}
	rc.Identity = s.Ident.Identify(r.Context(), r.UserAgent(), clientIP(r))
	// Step 5 of the access matrix: Web Bot Auth (identity only; it never bypasses
	// an x402 rule).
	if s.BotAuth != nil {
		scheme := "http"
		if strings.HasPrefix(rc.BaseURL, "https://") {
			scheme = "https"
		}
		res := s.BotAuth.Verify(r.Context(), r, scheme)
		rc.BotAuth = res
		if res.Outcome == botauth.Verified {
			rc.Identity.Class = access.ClassAI
			rc.Identity.Tier = access.TierWebBotAuth
			rc.Identity.AgentID = res.Identity
		}
	}

	rec := &statusRecorder{ResponseWriter: w, status: 0}
	err := h.pipeline(0)(rec, r, next, rc)
	h.record(r, rec, rc)
	return err
}

type stage func(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, rc *ReqCtx) error

func (h *Handler) pipeline(i int) stage {
	return func(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, rc *ReqCtx) error {
		for ; i < len(h.layers); i++ {
			l := h.layers[i]
			restIdx := i + 1
			rest := caddyhttp.HandlerFunc(func(w2 http.ResponseWriter, r2 *http.Request) error {
				return h.pipeline(restIdx)(w2, r2, next, rc)
			})
			handled, err := l.Handle(w, r, rest, rc)
			if handled || err != nil {
				return err
			}
		}
		return h.serveContent(w, r, next, rc)
	}
}

// serveContent implements the content layer (SPEC §5.2) and the public-web
// allowlist (SPEC §5.1.4), then hands the request to the origin.
func (h *Handler) serveContent(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, rc *ReqCtx) error {
	s := h.site
	cs := s.Content
	isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
	if s.Cfg.Content.Enabled && isRead {
		p := NormalizePath(r.URL.Path)
		switch {
		case content.IsLLMSPath(p):
			rc.Protocol = "llms"
			cs.ServeLLMS(w, r, rc.BaseURL)
			return nil
		case strings.HasSuffix(p, ".md"):
			if target := cs.ResolveMirror(p); target != "" {
				return h.writeMD(w, r, rc, target, content.VariantMirror)
			}
			// Not ours (for example a real /CHANGELOG.md): pass through untouched.
		case r.URL.Query().Get("_format") == "md" && cs.Indexed(p):
			return h.writeMD(w, r, rc, p, content.VariantMirror)
		case content.PrefersMarkdown(r.Header.Get("Accept")) && cs.Indexed(p):
			return h.writeMD(w, r, rc, p, content.VariantNegotiated)
		}
	}
	if rc.Identity.Class == access.ClassPreview && access.IsPublicWebResource(r) {
		if !s.Ident.Preview.Allow(rc.Identity.IP) {
			rc.ErrorCode = "preview_rate_limited"
			w.Header().Set("Retry-After", "60")
			http.Error(w, "429 Too Many Requests", http.StatusTooManyRequests)
			return nil
		}
	}
	if s.Cfg.Content.Enabled && isRead && cs.Indexed(NormalizePath(r.URL.Path)) {
		addVaryAccept(w.Header())
		if s.Global.Mode == config.ModeFrontProxy {
			w.Header().Add("Link", fmt.Sprintf("<%s>; rel=\"alternate\"; type=\"text/markdown\"", content.MirrorPath(NormalizePath(r.URL.Path))))
		}
	}
	if rc.Protocol == "" {
		rc.Protocol = "html_pass"
	}
	return next.ServeHTTP(w, r)
}

func (h *Handler) writeMD(w http.ResponseWriter, r *http.Request, rc *ReqCtx, path string, v content.Variant) error {
	res, err := h.site.Content.Get(r.Context(), path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return nil
	}
	livePolicy := h.site.pathPolicy(res.Path)
	if res.Policy == "excluded" || livePolicy == "excluded" {
		http.Error(w, "not found", http.StatusNotFound)
		return nil
	}
	// Defense in depth: never serve an x402-protected Markdown mirror unless the
	// x402 layer already verified/authorized (or dry-ran) this request.
	if (res.Policy == "x402" || livePolicy == "x402") && rc.Protocol != "x402" {
		rc.ErrorCode = "payment_required"
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "payment required", http.StatusPaymentRequired)
		return nil
	}
	if livePolicy == "x402" {
		res.Policy = "x402"
	}
	rc.Protocol = "markdown"
	rc.EstimatedTokens = res.Tokens
	if res.HTMLBytes > res.MDBytes {
		rc.HTMLBytesSaved = res.HTMLBytes - res.MDBytes
	}
	h.site.Content.WriteMarkdown(w, r, res, v)
	return nil
}

func (h *Handler) record(r *http.Request, rec *statusRecorder, rc *ReqCtx) {
	// Ordinary human page views are not agent traffic.
	if rc.Protocol == "html_pass" && rc.Identity.Class == access.ClassHuman {
		return
	}
	agent := rc.Identity.AgentID
	if agent == "" {
		agent = "unknown"
	}
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	rc.Site.Telemetry.Record(telemetry.Event{
		AgentID: agent, AuthTier: string(rc.Identity.Tier), Protocol: rc.Protocol, Method: r.Method,
		Path: r.URL.Path, StatusCode: status, BytesSent: rec.bytes, EstimatedTokens: rc.EstimatedTokens,
		HTMLBytesSaved: rc.HTMLBytesSaved, RevenueUSDMicros: rc.RevenueUSDMicros, ShadowUSDMicros: rc.ShadowUSDMicros,
		ErrorCode: rc.ErrorCode, LatencyUS: time.Since(rc.Start).Microseconds(),
	})
}

func loopFix(s *Site) string {
	if s.Global.Mode == config.ModeSidecar {
		return "the web server must not route requests carrying X-AgentGate-Internal-Bypass (Apache/LiteSpeed) or arriving on the dedicated 127.0.0.1:8089 listener (Nginx) to " +
			s.Global.SidecarListen + "; regenerate the snippet with `agentgate init --mode sidecar` and point sites[].upstream at the dedicated listener"
	}
	return "sites[].upstream must point at the origin application, not at a server that forwards back to AgentGate"
}

func clientIP(r *http.Request) netip.Addr {
	if v, ok := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string); ok && v != "" {
		if a, err := netip.ParseAddr(v); err == nil {
			return a.Unmap()
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, _ := netip.ParseAddr(host)
	return a.Unmap()
}

func baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if trusted, _ := caddyhttp.GetVar(r.Context(), caddyhttp.TrustedProxyVarKey).(bool); trusted {
		if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
			scheme = p
		}
	}
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	} else {
		host = strings.TrimSuffix(host, ":80")
	}
	return scheme + "://" + host
}

// ClientIP is exported for layers.
func ClientIP(r *http.Request) netip.Addr { return clientIP(r) }

func addVaryAccept(h http.Header) {
	for _, v := range h.Values("Vary") {
		for _, tok := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(tok), "accept") {
				return
			}
		}
	}
	h.Add("Vary", "Accept")
}

// statusRecorder captures the status code and byte count while preserving
// streaming (Flush) and connection hijacking.
type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var m Handler
	err := m.UnmarshalCaddyfile(h.Dispenser)
	return &m, err
}

// UnmarshalCaddyfile parses `agentgate_site <site_id>`.
func (h *Handler) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next()
	if !d.NextArg() {
		return d.ArgErr()
	}
	h.SiteID = d.Val()
	if d.NextArg() {
		return d.ArgErr()
	}
	return nil
}

var (
	_ caddy.Provisioner           = (*Handler)(nil)
	_ caddyhttp.MiddlewareHandler = (*Handler)(nil)
	_ caddyfile.Unmarshaler       = (*Handler)(nil)
)
