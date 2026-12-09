// Package mcpserver is the MCP module (SPEC §5.4): a Streamable HTTP endpoint built
// on the official MCP Go SDK that exposes docs and catalog search plus tools
// generated from an OpenAPI 3.0/3.1 document, with x402 payment per tool following
// x402 transports-v2/mcp.md (SPEC_LOCK_NOTES X6).
package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	stdpath "path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/content"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/pay402"
)

// Priority of the MCP layer (after x402 rules and commerce authentication).
const Priority = gateway.PriorityMCP

// Version is reported in the MCP initialize response.
var Version = "1.0.0-dev"

// callHeader links SDK tool calls back to the HTTP request. All client-supplied
// X-AgentGate-* headers are removed before layers run, so it cannot be forged.
const callHeader = "X-Agentgate-Mcp-Call"

// maxToolResponse bounds upstream bodies returned to MCP clients.
const maxToolResponse = 1 << 20

// maxMCPRequestBody bounds incoming POST /mcp request bodies.
const maxMCPRequestBody = 4 << 20

func init() {
	gateway.RegisterLayer(newLayer)
	config.Validators = append(config.Validators, validateOpenAPI)
}

// Layer serves the MCP endpoint of a site.
type Layer struct {
	site     *gateway.Site
	cfg      *config.MCP
	srv      *mcp.Server
	h        http.Handler
	log      *zap.Logger
	builtins map[string]bool

	calls sync.Map // call id -> *callCtx
	mu    sync.RWMutex
	ops   []*Operation
}

type callCtx struct {
	r  *http.Request
	rc *gateway.ReqCtx
}

func newLayer(_ caddy.Context, s *gateway.Site) (gateway.Layer, error) {
	if !s.Cfg.MCP.Enabled {
		return nil, nil
	}
	l := &Layer{site: s, cfg: &s.Cfg.MCP, log: s.Log.Named("mcp"), builtins: map[string]bool{}}
	title := s.Cfg.Content.Title
	if title == "" && len(s.Cfg.Domains) > 0 {
		title = s.Cfg.Domains[0]
	}
	instructions := "Tools of " + title + "."
	if s.Cfg.X402.Enabled {
		instructions += " Paid tools return an x402 PaymentRequired result; retry with _meta[\"x402/payment\"]."
	}
	l.srv = mcp.NewServer(&mcp.Implementation{Name: "agentgate", Title: title, Version: Version}, &mcp.ServerOptions{
		Instructions: instructions,
	})
	if s.Cfg.Content.Enabled {
		l.addBuiltinDocs()
	}
	if s.Cfg.Commerce.Enabled {
		l.addBuiltinCatalog()
		if s.Cfg.Commerce.HasProtocol("mcp") {
			l.addCommerceTools()
		}
	}
	if spec := l.cfg.OpenAPISpec; spec != "" && !isURL(spec) {
		b, err := os.ReadFile(spec)
		if err != nil {
			return nil, fmt.Errorf("site %s: mcp.openapi_spec: %w", s.ID, err)
		}
		if err := l.loadOpenAPI(context.Background(), b); err != nil {
			return nil, fmt.Errorf("site %s: %w", s.ID, err)
		}
	}
	l.h = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return l.srv }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// AgentGate runs behind Caddy's host matching (and, in sidecar mode, behind
		// a local web server that connects from 127.0.0.1 with the public Host), so
		// the SDK's localhost DNS-rebinding check would reject every request.
		DisableLocalhostProtection: true,
	})
	return l, nil
}

func isURL(s string) bool { return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") }

// Name implements gateway.Layer.
func (l *Layer) Name() string { return "mcp" }

// Priority implements gateway.HTTPLayer.
func (l *Layer) Priority() int { return Priority }

// Start refreshes a remote OpenAPI document in the background (never at startup).
func (l *Layer) Start(ctx context.Context, wg *sync.WaitGroup) {
	if spec := l.cfg.OpenAPISpec; isURL(spec) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gateway.Every(ctx, l.site.Cfg.Content.DocsSyncInterval.D(), 2*time.Second, func() {
				if err := l.refreshRemote(ctx, spec); err != nil && ctx.Err() == nil {
					l.log.Warn("openapi refresh failed", zap.Error(err))
				}
			})
		}()
	}
}

// Close implements gateway.Layer.
func (l *Layer) Close() {}

// Operations returns the imported operations.
func (l *Layer) Operations() []*Operation {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.ops
}

