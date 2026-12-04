package pay402

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/gateway"
)

// RefundPath is the client-initiated refund endpoint (SPEC §5.3 settle_first step 4).
const RefundPath = "/_agentgate/x402/request-refund"

// Priority of the x402 layer: explicit x402 rules are step 2 of the access matrix
// (SPEC §5.1) and run before every other layer and allowlist.
const Priority = gateway.PriorityX402

// maxRequestBody bounds request bodies buffered for voucher binding.
const maxRequestBody = 8 << 20

var engines sync.Map // *gateway.Site -> *Engine

// EngineFor returns the payment engine of a site, or nil when x402 is disabled.
func EngineFor(s *gateway.Site) *Engine {
	if v, ok := engines.Load(s); ok {
		return v.(*Engine)
	}
	return nil
}

func init() {
	gateway.RegisterLayer(func(_ caddy.Context, s *gateway.Site) (gateway.Layer, error) {
		if !s.Cfg.X402.Enabled {
			return nil, nil
		}
		e, err := NewEngine(s.ID, &s.Cfg.X402, s.DB, s.Log.Named("x402"))
		if err != nil {
			return nil, fmt.Errorf("site %s: %w", s.ID, err)
		}
		engines.Store(s, e)
		// SPEC §5.6: x402 parts of the system workers.
		s.AddWorker(gateway.WorkerStaleLeaseReaper, "x402", func(ctx context.Context) error {
			err := e.ReapLeases(ctx)
			e.ReconcilePending(ctx)
			return err
		})
		s.AddWorker(gateway.WorkerSessionVoucherGC, "x402", func(ctx context.Context) error {
			n, err := e.ExpireVouchers(ctx)
			if n > 0 {
				e.Log.Info("x402: expired retry vouchers moved to the refund ledger", zap.Int("count", n))
			}
			return err
		})
		return &Layer{e: e, site: s}, nil
	})
}

// Layer is the HTTP side of the payment gateway.
type Layer struct {
	e    *Engine
	site *gateway.Site
}

// Name implements gateway.Layer.
func (l *Layer) Name() string { return "x402" }

// Priority implements gateway.HTTPLayer.
func (l *Layer) Priority() int { return Priority }

// Start launches the x402 collectors (SPEC §5.6): immediately and every 60 seconds.
func (l *Layer) Start(ctx context.Context, wg *sync.WaitGroup) {
}

// Close implements gateway.Layer.
func (l *Layer) Close() { engines.Delete(l.site) }

// isCORSPreflight reports whether r is a browser CORS preflight request.
func isCORSPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions &&
		r.Header.Get("Origin") != "" &&
		r.Header.Get("Access-Control-Request-Method") != ""
}

