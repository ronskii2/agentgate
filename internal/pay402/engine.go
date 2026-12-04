package pay402

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	stdpath "path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	x402 "github.com/x402-foundation/x402/go/v2"
	x402http "github.com/x402-foundation/x402/go/v2/http"
	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/access"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/evm"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/store"
)

// Timing constants of SPEC §5.3.
const (
	SettleGrace   = 30 * time.Second
	ClockSkew     = 5 * time.Second
	QueueWait     = 10 * time.Second
	AbortLimit    = 10
	AbortWindow   = 5 * time.Minute
	settleLease   = 2 * time.Minute
	maxReconciles = 30
)

// Receipt states (SPEC §4.8 plus settlement_pending, deviation D4).
const (
	StateVerifying         = "verifying"
	StateVerifiedInflight  = "verified_inflight"
	StateSettling          = "settling"
	StateSettled           = "settled"
	StateAborted           = "aborted"
	StateFailedSettle      = "failed_settle"
	StateSettlementPending = "settlement_pending"
)

// Facilitator is the subset of the x402 facilitator client used by AgentGate.
// *x402http.HTTPFacilitatorClient implements it.
type Facilitator interface {
	Verify(ctx context.Context, payload, requirements []byte) (*x402.VerifyResponse, error)
	Settle(ctx context.Context, payload, requirements []byte) (*x402.SettleResponse, error)
}

// NewFacilitator builds the facilitator client for a config. Tests may replace it.
var NewFacilitator = func(fc config.Facilitator) (Facilitator, error) {
	cfg := &x402http.FacilitatorConfig{URL: fc.URL, Timeout: 60 * time.Second}
	if fc.AuthHeaderEnv != "" {
		cfg.AuthProvider = staticAuth{env: fc.AuthHeaderEnv}
	}
	return x402http.NewHTTPFacilitatorClient(cfg), nil
}

// staticAuth sends a static Authorization header read from the environment at call
// time (http_facilitator / cdp deployments, SPEC_LOCK_NOTES X10).
type staticAuth struct{ env string }

func (a staticAuth) GetAuthHeaders(context.Context) (x402http.AuthHeaders, error) {
	v := os.Getenv(a.env)
	if v == "" {
		return x402http.AuthHeaders{}, fmt.Errorf("facilitator auth: environment variable %s is empty", a.env)
	}
	h := map[string]string{"Authorization": v}
	return x402http.AuthHeaders{Verify: h, Settle: h, Supported: h}, nil
}

// Rule is a compiled x402 rule.
type Rule struct {
	config.X402Rule
	methods map[string]bool
}

// SettleFirst reports whether the rule uses settle_first.
func (r *Rule) SettleFirst() bool { return r.SettlementMode == config.SettleFirst }

// Engine is the per-site payment engine shared by the HTTP layer and the MCP server.
type Engine struct {
	SiteID string
	Cfg    *config.X402
	Token  evm.Token
	DB     *store.DB
	Log    *zap.Logger
	Fac    Facilitator
	Rules  []*Rule

	locks  *payerLocks
	aborts *access.WindowCounter
	key    []byte
	now    func() time.Time
}

// NewEngine compiles the site's x402 configuration. It performs no network I/O.
func NewEngine(siteID string, cfg *config.X402, db *store.DB, log *zap.Logger) (*Engine, error) {
	tok, ok := evm.Presets[cfg.Preset]
	if cfg.Preset == "custom" || !ok {
		tok = evm.Token{Preset: "custom", Network: cfg.Network, Asset: cfg.Asset, EIP712Name: cfg.EIP712Name,
			EIP712Version: cfg.EIP712Version, Decimals: cfg.Decimals}
	}
	fac, err := NewFacilitator(cfg.Facilitator)
	if err != nil {
		return nil, err
	}
	key, err := loadOrCreateKey(cfg.VoucherSecretFile)
	if err != nil {
		return nil, fmt.Errorf("x402 voucher key: %w", err)
	}
	e := &Engine{
		SiteID: siteID, Cfg: cfg, Token: tok, DB: db, Log: log, Fac: fac,
		locks: newPayerLocks(cfg.MaxInflightPerPayer), aborts: access.NewWindowCounter(AbortWindow),
		key: key, now: time.Now,
	}
	for _, rc := range cfg.Rules {
		r := &Rule{X402Rule: rc, methods: map[string]bool{}}
		for _, m := range rc.Methods {
			r.methods[strings.ToUpper(m)] = true
		}
		e.Rules = append(e.Rules, r)
	}
	return e, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		k, err := hex.DecodeString(strings.TrimSpace(string(b)))
		if err != nil || len(k) < 32 {
			return nil, fmt.Errorf("%s: expected at least 32 hex-encoded bytes", path)
		}
		return k, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(k)+"\n"), 0o600); err != nil {
		return nil, err
	}
	return k, nil
}