func (l *Layer) refreshRemote(ctx context.Context, spec string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	return l.loadOpenAPI(ctx, b)
}

var pathParamPlaceholderRe = regexp.MustCompile(`\{[^}]+\}`)

func (l *Layer) policy() Policy {
	return Policy{
		AllowWrite:       l.cfg.AllowWriteOps,
		AllowDestructive: l.cfg.AllowDestructiveOps,
		RuleForOp: func(op *Operation) string {
			return ruleForOp(l.site.Cfg, op)
		},
	}
}

func ruleFor(s *config.Site, tool string) string {
	if !s.X402.Enabled {
		return ""
	}
	for _, r := range s.X402.Rules {
		if r.MatchMCPTool != "" && gateway.GlobMatch(r.MatchMCPTool, tool) {
			return r.ID
		}
	}
	return ""
}

func ruleForOp(s *config.Site, op *Operation) string {
	if !s.X402.Enabled {
		return ""
	}
	if id := ruleFor(s, op.ID); id != "" {
		return id
	}
	if op.OperationID != "" {
		if id := ruleFor(s, op.OperationID); id != "" {
			return id
		}
	}
	samplePath := gateway.NormalizePath(pathParamPlaceholderRe.ReplaceAllString(op.Path, "x"))
	sampleTrim := strings.TrimSuffix(samplePath, "/")
	if sampleTrim == "" {
		sampleTrim = "/"
	}
	method := strings.ToUpper(op.Method)
	for _, r := range s.X402.Rules {
		if r.MatchPath == "" {
			continue
		}
		methodOK := false
		for _, m := range r.Methods {
			if strings.EqualFold(m, method) {
				methodOK = true
				break
			}
		}
		if !methodOK {
			continue
		}
		pat := r.MatchPath
		exactTrim := ""
		if !strings.Contains(pat, "*") && strings.HasSuffix(pat, "/") && pat != "/" {
			exactTrim = strings.TrimSuffix(pat, "/")
		}
		if gateway.GlobMatch(pat, samplePath) || gateway.GlobMatch(pat, sampleTrim) || (exactTrim != "" && sampleTrim == exactTrim) {
			return r.ID
		}
	}
	return ""
}

func (l *Layer) loadOpenAPI(ctx context.Context, spec []byte) error {
	ops, err := ParseOpenAPI(spec)
	if err != nil {
		return err
	}
	// Never let an OpenAPI operationId shadow or delete a built-in tool.
	taken := map[string]bool{}
	for name := range l.builtins {
		taken[name] = true
	}
	for _, op := range ops {
		if taken[op.ID] {
			base := "op_" + op.ID
			cand := base
			for i := 2; taken[cand]; i++ {
				cand = fmt.Sprintf("%s_%d", base, i)
			}
			op.ID = cand
		}
		taken[op.ID] = true
	}
	l.policy().Apply(ops)
	if err := Save(ctx, l.site.DB, ops); err != nil {
		return err
	}
	l.mu.Lock()
	old := l.ops
	l.ops = ops
	l.mu.Unlock()
	var removed []string
	for _, o := range old {
		if !l.builtins[o.ID] {
			removed = append(removed, o.ID)
		}
	}
	if len(removed) > 0 {
		l.srv.RemoveTools(removed...)
	}
	for _, op := range ops {
		if !op.Exposed {
			continue
		}
		op := op
		desc := op.Summary
		if op.Description != "" {
			desc = strings.TrimSpace(desc + "\n\n" + op.Description)
		}
		if desc == "" {
			desc = op.Method + " " + op.Path
		}
		t := &mcp.Tool{Name: op.ID, Description: l.describeOp(op, desc), InputSchema: op.InputSchema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: op.Safety == SafetyRead, DestructiveHint: boolPtr(op.Safety == SafetyDestructive)}}
		if err := l.safeAddTool(t, l.wrapOp(op)); err != nil {
			l.log.Warn("skipping OpenAPI tool with invalid schema", zap.String("tool", op.ID), zap.Error(err))
		}
	}
	return nil
}

func (l *Layer) safeAddTool(t *mcp.Tool, h mcp.ToolHandler) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("mcp tool %s: %v", t.Name, r)
		}
	}()
	l.srv.AddTool(t, h)
	return nil
}

func boolPtr(b bool) *bool { return &b }