// Handle implements gateway.HTTPLayer.
func (l *Layer) Handle(w http.ResponseWriter, r *http.Request, rest caddyhttp.Handler, rc *gateway.ReqCtx) (bool, error) {
	e := l.e
	if r.URL.Path == RefundPath {
		l.serveRefund(w, r, rc)
		return true, nil
	}
	rule := e.MatchHTTP(r.Method, r.URL.Path)
	if rule == nil {
		if !e.Cfg.DryRun && !isCORSPreflight(r) {
			cleanPath := gateway.NormalizePath(r.URL.Path)
			isMCP := l.site.Cfg.MCP.Enabled && cleanPath == gateway.NormalizePath(l.site.Cfg.MCP.Path)
			if !isMCP {
				if allowed := e.AllowedMethodsForPath(r.URL.Path); len(allowed) > 0 {
					protectsRead := slices.Contains(allowed, http.MethodGet) || slices.Contains(allowed, http.MethodHead)
					isRead := r.Method == http.MethodGet || r.Method == http.MethodHead
					if protectsRead || !isRead {
						rc.Protocol = "x402"
						rc.ErrorCode = "method_not_allowed"
						w.Header().Set("Allow", strings.Join(allowed, ", "))
						writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
							"error":   "method_not_allowed",
							"allowed": allowed,
						})
						return true, nil
					}
				}
			}
		}
		return false, nil
	}
	cleanPath := gateway.NormalizePath(r.URL.Path)
	rc.Protocol = "x402"
	offer := e.Offer(rule, rc.BaseURL+cleanPath)
	if e.Cfg.DryRun {
		// Shadow mode: advertise the price header, charge nothing, record shadow telemetry.
		rc.ShadowUSDMicros = e.USDMicros(rule.AmountAtomic)
		if enc, err := EncodeHeader(offer.PaymentRequired(PaymentRequiredMessage)); err == nil {
			w.Header().Set(HeaderPaymentRequired, enc)
		}
		return true, rest.ServeHTTP(w, r)
	}
	voucher := r.Header.Get(HeaderRetryVoucher)
	sig := r.Header.Get(HeaderPaymentSignature)
	if sig == "" {
		sig = r.Header.Get(HeaderXPayment)
	}
	// Payment credentials never reach the origin.
	for _, h := range []string{HeaderPaymentSignature, HeaderXPayment, HeaderRetryVoucher, HeaderIdempotencyKey} {
		r.Header.Del(h)
	}
	// Check presence and validity of payment credentials before buffering the request body.
	if voucher == "" && sig == "" {
		rc.ErrorCode = "payment_required"
		l.write402(w, offer, "")
		return true, nil
	}
	ip := gateway.ClientIP(r)
	var p *Payment
	if voucher == "" {
		if e.TooManyAborts(ip) {
			rc.ErrorCode = "too_many_aborted_requests"
			l.writeFailure(w, &Failure{Status: http.StatusTooManyRequests, Reason: "too_many_aborted_requests", RetryAfter: int(AbortWindow.Seconds())}, offer, nil)
			return true, nil
		}
		var err error
		p, err = DecodeHeader(sig)
		if err != nil {
			e.RecordIPAbort(ip)
			rc.ErrorCode = reasonInvalidPayload
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": reasonInvalidPayload})
			return true, nil
		}
	}
	route := r.Method + " " + cleanPath
	if r.URL.RawQuery != "" {
		route += "?" + r.URL.RawQuery
	}
	var bodyHash string
	if rule.SettleFirst() && r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRequestBody+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unreadable_body"})
			return true, nil
		}
		if len(body) > maxRequestBody {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request_body_too_large"})
			return true, nil
		}
		bodyHash = HashBody(body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
	}
	if voucher != "" {
		v, f := e.ClaimVoucher(r.Context(), voucher, route, bodyHash)
		if f != nil {
			rc.ErrorCode = f.Reason
			l.writeFailure(w, f, offer, nil)
			return true, nil
		}
		rc.Payer = v.Payer
		return true, l.forwardPaid(w, r, rest, v.ReceiptID, v.Payer, "", "", route, bodyHash, v.ID)
	}
	rc.Payer = p.Payer()
	c, f := e.Begin(r.Context(), p, offer, rule, route, bodyHash, ip)
	if f != nil {
		rc.ErrorCode = f.Reason
		l.writeFailure(w, f, offer, p)
		return true, nil
	}
	defer c.Release()
	if rule.SettleFirst() {
		sr, f := e.Settle(r.Context(), c)
		c.Release()
		if f != nil {
			rc.ErrorCode = f.Reason
			l.writeFailure(w, f, offer, p)
			return true, nil
		}
		rc.RevenueUSDMicros = e.USDMicros(rule.AmountAtomic)
		rc.Identity.Tier = access.TierX402
		enc, _ := EncodeHeader(sr)
		return true, l.forwardPaid(w, r, rest, c.ReceiptID, p.Payer(), p.SettlementHeader(), enc, route, bodyHash, "")
	}
	return true, l.verifyThenSettle(w, r, rest, rc, c, p, offer)
}

// verifyThenSettle forwards the request, buffers a 2xx response and releases it only
// after a successful /settle (SPEC §5.3.4).
func (l *Layer) verifyThenSettle(w http.ResponseWriter, r *http.Request, rest caddyhttp.Handler, rc *gateway.ReqCtx, c *Charge, p *Payment, offer Offer) error {
	e := l.e
	ip := gateway.ClientIP(r)
	ctx, cancel := context.WithTimeout(r.Context(), e.Cfg.UpstreamTimeout.D())
	bw := newBufferWriter(e.Cfg.MaxBufferedResponseBytes)
	err, broken := serveRecover(rest, bw, r.WithContext(ctx))
	cancel()
	switch {
	case bw.overflow || bw.stream:
		e.Abort(c, "response not bufferable", false, ip)
		c.Release()
		e.Log.Error("x402: response exceeds max_buffered_response_bytes or is a stream; this rule needs settlement_mode settle_first",
			zap.String("rule", c.Rule.ID), zap.String("path", r.URL.Path))
		rc.ErrorCode = "response_not_bufferable"
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "response_not_bufferable"})
		return nil
	case broken:
		e.Abort(c, "upstream response aborted", true, ip)
		c.Release()
		rc.ErrorCode = "upstream_error"
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream_error"})
		return nil
	case err != nil:
		e.Abort(c, "upstream error: "+err.Error(), true, ip)
		c.Release()
		rc.ErrorCode = "upstream_error"
		return err
	case bw.status < 200 || bw.status > 299:
		// No settlement for failed upstream responses; they are passed through free
		// and count against the free-abort limit.
		e.Abort(c, "upstream status "+strconv.Itoa(bw.status), bw.status >= 400, ip)
		c.Release()
		rc.ErrorCode = "upstream_" + strconv.Itoa(bw.status)
		bw.flushTo(w, nil)
		return nil
	}
	sr, f := e.Settle(r.Context(), c)
	c.Release()
	if f != nil {
		// The buffered response is dropped: data is never released for free.
		bw.discard()
		rc.ErrorCode = f.Reason
		l.writeFailure(w, f, offer, p)
		return nil
	}
	rc.RevenueUSDMicros = e.USDMicros(c.Rule.AmountAtomic)
	rc.Identity.Tier = access.TierX402
	enc, _ := EncodeHeader(sr)
	bw.flushTo(w, map[string]string{p.SettlementHeader(): enc})
	return nil
}