// pathCandidates returns canonicalized path variants for rule matching
// (collapsing "//", "." and "..", plus ".md" mirror base paths with and without
// a trailing slash).
func pathCandidates(rawPath string) []string {
	hadSlash := strings.HasSuffix(rawPath, "/")
	clean := stdpath.Clean("/" + rawPath)
	cands := []string{clean}
	if hadSlash && clean != "/" {
		cands = append(cands, clean+"/")
	}
	if strings.HasSuffix(clean, ".md") {
		base := strings.TrimSuffix(clean, ".md")
		if base == "/index" {
			cands = append(cands, "/", "/index", "/index/")
		} else if base != "" {
			cands = append(cands, base)
			if base != "/" {
				cands = append(cands, base+"/")
			}
			if strings.HasSuffix(base, "/index") {
				cands = append(cands, strings.TrimSuffix(base, "/index"), strings.TrimSuffix(base, "index"))
			}
		}
	}
	return cands
}

func ruleMatchesPath(r *Rule, cands []string) bool {
	if r.MatchPath == "" {
		return false
	}
	pat := r.MatchPath
	exactTrim := ""
	if !strings.Contains(pat, "*") && strings.HasSuffix(pat, "/") && pat != "/" {
		exactTrim = strings.TrimSuffix(pat, "/")
	}
	for _, p := range cands {
		if p == "" {
			continue
		}
		if globMatch(pat, p) || (exactTrim != "" && p == exactTrim) {
			return true
		}
	}
	return false
}

// MatchHTTP returns the rule for an HTTP request, or nil. The request path is
// canonicalized (collapsing "//", "." and "..") and Markdown variants (".md"
// suffix, both with and without a trailing slash) are checked so a paid route
// cannot be bypassed through path tricks or mirrors.
func (e *Engine) MatchHTTP(method, rawPath string) *Rule {
	method = strings.ToUpper(method)
	cands := pathCandidates(rawPath)
	for _, r := range e.Rules {
		if !r.methods[method] {
			continue
		}
		if ruleMatchesPath(r, cands) {
			return r
		}
	}
	return nil
}