// describe appends the price of a paid tool to its description.
func (l *Layer) describe(tool, desc string) string {
	e := pay402.EngineFor(l.site)
	if e == nil {
		return desc
	}
	if r := e.MatchTool(tool); r != nil {
		return fmt.Sprintf("%s\n\nPaid tool: %s atomic units of %s on %s via x402 (settled before execution).", desc, r.AmountAtomic, e.Token.Asset, e.Token.Network)
	}
	return desc
}

func (l *Layer) describeOp(op *Operation, desc string) string {
	e := pay402.EngineFor(l.site)
	if e == nil {
		return desc
	}
	r := e.MatchTool(op.ID)
	if r == nil && op.OperationID != "" {
		r = e.MatchTool(op.OperationID)
	}
	if r == nil {
		sample := pathParamPlaceholderRe.ReplaceAllString(op.Path, "x")
		r = e.MatchHTTP(op.Method, sample)
	}
	if r != nil {
		return fmt.Sprintf("%s\n\nPaid tool: %s atomic units of %s on %s via x402 (settled before execution).", desc, r.AmountAtomic, e.Token.Asset, e.Token.Network)
	}
	return desc
}

// Handle implements gateway.HTTPLayer.
func (l *Layer) Handle(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler, rc *gateway.ReqCtx) (bool, error) {
	if r.URL.Path != l.cfg.Path && r.URL.Path != strings.TrimSuffix(l.cfg.Path, "/")+"/" {
		return false, nil
	}
	rc.Protocol = "mcp"
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxMCPRequestBody)
	}
	var idb [12]byte
	_, _ = rand.Read(idb[:])
	id := hex.EncodeToString(idb[:])
	r.Header.Set(callHeader, id)
	l.calls.Store(id, &callCtx{r: r, rc: rc})
	defer l.calls.Delete(id)
	l.h.ServeHTTP(w, r)
	return true, nil
}

func (l *Layer) callFor(req *mcp.CallToolRequest) *callCtx {
	if req.Extra != nil && req.Extra.Header != nil {
		if v, ok := l.calls.Load(req.Extra.Header.Get(callHeader)); ok {
			return v.(*callCtx)
		}
	}
	return &callCtx{r: &http.Request{Header: http.Header{}}, rc: &gateway.ReqCtx{}}
}

// runner executes a validated tool call. paid carries the receipt for paid calls.
// upstreamFailed reports a 5xx/timeout that entitles a paid caller to a voucher.
type runner func(ctx context.Context, paid *paidCall) (res *mcp.CallToolResult, upstreamFailed bool)

type paidCall struct {
	receiptID int64
	payer     string
}

// prepareFunc validates arguments before any payment is taken.
type prepareFunc func(ctx context.Context, cc *callCtx, args json.RawMessage) (runner, *mcp.CallToolResult)

func (l *Layer) wrapOp(op *Operation) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cc := l.callFor(req)
		args := req.Params.Arguments
		resolvedPath, run, bad := l.prepareOperation(op, cc, args)
		if bad != nil {
			return bad, nil
		}
		e := pay402.EngineFor(l.site)
		var rule *pay402.Rule
		if e != nil {
			rule = e.MatchTool(op.ID)
			if rule == nil && op.OperationID != "" {
				rule = e.MatchTool(op.OperationID)
			}
			// Never allow an OpenAPI MCP tool to bypass an HTTP match_path x402 rule.
			if rule == nil {
				rule = e.MatchHTTP(op.Method, resolvedPath)
			}
		}
		if rule == nil {
			res, _ := run(ctx, nil)
			return res, nil
		}
		if e.Cfg.DryRun {
			cc.rc.ShadowUSDMicros += e.USDMicros(rule.AmountAtomic)
			res, _ := run(ctx, nil)
			return res, nil
		}
		return l.paid(ctx, req, cc, e, rule, op.ID, args, run), nil
	}
}

func (l *Layer) wrap(tool string, prepare prepareFunc) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cc := l.callFor(req)
		args := req.Params.Arguments
		run, bad := prepare(ctx, cc, args)
		if bad != nil {
			return bad, nil
		}
		e := pay402.EngineFor(l.site)
		var rule *pay402.Rule
		if e != nil {
			rule = e.MatchTool(tool)
		}
		if rule == nil {
			res, _ := run(ctx, nil)
			return res, nil
		}
		if e.Cfg.DryRun {
			cc.rc.ShadowUSDMicros += e.USDMicros(rule.AmountAtomic)
			res, _ := run(ctx, nil)
			return res, nil
		}
		return l.paid(ctx, req, cc, e, rule, tool, args, run), nil
	}
}