// forwardPaid sends a paid settle_first request (or a voucher redemption) upstream
// with the deterministic idempotency key. An upstream 5xx or timeout before the
// response starts is converted into a retry voucher.
func (l *Layer) forwardPaid(w http.ResponseWriter, r *http.Request, rest caddyhttp.Handler, receiptID int64, payer, settleHeader, settleValue, route, bodyHash, voucherID string) error {
	e := l.e
	r.Header.Set(HeaderIdempotencyKey, IdempotencyKey(receiptID))
	r.Header.Set(HeaderPaid, "true")
	r.Header.Set(HeaderPayer, payer)
	extra := map[string]string{}
	if settleHeader != "" {
		extra[settleHeader] = settleValue
	}
	gw := &guardWriter{w: w, hdr: http.Header{}, extra: extra}
	ctx, cancel := context.WithCancel(r.Context())
	timer := time.AfterFunc(e.Cfg.UpstreamTimeout.D(), func() {
		if gw.markTimeout() {
			cancel()
		}
	})
	err, broken := serveRecover(rest, gw, r.WithContext(ctx))
	timer.Stop()
	cancel()
	if gw.committed() {
		if broken {
			// The response started and then broke: abort the client connection too.
			panic(http.ErrAbortHandler)
		}
		if voucherID != "" {
			e.MarkRedeemed(r.Context(), voucherID)
		}
		return nil
	}
	// 5xx, timeout or transport error before the response started.
	tok, verr := e.IssueVoucher(r.Context(), receiptID, payer, route, bodyHash)
	if verr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return nil
	}
	status := http.StatusBadGateway
	if gw.timedOut() {
		status = http.StatusGatewayTimeout
	}
	if err != nil {
		e.Log.Warn("x402: paid upstream request failed; retry voucher issued", zap.Error(err), zap.Int64("receipt", receiptID))
	}
	for k, v := range extra {
		w.Header().Set(k, v)
	}
	w.Header().Set(HeaderRetryVoucher, tok)
	writeJSON(w, status, map[string]any{
		"error":         "upstream_unavailable",
		"retry_voucher": tok,
		"message":       "Payment settled but the service failed. Repeat the same request with the AgentGate-Retry-Voucher header (no new payment), or POST it to " + RefundPath + ".",
	})
	return nil
}

// write402 writes a payment-required response: the v2 PAYMENT-REQUIRED header and a
// v1-shaped JSON body (SPEC_LOCK_NOTES X3).
func (l *Layer) write402(w http.ResponseWriter, o Offer, reason string) {
	msg := reason
	if msg == "" {
		msg = PaymentRequiredMessage
	}
	pr := o.PaymentRequired(msg)
	enc, _ := EncodeHeader(pr)
	h := w.Header()
	h.Set(HeaderPaymentRequired, enc)
	h.Set("Cache-Control", "no-store")
	if v1, ok := o.PaymentRequiredV1(msg); ok {
		writeJSON(w, http.StatusPaymentRequired, v1)
		return
	}
	writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": msg})
}

func (l *Layer) writeFailure(w http.ResponseWriter, f *Failure, o Offer, p *Payment) {
	h := w.Header()
	if f.RetryAfter > 0 {
		h.Set("Retry-After", strconv.Itoa(f.RetryAfter))
	}
	if f.Voucher != "" {
		h.Set(HeaderRetryVoucher, f.Voucher)
	}
	if f.Status != http.StatusPaymentRequired {
		writeJSON(w, f.Status, map[string]any{"error": f.Reason})
		return
	}
	if f.Settle == nil {
		l.write402(w, o, f.Reason)
		return
	}
	// Settlement failure or pending: 402 + PAYMENT-RESPONSE (or X-PAYMENT-RESPONSE).
	enc, _ := EncodeHeader(f.Settle)
	name := HeaderPaymentResponse
	if p != nil {
		name = p.SettlementHeader()
	}
	h.Set(name, enc)
	h.Set("Cache-Control", "no-store")
	if p != nil && p.Version == 1 {
		if v1, ok := o.PaymentRequiredV1(f.Reason); ok {
			writeJSON(w, http.StatusPaymentRequired, v1)
			return
		}
	}
	writeJSON(w, http.StatusPaymentRequired, map[string]any{"error": f.Reason})
}