// AllowedMethodsForPath returns the sorted unique list of HTTP methods allowed
// across all x402 rules matching rawPath, or nil if no rule matches rawPath.
// Used to reject unmatched methods (e.g. POST to a GET-only paid route) with
// 405 Method Not Allowed instead of letting them bypass payment to the origin.
func (e *Engine) AllowedMethodsForPath(rawPath string) []string {
	cands := pathCandidates(rawPath)
	seen := map[string]bool{}
	for _, r := range e.Rules {
		if !ruleMatchesPath(r, cands) {
			continue
		}
		for m := range r.methods {
			seen[m] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

// TooManyAborts reports whether the caller's IP subnet has reached the abort limit.
func (e *Engine) TooManyAborts(ip netip.Addr) bool {
	return ip.IsValid() && e.aborts.Count("net|"+access.Subnet(ip).String()) >= AbortLimit
}

// RecordIPAbort records a malformed or rejected payment attempt for the caller's IP subnet.
func (e *Engine) RecordIPAbort(ip netip.Addr) {
	if ip.IsValid() {
		e.aborts.Add("net|" + access.Subnet(ip).String())
	}
}

// MatchTool returns the rule for an MCP tool, or nil.
func (e *Engine) MatchTool(name string) *Rule {
	for _, r := range e.Rules {
		if r.MatchMCPTool != "" && globMatch(r.MatchMCPTool, name) {
			return r
		}
	}
	return nil
}

// Offer builds the offer of rule for a resource URL.
func (e *Engine) Offer(r *Rule, resource string) Offer {
	return BuildOffer(e.Token, e.Cfg.PayTo, r.AmountAtomic, e.Cfg.MaxTimeoutSeconds, r.SettleFirst(), resource, r.Description, r.MimeType)
}

// USDMicros converts an amount of the configured token to USD micros (telemetry).
func (e *Engine) USDMicros(amount string) int64 { return AtomicToUSDMicros(amount, e.Token.Decimals) }

// Failure is a payment failure mapped to a transport response.
type Failure struct {
	Status     int    // 400, 402, 429, 502
	Reason     string // x402 reason code or AgentGate code
	RetryAfter int
	// Settle is set for settlement failures (sent as PAYMENT-RESPONSE).
	Settle *x402.SettleResponse
	// Voucher is set when a settlement is pending: it becomes redeemable once the
	// payment is confirmed.
	Voucher string
}

func (f *Failure) Error() string { return f.Reason }

// Charge is a payment in progress.
type Charge struct {
	Payment   *Payment
	Offer     Offer
	Rule      *Rule
	ReceiptID int64
	reqs      []byte
	release   func()
	route     string
	bodyHash  string
	once      sync.Once
}

// Release frees the per-payer slot. Safe to call more than once.
func (c *Charge) Release() {
	c.once.Do(func() {
		if c.release != nil {
			c.release()
		}
	})
}

// Begin runs every check that precedes the upstream call: offer match, signature
// lifetime window, abort limit, per-payer serialization, replay protection and
// facilitator /verify. On success the caller holds the payer slot until Release.
func (e *Engine) Begin(ctx context.Context, p *Payment, o Offer, r *Rule, route, bodyHash string, ip netip.Addr) (*Charge, *Failure) {
	if reason := p.Match(o); reason != "" {
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reason}
	}
	now := e.now()
	if p.ValidAfter() > now.Add(ClockSkew).Unix() {
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonValidAfter}
	}
	// SPEC §5.3.2: now + upstream_timeout + settle grace + clock skew <= validBefore.
	// For settle_first the upstream call happens after settlement.
	need := SettleGrace + ClockSkew
	if !r.SettleFirst() {
		need += e.Cfg.UpstreamTimeout.D()
	}
	if now.Add(need).Unix() > p.ValidBefore() {
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonValidBefore}
	}
	payerKey := e.Token.Network + "|" + strings.ToLower(e.Token.Asset) + "|" + p.Payer()
	if e.aborts.Count("payer|"+payerKey) >= AbortLimit || (ip.IsValid() && e.aborts.Count("net|"+access.Subnet(ip).String()) >= AbortLimit) {
		return nil, &Failure{Status: http.StatusTooManyRequests, Reason: "too_many_aborted_requests", RetryAfter: int(AbortWindow.Seconds())}
	}
	release, ok := e.locks.acquire(ctx, payerKey, QueueWait)
	if !ok {
		return nil, &Failure{Status: http.StatusTooManyRequests, Reason: "payer_busy", RetryAfter: 10}
	}
	c := &Charge{Payment: p, Offer: o, Rule: r, release: release, route: route, bodyHash: bodyHash}
	reqs, err := p.Requirements(o)
	if err != nil {
		c.Release()
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonNoMatch}
	}
	c.reqs = reqs
	id, err := e.insertReceipt(ctx, p, o, route, bodyHash, reqs)
	if err != nil {
		c.Release()
		if errors.Is(err, errReplay) {
			return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonNonceUsed}
		}
		e.Log.Error("x402: receipt insert failed", zap.Error(err))
		return nil, &Failure{Status: http.StatusInternalServerError, Reason: "internal_error"}
	}
	c.ReceiptID = id
	vr, err := e.verify(ctx, p, reqs)
	if err != nil {
		e.finish(c, StateAborted, "", "verify: "+err.Error())
		c.Release()
		e.Log.Warn("x402: facilitator /verify failed", zap.Error(err))
		return nil, &Failure{Status: http.StatusBadGateway, Reason: "facilitator_unavailable"}
	}
	if !vr.IsValid {
		e.finish(c, StateAborted, "", "verify: "+vr.InvalidReason)
		// Throttle only by caller IP subnet before the payer signature is verified,
		// so forged payloads cannot DoS an innocent wallet address.
		e.RecordIPAbort(ip)
		c.Release()
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: nonEmpty(vr.InvalidReason, "payment_invalid")}
	}
	lease := e.Cfg.UpstreamTimeout.D() + settleLease
	e.setState(ctx, id, StateVerifiedInflight, "", "", lease)
	return c, nil
}