// paid runs the settle_first flow of x402 transports-v2/mcp.md.
func (l *Layer) paid(ctx context.Context, req *mcp.CallToolRequest, cc *callCtx, e *pay402.Engine, rule *pay402.Rule, tool string, args json.RawMessage, run runner) *mcp.CallToolResult {
	offer := e.Offer(rule, "mcp://tool/"+tool)
	route := "mcp:" + tool
	bodyHash := pay402.HashBody(canonicalJSON(args))
	meta := map[string]any(req.Params.Meta)
	ip := gateway.ClientIP(cc.r)
	if tok, _ := meta[pay402.MetaRetryVoucher].(string); tok != "" {
		v, f := e.ClaimVoucher(ctx, tok, route, bodyHash)
		if f != nil {
			cc.rc.ErrorCode = f.Reason
			return paymentRequired(offer, f.Reason, nil)
		}
		cc.rc.Payer = v.Payer
		res, failed := run(ctx, &paidCall{receiptID: v.ReceiptID, payer: v.Payer})
		if failed {
			e.ReleaseVoucher(ctx, v.ID)
			res.IsError = true
			setMeta(res, pay402.MetaRetryVoucher, tok)
			return res
		}
		e.MarkRedeemed(ctx, v.ID)
		return res
	}
	pm, ok := meta[pay402.MetaPayment]
	if !ok {
		cc.rc.ErrorCode = "payment_required"
		return paymentRequired(offer, pay402.PaymentRequiredMessage, nil)
	}
	raw, _ := json.Marshal(pm)
	p, err := pay402.DecodeJSON(raw)
	if err != nil {
		cc.rc.ErrorCode = "invalid_payload"
		return paymentRequired(offer, "invalid_payload", nil)
	}
	cc.rc.Payer = p.Payer()
	c, f := e.Begin(ctx, p, offer, rule, route, bodyHash, ip)
	if f != nil {
		cc.rc.ErrorCode = f.Reason
		return paymentRequired(offer, f.Reason, nil)
	}
	defer c.Release()
	sr, f := e.Settle(ctx, c)
	c.Release()
	if f != nil {
		cc.rc.ErrorCode = f.Reason
		res := paymentRequired(offer, "Settlement failed: "+f.Reason, f.Settle)
		if f.Voucher != "" {
			setMeta(res, pay402.MetaRetryVoucher, f.Voucher)
		}
		return res
	}
	cc.rc.RevenueUSDMicros += e.USDMicros(rule.AmountAtomic)
	cc.rc.Identity.Tier = access.TierX402
	res, failed := run(ctx, &paidCall{receiptID: c.ReceiptID, payer: p.Payer()})
	setMeta(res, pay402.MetaPaymentResponse, sr)
	if failed {
		tok, err := e.IssueVoucher(ctx, c.ReceiptID, p.Payer(), route, bodyHash)
		if err == nil {
			setMeta(res, pay402.MetaRetryVoucher, tok)
		}
		res.IsError = true
	}
	return res
}

// paymentRequired builds the x402 MCP payment-required tool result: isError true,
// structuredContent = PaymentRequired, content[0].text = the same JSON
// (x402 transports-v2/mcp.md:16-30).
func paymentRequired(o pay402.Offer, msg string, settle any) *mcp.CallToolResult {
	pr := o.PaymentRequired(msg)
	b, _ := json.Marshal(pr)
	var sc map[string]any
	_ = json.Unmarshal(b, &sc)
	res := &mcp.CallToolResult{IsError: true, StructuredContent: sc, Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
	if settle != nil {
		setMeta(res, pay402.MetaPaymentResponse, settle)
	}
	return res
}

func setMeta(res *mcp.CallToolResult, k string, v any) {
	if res.Meta == nil {
		res.Meta = mcp.Meta{}
	}
	res.Meta[k] = v
}

func canonicalJSON(raw json.RawMessage) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}")
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return raw
	}
	if v == nil {
		return []byte("{}") // "arguments": null and {} are the same call
	}
	b, _ := json.Marshal(v) // map keys are sorted by encoding/json
	return b
}