func (l *Layer) serveRefund(w http.ResponseWriter, r *http.Request, rc *gateway.ReqCtx) {
	rc.Protocol = "x402"
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}
	tok := r.Header.Get(HeaderRetryVoucher)
	if tok == "" {
		var body struct {
			Voucher string `json:"voucher"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body)
		tok = body.Voucher
	}
	if tok == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "voucher_required"})
		return
	}
	id, err := l.e.RequestRefund(r.Context(), tok)
	if errors.Is(err, ErrVoucherNotRefundable) {
		rc.ErrorCode = "voucher_not_refundable"
		writeJSON(w, http.StatusConflict, map[string]any{"error": "voucher_not_refundable"})
		return
	}
	if err != nil {
		l.e.Log.Error("x402: refund request failed", zap.Error(err))
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "refund_due", "refund_id": id})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// serveRecover runs h and converts the http.ErrAbortHandler panic that
// reverse_proxy raises when a response cannot be written (for example when the
// buffer limit is hit) into a flag, so that payment state is always finalized.
func serveRecover(h caddyhttp.Handler, w http.ResponseWriter, r *http.Request) (err error, aborted bool) {
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				aborted = true
				return
			}
			panic(v)
		}
	}()
	return h.ServeHTTP(w, r), false
}

// ---- response writers ----

var errNotBufferable = errors.New("x402: response is not bufferable")

// bufferWriter holds an upstream response in memory until settlement.
type bufferWriter struct {
	hdr      http.Header
	status   int
	buf      bytes.Buffer
	limit    int
	overflow bool
	stream   bool
}

func newBufferWriter(limit int) *bufferWriter { return &bufferWriter{hdr: http.Header{}, limit: limit} }

func (b *bufferWriter) Header() http.Header { return b.hdr }

func (b *bufferWriter) WriteHeader(code int) {
	if code < 200 || b.status != 0 {
		return
	}
	b.status = code
	if strings.HasPrefix(strings.ToLower(b.hdr.Get("Content-Type")), "text/event-stream") {
		b.stream = true
	}
}

func (b *bufferWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.WriteHeader(http.StatusOK)
	}
	if b.stream || b.overflow {
		return 0, errNotBufferable
	}
	if b.buf.Len()+len(p) > b.limit {
		b.overflow = true
		b.buf.Reset()
		return 0, errNotBufferable
	}
	return b.buf.Write(p)
}

// Flush is a no-op: nothing leaves the gateway before settlement.
func (b *bufferWriter) Flush() {}

func (b *bufferWriter) discard() { b.buf.Reset() }

func (b *bufferWriter) flushTo(w http.ResponseWriter, extra map[string]string) {
	h := w.Header()
	for k, v := range b.hdr {
		h[k] = v
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	h.Set("Content-Length", strconv.Itoa(b.buf.Len()))
	status := b.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(b.buf.Bytes())
}

// guardWriter streams a paid response but withholds it when the upstream answers
// with a 5xx or times out before the response starts.
type guardWriter struct {
	w     http.ResponseWriter
	hdr   http.Header
	extra map[string]string
	mu    sync.Mutex
	state int // 0 pending, 1 committed, 2 upstream 5xx, 3 timed out
}

func (g *guardWriter) Header() http.Header { return g.hdr }

func (g *guardWriter) WriteHeader(code int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != 0 || code < 200 {
		return
	}
	if code >= 500 {
		g.state = 2
		return
	}
	g.state = 1
	h := g.w.Header()
	for k, v := range g.hdr {
		h[k] = v
	}
	for k, v := range g.extra {
		h.Set(k, v)
	}
	g.w.WriteHeader(code)
}

func (g *guardWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	st := g.state
	g.mu.Unlock()
	if st == 0 {
		g.WriteHeader(http.StatusOK)
		g.mu.Lock()
		st = g.state
		g.mu.Unlock()
	}
	if st != 1 {
		return len(p), nil
	}
	return g.w.Write(p)
}

func (g *guardWriter) Flush() {
	if g.committed() {
		_ = http.NewResponseController(g.w).Flush()
	}
}

func (g *guardWriter) markTimeout() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state == 0 {
		g.state = 3
		return true
	}
	return false
}

func (g *guardWriter) committed() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state == 1
}

func (g *guardWriter) timedOut() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state == 3
}