// Settle settles the charge. On success the receipt is settled. A settlement that is
// still pending after one retry leaves the receipt in settlement_pending and returns a
// Failure carrying a retry voucher that becomes redeemable once the payment confirms.
func (e *Engine) Settle(ctx context.Context, c *Charge) (*x402.SettleResponse, *Failure) {
	e.setState(ctx, c.ReceiptID, StateSettling, "", "", settleLease)
	sr, err := e.settle(ctx, c.Payment.Raw, c.reqs)
	if err == nil && isPending(sr) {
		// Retry once with the identical payload, as the Go reference server does.
		if sr2, err2 := e.settle(ctx, c.Payment.Raw, c.reqs); err2 == nil {
			sr = sr2
		}
	}
	payer, network := c.Payment.Payer(), e.Token.Network
	switch {
	case err != nil:
		// Unknown outcome: the transaction may have been broadcast. Reconcile later.
		e.Log.Warn("x402: facilitator /settle failed in transit", zap.Error(err), zap.Int64("receipt", c.ReceiptID))
		e.setState(ctx, c.ReceiptID, StateSettlementPending, "", "settle transport: "+err.Error(), 0)
		v, _ := e.IssueVoucher(ctx, c.ReceiptID, payer, c.route, c.bodyHash)
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonSettlementPending,
			Settle: FailureResponse(reasonSettlementPending, payer, network), Voucher: v}
	case sr.Success:
		e.finish(c, StateSettled, sr.Transaction, "")
		if sr.Payer == "" {
			sr.Payer = c.Payment.Auth.From
		}
		return sr, nil
	case isPending(sr):
		e.setState(ctx, c.ReceiptID, StateSettlementPending, sr.Transaction, reasonSettlementPending, 0)
		v, _ := e.IssueVoucher(ctx, c.ReceiptID, payer, c.route, c.bodyHash)
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: reasonSettlementPending, Settle: sr, Voucher: v}
	default:
		e.finish(c, StateFailedSettle, sr.Transaction, "settle: "+sr.ErrorReason)
		if sr.Payer == "" {
			sr.Payer = c.Payment.Auth.From
		}
		if sr.Network == "" {
			sr.Network = x402.Network(network)
		}
		return nil, &Failure{Status: http.StatusPaymentRequired, Reason: nonEmpty(sr.ErrorReason, "settlement_failed"), Settle: sr}
	}
}

// Abort marks a verified charge as aborted without settlement (upstream failure).
// countable failures (upstream 4xx/5xx) count against the free-abort limit.
func (e *Engine) Abort(c *Charge, detail string, countable bool, ip netip.Addr) {
	e.finish(c, StateAborted, "", detail)
	if countable {
		payerKey := e.Token.Network + "|" + strings.ToLower(e.Token.Asset) + "|" + c.Payment.Payer()
		e.aborts.Add("payer|" + payerKey)
		if ip.IsValid() {
			e.aborts.Add("net|" + access.Subnet(ip).String())
		}
	}
}

func isPending(sr *x402.SettleResponse) bool {
	return sr != nil && !sr.Success && sr.ErrorReason == reasonSettlementPending && sr.Transaction != ""
}