func textResult(s string, isErr bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: isErr, Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

// ---- OpenAPI operations ----

func (l *Layer) prepareOperation(op *Operation, cc *callCtx, raw json.RawMessage) (string, runner, *mcp.CallToolResult) {
	args := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			return "", nil, textResult("arguments must be a JSON object: "+err.Error(), true)
		}
	}
	path := op.Path
	q := url.Values{}
	hdr := http.Header{}
	for _, p := range op.Params {
		v, ok := args[p.Arg]
		if !ok || v == nil {
			if p.Required {
				return "", nil, textResult("missing required argument "+p.Arg, true)
			}
			continue
		}
		switch p.In {
		case "path":
			val := scalar(v)
			if val == "" || val == "." || val == ".." || strings.ContainsAny(val, "/\\\x00") {
				return "", nil, textResult("invalid path parameter "+p.Arg, true)
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", url.PathEscape(val))
		case "query":
			if arr, ok := v.([]any); ok {
				for _, x := range arr {
					q.Add(p.Name, scalar(x))
				}
			} else {
				q.Set(p.Name, scalar(v))
			}
		case "header":
			hdr.Set(p.Name, scalar(v))
		}
	}
	if strings.Contains(path, "{") {
		return "", nil, textResult("unresolved path parameters in "+path, true)
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return "", nil, textResult("invalid resolved path", true)
		}
	}
	if stdpath.Clean("/"+path) != strings.TrimSuffix(gateway.NormalizePath(path), "/") && gateway.NormalizePath(path) != "/" {
		return "", nil, textResult("invalid resolved path", true)
	}
	var body []byte
	if b, ok := args["body"]; ok && op.HasBody {
		body, _ = json.Marshal(b)
	}
	target := path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	passthroughAuth := ""
	if op.AuthMode == AuthPassthrough {
		passthroughAuth = cc.r.Header.Get("Authorization")
	}
	return path, func(ctx context.Context, paid *paidCall) (*mcp.CallToolResult, bool) {
		timeout := l.cfg.UpstreamTimeout.D()
		if timeout <= 0 {
			timeout = 30 * time.Second
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var rdr io.Reader
		if body != nil {
			rdr = bytes.NewReader(body)
		}
		req, err := l.site.Upstream.NewRequest(ctx, op.Method, target, rdr)
		if err != nil {
			return textResult("bad request: "+err.Error(), true), false
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		req.Header.Set("Accept", "application/json")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		// Only inject the shared service key when payment was actually collected
		// (or a valid retry voucher was redeemed). Unpaid dry_run calls must never
		// forward the merchant's service credential to the origin.
		switch op.AuthMode {
		case AuthStaticKey:
			if paid != nil && l.cfg.StaticAuthEnv != "" {
				if auth := os.Getenv(l.cfg.StaticAuthEnv); auth != "" {
					name := "Authorization"
					if l.cfg.StaticAuthHeader != "" {
						name = l.cfg.StaticAuthHeader
					}
					req.Header.Set(name, auth)
				}
			}
		case AuthPassthrough:
			if passthroughAuth != "" {
				req.Header.Set("Authorization", passthroughAuth)
			}
		}
		if paid != nil {
			req.Header.Set(pay402.HeaderIdempotencyKey, pay402.IdempotencyKey(paid.receiptID))
			req.Header.Set(pay402.HeaderPaid, "true")
			req.Header.Set(pay402.HeaderPayer, paid.payer)
		}
		resp, err := l.site.Upstream.Do(req)
		if err != nil {
			return textResult("upstream request failed: "+err.Error(), true), true
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxToolResponse+1))
		truncated := len(b) > maxToolResponse
		if truncated {
			b = b[:maxToolResponse]
		}
		if resp.StatusCode >= 500 {
			return textResult(fmt.Sprintf("upstream error %d", resp.StatusCode), true), true
		}
		res := &mcp.CallToolResult{IsError: resp.StatusCode >= 400}
		text := string(b)
		if truncated {
			text += "\n[truncated]"
		}
		res.Content = []mcp.Content{&mcp.TextContent{Text: text}}
		if !truncated && strings.Contains(resp.Header.Get("Content-Type"), "json") {
			var obj map[string]any
			if json.Unmarshal(b, &obj) == nil {
				res.StructuredContent = obj
			}
		}
		return res, false
	}, nil
}

func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// ---- built-in tools ----

var ftsTokenRe = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// ftsQuery turns free text into a safe FTS5 query (prefix match of every token).
func ftsQuery(q string) string {
	toks := ftsTokenRe.FindAllString(q, 12)
	for i, t := range toks {
		toks[i] = `"` + t + `"*`
	}
	return strings.Join(toks, " ")
}

type searchArgs struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

var searchSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"query": map[string]any{"type": "string", "description": "Search terms"},
		"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 20, "description": "Maximum number of results (default 5)"},
	},
	"required": []string{"query"},
}

func parseSearch(raw json.RawMessage) (searchArgs, *mcp.CallToolResult) {
	var a searchArgs
	if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Query) == "" {
		return a, textResult("query is required", true)
	}
	if a.Limit <= 0 || a.Limit > 20 {
		a.Limit = 5
	}
	return a, nil
}

func (l *Layer) addBuiltinDocs() {
	l.builtins["search_docs"] = true
	l.builtins["get_doc"] = true
	l.srv.AddTool(&mcp.Tool{Name: "search_docs", Description: l.describe("search_docs", "Full-text search over the site's public documentation and pages. Returns titles, URLs of the Markdown versions and snippets."),
		InputSchema: searchSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}},
		l.wrap("search_docs", func(_ context.Context, cc *callCtx, raw json.RawMessage) (runner, *mcp.CallToolResult) {
			a, bad := parseSearch(raw)
			if bad != nil {
				return nil, bad
			}
			return func(ctx context.Context, _ *paidCall) (*mcp.CallToolResult, bool) {
				return l.searchDocs(ctx, cc, a), false
			}, nil
		}))
	l.srv.AddTool(&mcp.Tool{Name: "get_doc", Description: l.describe("get_doc", "Fetch the Markdown version of a public page by its path (for example /docs/intro)."),
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}, "required": []string{"path"}},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}},
		l.wrap("get_doc", func(_ context.Context, _ *callCtx, raw json.RawMessage) (runner, *mcp.CallToolResult) {
			var a struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(raw, &a) != nil || !strings.HasPrefix(a.Path, "/") {
				return nil, textResult("path must start with /", true)
			}
			return func(ctx context.Context, _ *paidCall) (*mcp.CallToolResult, bool) {
				for _, p := range docCandidates(a.Path) {
					var md, policy, status string
					err := l.site.DB.QueryRowContext(ctx, `SELECT markdown_body, access_policy, render_status FROM resources WHERE path = ?`, p).Scan(&md, &policy, &status)
					if err == nil && policy == "public" && status == "ok" && l.site.PathPolicy(p) == "public" {
						return textResult(md, false), false
					}
				}
				return textResult("no public page at "+a.Path, true), false
			}, nil
		}))
}

// docCandidates lists the page paths a get_doc path may refer to (the page path
// itself or its Markdown mirror, with or without a trailing slash).
func docCandidates(p string) []string {
	if p == "/index.md" {
		return []string{"/"}
	}
	base := strings.TrimSuffix(p, ".md")
	out := []string{base}
	if strings.HasSuffix(base, "/") {
		if t := strings.TrimSuffix(base, "/"); t != "" {
			out = append(out, t)
		}
	} else {
		out = append(out, base+"/")
	}
	return out
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func makeSnippet(body, term string, maxRunes int) string {
	clean := strings.Join(strings.Fields(body), " ")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	lowerClean := strings.ToLower(clean)
	lowerTerm := strings.ToLower(term)
	idx := strings.Index(lowerClean, lowerTerm)
	if idx < 0 {
		return string(runes[:maxRunes]) + "…"
	}
	runeStart := len([]rune(lowerClean[:idx]))
	start := runeStart - maxRunes/4
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
	}
	prefix := ""
	if start > 0 {
		prefix = "…"
	}
	suffix := ""
	if end < len(runes) {
		suffix = "…"
	}
	return prefix + string(runes[start:end]) + suffix
}