func (e *Engine) verify(ctx context.Context, p *Payment, reqs []byte) (*x402.VerifyResponse, error) {
	vr, err := e.Fac.Verify(ctx, p.Raw, reqs)
	var ve *x402.VerifyError
	if errors.As(err, &ve) {
		return &x402.VerifyResponse{IsValid: false, InvalidReason: ve.InvalidReason, Payer: ve.Payer}, nil
	}
	if err != nil {
		return nil, err
	}
	if vr == nil {
		return nil, errors.New("empty verify response")
	}
	return vr, nil
}

func (e *Engine) settle(ctx context.Context, payload, reqs []byte) (*x402.SettleResponse, error) {
	sr, err := e.Fac.Settle(ctx, payload, reqs)
	var se *x402.SettleError
	if errors.As(err, &se) {
		return &x402.SettleResponse{Success: false, ErrorReason: se.ErrorReason, Payer: se.Payer, Network: se.Network, Transaction: se.Transaction}, nil
	}
	if err != nil {
		return nil, err
	}
	if sr == nil {
		return nil, errors.New("empty settle response")
	}
	return sr, nil
}

var errReplay = errors.New("payment nonce already used")

// insertReceipt records the payment. The UNIQUE (network, asset, payer, nonce) key is
// the replay protection: a nonce may only be reused when its earlier attempt ended
// without on-chain settlement (aborted or failed_settle) and is not in flight.
func (e *Engine) insertReceipt(ctx context.Context, p *Payment, o Offer, route, bodyHash string, reqs []byte) (int64, error) {
	now := store.Now()
	lease := now + int64((e.Cfg.UpstreamTimeout.D() + settleLease).Seconds())
	asset := strings.ToLower(o.V2.Asset)
	var id int64
	err := e.DB.Tx(ctx, func(tx *sql.Tx) error {
		var state string
		err := tx.QueryRowContext(ctx, `SELECT id, state FROM payment_receipts WHERE network=? AND asset=? AND payer_address=? AND client_nonce=?`,
			o.V2.Network, asset, p.Payer(), p.Nonce()).Scan(&id, &state)
		switch {
		case err == sql.ErrNoRows:
			res, err := tx.ExecContext(ctx, `INSERT INTO payment_receipts (network, asset, payer_address, client_nonce, pay_to, amount_atomic, state, route_target, lease_expires_at, created_at, updated_at)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`, o.V2.Network, asset, p.Payer(), p.Nonce(), strings.ToLower(o.V2.PayTo), o.V2.Amount, StateVerifying, route, lease, now, now)
			if err != nil {
				return err
			}
			id, _ = res.LastInsertId()
		case err != nil:
			return err
		case state == StateAborted || state == StateFailedSettle:
			if _, err := tx.ExecContext(ctx, `UPDATE payment_receipts SET state=?, route_target=?, lease_expires_at=?, error_detail=NULL, tx_hash=NULL, updated_at=? WHERE id=?`,
				StateVerifying, route, lease, now, id); err != nil {
				return err
			}
		default:
			return errReplay
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO receipt_payloads (receipt_id, x402_version, payload_json, requirements_json, req_body_hash, created_at)
			VALUES (?,?,?,?,?,?) ON CONFLICT(receipt_id) DO UPDATE SET x402_version=excluded.x402_version, payload_json=excluded.payload_json,
			requirements_json=excluded.requirements_json, req_body_hash=excluded.req_body_hash, settle_attempts=0`,
			id, p.Version, string(p.Raw), string(reqs), bodyHash, now)
		return err
	})
	return id, err
}

func (e *Engine) setState(ctx context.Context, id int64, state, tx, detail string, lease time.Duration) {
	now := store.Now()
	_, err := e.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE payment_receipts SET state=?, tx_hash=COALESCE(NULLIF(?, ''), tx_hash),
		error_detail=NULLIF(?, ''), lease_expires_at=?, updated_at=? WHERE id=?`,
		state, tx, truncate(detail, 300), now+int64(lease.Seconds()), now, id)
	if err != nil {
		e.Log.Error("x402: receipt update failed", zap.Int64("receipt", id), zap.String("state", state), zap.Error(err))
	}
}

// finish moves a receipt to a terminal state and drops its stored payload.
func (e *Engine) finish(c *Charge, state, tx, detail string) {
	ctx := context.Background()
	e.setState(ctx, c.ReceiptID, state, tx, detail, 0)
	if _, err := e.DB.ExecContext(ctx, `DELETE FROM receipt_payloads WHERE receipt_id=?`, c.ReceiptID); err != nil {
		e.Log.Warn("x402: payload cleanup failed", zap.Error(err))
	}
}

// ---- Retry vouchers (SPEC §5.3 settle_first step 3) ----

// Voucher is an active retry voucher.
type Voucher struct {
	ID        string
	ReceiptID int64
	Payer     string
	Route     string
	BodyHash  string
}

// IdempotencyKey is the deterministic upstream key for a receipt.
func IdempotencyKey(receiptID int64) string { return fmt.Sprintf("agw_rcpt_%d", receiptID) }

// IssueVoucher creates (or returns the existing) voucher for a receipt and returns
// its signed token.
func (e *Engine) IssueVoucher(ctx context.Context, receiptID int64, payer, route, bodyHash string) (string, error) {
	now := store.Now()
	idb := make([]byte, 16)
	if _, err := rand.Read(idb); err != nil {
		return "", err
	}
	id := hex.EncodeToString(idb)
	exp := now + int64(e.Cfg.VoucherTTLHours)*3600
	var vid string
	err := e.DB.Tx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT voucher_id FROM retry_vouchers WHERE receipt_id=?`, receiptID).Scan(&vid); err == nil {
			_, err := tx.ExecContext(ctx, `UPDATE retry_vouchers SET status='active', lease_expires_at=0, expires_at=? WHERE voucher_id=? AND status IN ('active', 'redeeming')`, exp, vid)
			return err
		}
		vid = id
		_, err := tx.ExecContext(ctx, `INSERT INTO retry_vouchers (voucher_id, receipt_id, payer_address, route_target, req_body_hash, status, expires_at, created_at)
			VALUES (?,?,?,?,?,'active',?,?)`, id, receiptID, strings.ToLower(payer), route, bodyHash, exp, now)
		return err
	})
	if err != nil {
		e.Log.Error("x402: voucher issue failed", zap.Error(err))
		return "", err
	}
	return e.signVoucher(vid), nil
}

func (e *Engine) signVoucher(id string) string {
	m := hmac.New(sha256.New, e.key)
	m.Write([]byte("agentgate-voucher-v1|" + e.SiteID + "|" + id))
	return "agv1." + id + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (e *Engine) parseVoucher(tok string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(tok), ".")
	if len(parts) != 3 || parts[0] != "agv1" || len(parts[1]) != 32 {
		return "", false
	}
	want := e.signVoucher(parts[1])
	return parts[1], hmac.Equal([]byte(want), []byte(strings.TrimSpace(tok)))
}

// ClaimVoucher atomically validates and claims an active voucher for redemption.
// While claimed (status = 'redeeming'), concurrent retries and refund requests are
// rejected until MarkRedeemed or ReleaseVoucher completes.
func (e *Engine) ClaimVoucher(ctx context.Context, tok, route, bodyHash string) (*Voucher, *Failure) {
	id, ok := e.parseVoucher(tok)
	if !ok {
		return nil, &Failure{Status: http.StatusBadRequest, Reason: "invalid_retry_voucher"}
	}
	v := &Voucher{ID: id}
	var fail *Failure
	now := store.Now()
	lease := now + int64(e.Cfg.UpstreamTimeout.D().Seconds()) + 30
	err := e.DB.Tx(ctx, func(tx *sql.Tx) error {
		var status, state string
		var exp, leaseExp int64
		err := tx.QueryRowContext(ctx, `SELECT v.receipt_id, v.payer_address, v.route_target, v.req_body_hash, v.status, v.expires_at, v.lease_expires_at, r.state
			FROM retry_vouchers v JOIN payment_receipts r ON r.id = v.receipt_id WHERE v.voucher_id=?`, id).
			Scan(&v.ReceiptID, &v.Payer, &v.Route, &v.BodyHash, &status, &exp, &leaseExp, &state)
		if err != nil {
			fail = &Failure{Status: http.StatusBadRequest, Reason: "invalid_retry_voucher"}
			return nil
		}
		switch {
		case status == "redeeming" && leaseExp > now:
			fail = &Failure{Status: http.StatusConflict, Reason: "retry_voucher_in_use", RetryAfter: 5}
			return nil
		case status != "active" && status != "redeeming":
			fail = &Failure{Status: http.StatusGone, Reason: "retry_voucher_" + status}
			return nil
		case exp <= now:
			fail = &Failure{Status: http.StatusGone, Reason: "retry_voucher_expired"}
			return nil
		case state == StateSettlementPending:
			fail = &Failure{Status: http.StatusPaymentRequired, Reason: reasonSettlementPending, RetryAfter: 30}
			return nil
		case state != StateSettled:
			fail = &Failure{Status: http.StatusPaymentRequired, Reason: "settlement_failed"}
			return nil
		case route != "" && v.Route != route:
			fail = &Failure{Status: http.StatusConflict, Reason: "retry_voucher_route_mismatch"}
			return nil
		case v.BodyHash != bodyHash:
			fail = &Failure{Status: http.StatusConflict, Reason: "retry_voucher_body_mismatch"}
			return nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE retry_vouchers SET status='redeeming', lease_expires_at=?
			WHERE voucher_id=? AND (status='active' OR (status='redeeming' AND lease_expires_at <= ?))`, lease, id, now)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			fail = &Failure{Status: http.StatusConflict, Reason: "retry_voucher_in_use", RetryAfter: 5}
		}
		return nil
	})
	if err != nil {
		e.Log.Error("x402: voucher claim failed", zap.Error(err))
		return nil, &Failure{Status: http.StatusInternalServerError, Reason: "internal_error"}
	}
	if fail != nil {
		return nil, fail
	}
	return v, nil
}

// ReleaseVoucher returns a claimed voucher back to active when the upstream failed
// and the caller may retry or request a refund.
func (e *Engine) ReleaseVoucher(ctx context.Context, id string) {
	if _, err := e.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE retry_vouchers SET status='active', lease_expires_at=0 WHERE voucher_id=? AND status='redeeming'`, id); err != nil {
		e.Log.Error("x402: voucher release failed", zap.Error(err))
	}
}

// MarkRedeemed closes a voucher after the upstream answered without a 5xx.
func (e *Engine) MarkRedeemed(ctx context.Context, id string) {
	if _, err := e.DB.ExecContext(context.WithoutCancel(ctx), `UPDATE retry_vouchers SET status='redeemed', lease_expires_at=0 WHERE voucher_id=? AND status IN ('active', 'redeeming')`, id); err != nil {
		e.Log.Error("x402: voucher redeem failed", zap.Error(err))
	}
}

// MoveReceiptToRefund records a settled or unconfirmed receipt directly in
// refund_ledger and closes any open retry voucher for it.
func (e *Engine) MoveReceiptToRefund(ctx context.Context, receiptID int64, reason string) (int64, error) {
	var ledgerID int64
	err := e.DB.Tx(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		var network, asset, payer, amount, state string
		var txHash sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT network, asset, payer_address, amount_atomic, tx_hash, state
			FROM payment_receipts WHERE id=?`, receiptID).Scan(&network, &asset, &payer, &amount, &txHash, &state)
		if err != nil {
			return err
		}
		if state != StateSettled && state != StateSettlementPending {
			return ErrVoucherNotRefundable
		}
		now := store.Now()
		res, err := tx.ExecContext(ctx, `INSERT INTO refund_ledger (receipt_id, network, asset, payer_address, amount_atomic, original_tx, reason, status, created_at)
			VALUES (?,?,?,?,?,?,?,'refund_due',?) ON CONFLICT(receipt_id) DO NOTHING`, receiptID, network, asset, payer, amount, txHash, reason, now)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE retry_vouchers SET status='moved_to_refund', lease_expires_at=0 WHERE receipt_id=? AND status IN ('active', 'redeeming')`, receiptID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM receipt_payloads WHERE receipt_id=?`, receiptID); err != nil {
			return err
		}
		ledgerID, _ = res.LastInsertId()
		if n, _ := res.RowsAffected(); n == 0 {
			_ = tx.QueryRowContext(ctx, `SELECT id FROM refund_ledger WHERE receipt_id=?`, receiptID).Scan(&ledgerID)
		}
		return nil
	})
	return ledgerID, err
}