func (l *Layer) searchDocs(ctx context.Context, cc *callCtx, a searchArgs) *mcp.CallToolResult {
	toks := ftsTokenRe.FindAllString(a.Query, 12)
	if len(toks) == 0 {
		return textResult("query has no searchable terms", true)
	}
	q := ftsQuery(a.Query)
	rows, err := l.site.DB.QueryContext(ctx, `SELECT r.path, r.title, r.summary, r.section, snippet(resources_fts, 3, '', '', '…', 24)
		FROM resources_fts JOIN resources r ON r.id = resources_fts.rowid
		WHERE resources_fts MATCH ? AND r.render_status = 'ok' AND r.access_policy = 'public'
		ORDER BY bm25(resources_fts) LIMIT ?`, q, a.Limit*3)
	if err != nil {
		return textResult("search failed", true)
	}
	defer rows.Close()
	base := cc.rc.BaseURL
	type hit struct {
		Title       string `json:"title"`
		URL         string `json:"url"`
		MarkdownURL string `json:"markdown_url"`
		Section     string `json:"section"`
		Summary     string `json:"summary"`
		Snippet     string `json:"snippet"`
	}
	hits := []hit{}
	var md strings.Builder
	for rows.Next() {
		if len(hits) >= a.Limit {
			break
		}
		var h hit
		var path string
		if rows.Scan(&path, &h.Title, &h.Summary, &h.Section, &h.Snippet) != nil {
			continue
		}
		if l.site.PathPolicy(path) != "public" {
			continue
		}
		h.URL = base + path
		h.MarkdownURL = base + content.MirrorPath(path)
		hits = append(hits, h)
		fmt.Fprintf(&md, "- [%s](%s): %s\n", h.Title, h.MarkdownURL, h.Snippet)
	}
	// Fallback for non-space-delimited scripts (Japanese/Chinese/Korean) where
	// SQLite's unicode61 FTS5 tokenizer indexes whole clauses as a single token.
	if len(hits) == 0 {
		conds := make([]string, 0, len(toks))
		qargs := make([]any, 0, len(toks)*3+1)
		for _, tok := range toks {
			pat := "%" + escapeLike(tok) + "%"
			conds = append(conds, `(title LIKE ? ESCAPE '\' OR summary LIKE ? ESCAPE '\' OR markdown_body LIKE ? ESCAPE '\')`)
			qargs = append(qargs, pat, pat, pat)
		}
		qargs = append(qargs, a.Limit*3)
		sqlStr := `SELECT path, title, summary, section, markdown_body FROM resources
			WHERE render_status = 'ok' AND access_policy = 'public' AND ` + strings.Join(conds, " AND ") + `
			ORDER BY priority DESC, path LIMIT ?`
		if frows, ferr := l.site.DB.QueryContext(ctx, sqlStr, qargs...); ferr == nil {
			defer frows.Close()
			for frows.Next() {
				if len(hits) >= a.Limit {
					break
				}
				var h hit
				var path, body string
				if frows.Scan(&path, &h.Title, &h.Summary, &h.Section, &body) != nil {
					continue
				}
				if l.site.PathPolicy(path) != "public" {
					continue
				}
				h.URL = base + path
				h.MarkdownURL = base + content.MirrorPath(path)
				h.Snippet = makeSnippet(body, toks[0], 140)
				hits = append(hits, h)
				fmt.Fprintf(&md, "- [%s](%s): %s\n", h.Title, h.MarkdownURL, h.Snippet)
			}
		}
	}
	if len(hits) == 0 {
		md.WriteString("No results.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: md.String()}}, StructuredContent: map[string]any{"results": hits}}
}

func (l *Layer) addBuiltinCatalog() {
	l.builtins["search_catalog"] = true
	l.srv.AddTool(&mcp.Tool{Name: "search_catalog", Description: l.describe("search_catalog", "Search the product catalog. Returns offers with price, availability and product URL."),
		InputSchema: searchSchema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}},
		l.wrap("search_catalog", func(_ context.Context, _ *callCtx, raw json.RawMessage) (runner, *mcp.CallToolResult) {
			a, bad := parseSearch(raw)
			if bad != nil {
				return nil, bad
			}
			return func(ctx context.Context, _ *paidCall) (*mcp.CallToolResult, bool) {
				return l.searchCatalog(ctx, a), false
			}, nil
		}))
}

func (l *Layer) searchCatalog(ctx context.Context, a searchArgs) *mcp.CallToolResult {
	toks := ftsTokenRe.FindAllString(a.Query, 12)
	if len(toks) == 0 {
		return textResult("query has no searchable terms", true)
	}
	q := ftsQuery(a.Query)
	rows, err := l.site.DB.QueryContext(ctx, `SELECT o.offer_id, coalesce(o.sku, ''), o.title, o.price_minor, o.currency, o.availability, o.fulfillment_kind, o.source_url
		FROM offers_fts JOIN offers o ON o.id = offers_fts.rowid WHERE offers_fts MATCH ? ORDER BY bm25(offers_fts) LIMIT ?`, q, a.Limit)
	if err != nil {
		return textResult("search failed", true)
	}
	defer rows.Close()
	type offer struct {
		OfferID      string `json:"offer_id"`
		SKU          string `json:"sku,omitempty"`
		Title        string `json:"title"`
		PriceMinor   int64  `json:"price_minor"`
		Currency     string `json:"currency"`
		Availability string `json:"availability"`
		Fulfillment  string `json:"fulfillment_kind"`
		URL          string `json:"url"`
	}
	out := []offer{}
	var md strings.Builder
	for rows.Next() {
		var o offer
		if rows.Scan(&o.OfferID, &o.SKU, &o.Title, &o.PriceMinor, &o.Currency, &o.Availability, &o.Fulfillment, &o.URL) != nil {
			continue
		}
		out = append(out, o)
		fmt.Fprintf(&md, "- %s (%s): %d %s minor units, %s — %s\n", o.Title, o.OfferID, o.PriceMinor, o.Currency, o.Availability, o.URL)
	}
	// Fallback substring search for CJK/non-space-delimited queries.
	if len(out) == 0 {
		conds := make([]string, 0, len(toks))
		qargs := make([]any, 0, len(toks)*5+1)
		for _, tok := range toks {
			pat := "%" + escapeLike(tok) + "%"
			conds = append(conds, `(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\' OR coalesce(brand, '') LIKE ? ESCAPE '\' OR coalesce(category, '') LIKE ? ESCAPE '\' OR coalesce(sku, '') LIKE ? ESCAPE '\')`)
			qargs = append(qargs, pat, pat, pat, pat, pat)
		}
		qargs = append(qargs, a.Limit)
		sqlStr := `SELECT offer_id, coalesce(sku, ''), title, price_minor, currency, availability, fulfillment_kind, source_url
			FROM offers WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY id LIMIT ?`
		if frows, ferr := l.site.DB.QueryContext(ctx, sqlStr, qargs...); ferr == nil {
			defer frows.Close()
			for frows.Next() {
				var o offer
				if frows.Scan(&o.OfferID, &o.SKU, &o.Title, &o.PriceMinor, &o.Currency, &o.Availability, &o.Fulfillment, &o.URL) != nil {
					continue
				}
				out = append(out, o)
				fmt.Fprintf(&md, "- %s (%s): %d %s minor units, %s — %s\n", o.Title, o.OfferID, o.PriceMinor, o.Currency, o.Availability, o.URL)
			}
		}
	}
	if len(out) == 0 {
		md.WriteString("No results.")
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: md.String()}}, StructuredContent: map[string]any{"offers": out}}
}