// ErrVoucherNotRefundable is returned when a voucher cannot be moved to the refund ledger.
var ErrVoucherNotRefundable = errors.New("voucher is not active or its payment is not settled")

// RequestRefund moves an active voucher of a settled payment into the refund ledger
// (reason client_requested_refund).
func (e *Engine) RequestRefund(ctx context.Context, tok string) (int64, error) {
	id, ok := e.parseVoucher(tok)
	if !ok {
		return 0, ErrVoucherNotRefundable
	}
	var ledgerID int64
	err := e.DB.Tx(ctx, func(tx *sql.Tx) error {
		var ok bool
		var err error
		ledgerID, ok, err = moveToRefund(ctx, tx, id, "client_requested_refund")
		if err != nil {
			return err
		}
		if !ok {
			return ErrVoucherNotRefundable
		}
		return nil
	})
	return ledgerID, err
}

// moveToRefund converts an active voucher of a settled receipt into a refund_due entry.
func moveToRefund(ctx context.Context, tx *sql.Tx, voucherID, reason string) (int64, bool, error) {
	var receiptID int64
	var network, asset, payer, amount, state string
	var txHash sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT r.id, r.network, r.asset, r.payer_address, r.amount_atomic, r.tx_hash, r.state
		FROM retry_vouchers v JOIN payment_receipts r ON r.id = v.receipt_id WHERE v.voucher_id=? AND v.status='active'`, voucherID).
		Scan(&receiptID, &network, &asset, &payer, &amount, &txHash, &state)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if state != StateSettled {
		return 0, false, nil
	}
	now := store.Now()
	res, err := tx.ExecContext(ctx, `INSERT INTO refund_ledger (receipt_id, network, asset, payer_address, amount_atomic, original_tx, reason, status, created_at)
		VALUES (?,?,?,?,?,?,?,'refund_due',?) ON CONFLICT(receipt_id) DO NOTHING`, receiptID, network, asset, payer, amount, txHash, reason, now)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE retry_vouchers SET status='moved_to_refund' WHERE voucher_id=?`, voucherID); err != nil {
		return 0, false, err
	}
	id, _ := res.LastInsertId()
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.QueryRowContext(ctx, `SELECT id FROM refund_ledger WHERE receipt_id=?`, receiptID).Scan(&id)
	}
	return id, true, nil
}

// ---- per-payer semaphore (SPEC §5.3.1) ----

type payerLocks struct {
	mu   sync.Mutex
	cap  int
	sems map[string]*payerSem
}

type payerSem struct {
	ch   chan struct{}
	refs int
}

func newPayerLocks(capacity int) *payerLocks {
	if capacity < 1 {
		capacity = 1
	}
	return &payerLocks{cap: capacity, sems: map[string]*payerSem{}}
}

// acquire takes a slot for key, waiting up to wait. The returned release must be
// called exactly once when ok is true.
func (l *payerLocks) acquire(ctx context.Context, key string, wait time.Duration) (func(), bool) {
	l.mu.Lock()
	s := l.sems[key]
	if s == nil {
		s = &payerSem{ch: make(chan struct{}, l.cap)}
		l.sems[key] = s
	}
	s.refs++
	l.mu.Unlock()
	unref := func() {
		l.mu.Lock()
		s.refs--
		if s.refs == 0 {
			delete(l.sems, key)
		}
		l.mu.Unlock()
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case s.ch <- struct{}{}:
		return func() { <-s.ch; unref() }, true
	case <-t.C:
	case <-ctx.Done():
	}
	unref()
	return nil, false
}

// ---- helpers ----

func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// HashBody returns the hex SHA-256 of a request body ("" for an empty body).
func HashBody(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func globMatch(pattern, p string) bool { return gateway.GlobMatch(pattern, p) }