// ---- config validation (SPEC §5.4) ----

// validateOpenAPI warns when static_key would be injected on per-user paths and
// checks that paid tools have the configuration they need.
func validateOpenAPI(c *config.Config, is *config.Issues) {
	for i := range c.Sites {
		s := &c.Sites[i]
		if !s.MCP.Enabled || s.MCP.OpenAPISpec == "" || isURL(s.MCP.OpenAPISpec) {
			continue
		}
		b, err := os.ReadFile(s.MCP.OpenAPISpec)
		if err != nil {
			continue // reported by the base validator
		}
		ops, err := ParseOpenAPI(b)
		if err != nil {
			is.Errors = append(is.Errors, fmt.Sprintf("site %s: mcp.openapi_spec: %v", s.ID, err))
			continue
		}
		Policy{AllowWrite: s.MCP.AllowWriteOps, AllowDestructive: s.MCP.AllowDestructiveOps,
			RuleForOp: func(op *Operation) string { return ruleForOp(s, op) }}.Apply(ops)
		known := map[string]bool{}
		for _, op := range ops {
			known[op.ID], known[op.OperationID] = true, true
			if op.AuthMode == AuthStaticKey && SensitivePathRe.MatchString(op.Path) {
				is.Warnings = append(is.Warnings, fmt.Sprintf("site %s: paid tool %s injects the shared service key (static_key) on %s %s, a per-user path; every payer would act as the same account", s.ID, op.ID, op.Method, op.Path))
			}
			if op.AuthMode == AuthStaticKey && op.Exposed && s.MCP.StaticAuthEnv == "" {
				is.Warnings = append(is.Warnings, fmt.Sprintf("site %s: paid tool %s uses static_key but mcp.static_auth_env is empty; no service key will be sent", s.ID, op.ID))
			}
		}
		for _, n := range append(append([]string{}, s.MCP.AllowWriteOps...), s.MCP.AllowDestructiveOps...) {
			if !known[n] {
				is.Warnings = append(is.Warnings, fmt.Sprintf("site %s: mcp allowlist entry %q matches no OpenAPI operation", s.ID, n))
			}
		}
	}
}
