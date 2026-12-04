package commerce

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/netguard"
	"github.com/ronskii2/agentgate/internal/store"
)

// Transactional outbox for platform order notifications (SPEC §4.6, §5.5;
// SPEC_LOCK_NOTES A4, U6). Rows are inserted in the transaction that changes the
// order; the dispatcher delivers them with retries and moves them to dead_letter
// after outboxMaxAttempts.

// Internal event labels (webhook_outbox.event_type, SPEC §4).
const (
	EventCreated  = "order.created"
	EventUpdated  = "order.updated"
	EventShipped  = "order.shipped"
	EventRefunded = "order.refunded"
)

const (
	outboxMaxAttempts = 15
	outboxBaseDelay   = 30 * time.Second
	outboxMaxDelay    = 3 * time.Hour // 15 attempts complete in ~20.1h, within the 24h PII retention window
	outboxLeaseSecs   = 60
)

// NewWebhookClient builds the HTTP client used for platform webhooks. Platform URLs
// can come from remote profiles, so the client refuses non-public destinations.
// Tests replace it.
var NewWebhookClient = func() *http.Client {
	c := netguard.Client(netguard.Options{Timeout: 15 * time.Second})
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// operatorClient delivers to webhook URLs written in the site configuration
// (acp.webhook_url, ucp.webhook_url). The operator chose them, so private and
// loopback receivers are allowed (SPEC_LOCK_NOTES C6); redirects are not followed.
var operatorClient = &http.Client{Timeout: 15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// clientFor returns the delivery client for a target URL.
func (c *Core) clientFor(target string) *http.Client {
	if target != "" && (target == c.Cfg.ACP.WebhookURL || target == c.Cfg.UCP.WebhookURL) {
		return operatorClient
	}
	return c.webhookClient
}

// Enqueue is the EventFunc of a site: it inserts the order snapshot for the
// session's platform webhook target.
func (c *Core) Enqueue(ctx context.Context, tx *sql.Tx, s *Session, o *Order, event string) error {
	if s.WebhookTarget == "" {
		return nil
	}
	var payload any
	switch s.Protocol {
	case ProtoACP:
		typ := "order_update"
		if event == EventCreated {
			typ = "order_create"
		}
		payload = map[string]any{"type": typ, "data": c.ACPOrder(s, o)}
	case ProtoUCP:
		payload = c.UCPOrder(s, o)
	default:
		return nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	now := store.Now()
	_, err = tx.ExecContext(ctx, `INSERT INTO webhook_outbox (order_id, target_url, event_type, payload_json, next_attempt_at, created_at, webhook_id)
		VALUES (?,?,?,?,?,?,?)`, o.OrderID, s.WebhookTarget, event, string(b), now, now, uuid4())
	return err
}

type outboxRow struct {
	id        int64
	orderID   string
	target    string
	event     string
	payload   []byte
	attempts  int
	protocol  string
	webhookID string
	createdAt int64
}

// DispatchOutbox delivers due webhooks using a database lease so reloads cannot
// send duplicates. It returns the number delivered.
func (c *Core) DispatchOutbox(ctx context.Context) (int, error) {
	now := store.Now()
	var due []outboxRow
	err := c.DB.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT w.id, w.order_id, w.target_url, w.event_type, w.payload_json, w.attempts, o.protocol, coalesce(w.webhook_id, ''), w.created_at
			FROM webhook_outbox w JOIN orders o ON o.order_id = w.order_id
			WHERE w.status = 'pending' AND w.next_attempt_at <= ? AND w.lease_expires_at <= ? ORDER BY w.id LIMIT 50`, now, now)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r outboxRow
			var p string
			if rows.Scan(&r.id, &r.orderID, &r.target, &r.event, &p, &r.attempts, &r.protocol, &r.webhookID, &r.createdAt) == nil {
				r.payload = []byte(p)
				due = append(due, r)
			}
		}
		rows.Close()
		for i := range due {
			if due[i].webhookID == "" {
				due[i].webhookID = uuid4()
			}
			if _, err := tx.ExecContext(ctx, `UPDATE webhook_outbox SET lease_expires_at = ?, webhook_id = ? WHERE id = ?`,
				now+outboxLeaseSecs, due[i].webhookID, due[i].id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if c.webhookClient == nil {
		c.webhookClient = NewWebhookClient()
	}
	delivered := 0
	for _, r := range due {
		if ctx.Err() != nil {
			break
		}
		err := c.deliver(ctx, r)
		now := store.Now()
		if err == nil {
			delivered++
			_, _ = c.DB.ExecContext(ctx, `UPDATE webhook_outbox SET status = 'delivered', delivered_at = ?, attempts = attempts + 1, lease_expires_at = 0 WHERE id = ?`, now, r.id)
			continue
		}
		n := r.attempts + 1
		if n >= outboxMaxAttempts {
			c.Log.Error("commerce: order webhook moved to dead_letter", zap.Int64("outbox_id", r.id), zap.String("order", r.orderID), zap.Error(err))
			_, _ = c.DB.ExecContext(ctx, `UPDATE webhook_outbox SET status = 'dead_letter', attempts = ?, lease_expires_at = 0 WHERE id = ?`, n, r.id)
			continue
		}
		delay := outboxBaseDelay << (n - 1)
		if delay > outboxMaxDelay || delay <= 0 {
			delay = outboxMaxDelay
		}
		c.Log.Warn("commerce: order webhook delivery failed; will retry", zap.Int64("outbox_id", r.id), zap.Int("attempt", n),
			zap.Duration("retry_in", delay), zap.Error(err))
		_, _ = c.DB.ExecContext(ctx, `UPDATE webhook_outbox SET attempts = ?, next_attempt_at = ?, lease_expires_at = 0 WHERE id = ?`, n, now+int64(delay/time.Second), r.id)
	}
	return delivered, nil
}

func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (c *Core) deliver(ctx context.Context, r outboxRow) error {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, r.target, bytes.NewReader(r.payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	now := time.Now()
	switch r.protocol {
	case ProtoACP:
		secret := os.Getenv(c.Cfg.ACP.WebhookSecretEnv)
		if secret == "" {
			return fmt.Errorf("commerce.acp.webhook_secret_env %q is empty", c.Cfg.ACP.WebhookSecretEnv)
		}
		req.Header.Set("Merchant-Signature", SignHMAC([]byte(secret), now.Unix(), r.payload))
		req.Header.Set("Timestamp", now.UTC().Format(time.RFC3339))
		req.Header.Set("Request-Id", fmt.Sprintf("agw_whk_%d_%d", r.id, r.attempts+1))
	case ProtoUCP:
		if c.Signer == nil {
			return fmt.Errorf("no UCP signing key")
		}
		wid := r.webhookID
		if wid == "" {
			wid = uuid4()
		}
		req.Header.Set("Webhook-Id", wid)
		req.Header.Set("Webhook-Timestamp", fmt.Sprint(now.Unix()))
		req.Header.Set("UCP-Agent", `profile="`+c.base()+`/.well-known/ucp"`)
		if err := c.Signer.SignRequest(req, r.payload); err != nil {
			return err
		}
	}
	resp, err := c.clientFor(r.target).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("webhook target answered HTTP %d", resp.StatusCode)
	}
	return nil
}

var errOrderPending = fmt.Errorf("order finalization in progress")

// UpdateOrder applies an upstream order change (WooCommerce or merchant webhook)
// and enqueues the platform notification in the same transaction.
func (c *Core) UpdateOrder(ctx context.Context, upstreamID string, apply func(o *Order) (event string, changed bool)) error {
	return c.updateOrderDedup(ctx, upstreamID, "", "", apply)
}

// updateOrderDedup applies an upstream order change with atomic inbound-webhook
// deduplication inside the same transaction. If the order is not committed yet
// because a checkout session is still processing, it returns errOrderPending
// without marking deliveryID as seen so the webhook sender retries.
func (c *Core) updateOrderDedup(ctx context.Context, upstreamID, source, deliveryID string, apply func(o *Order) (event string, changed bool)) error {
	return c.DB.Tx(ctx, func(tx *sql.Tx) error {
		o, err := loadOrder(ctx, tx, "upstream_order_id", upstreamID)
		if err != nil {
			return err
		}
		if o == nil {
			var inflight int
			_ = tx.QueryRowContext(ctx, `SELECT count(*) FROM checkout_sessions WHERE upstream_order_id = ? AND internal_state = 'processing'`, upstreamID).Scan(&inflight)
			if inflight > 0 {
				return errOrderPending
			}
			return nil
		}
		if source != "" && deliveryID != "" {
			res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO inbound_webhooks (source, delivery_id, received_at) VALUES (?,?,?)`,
				source, deliveryID, store.Now())
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return nil
			}
		}
		event, changed := apply(o)
		if !changed {
			return nil
		}
		if err := saveOrder(ctx, tx, o); err != nil {
			return err
		}
		s, err := loadSession(ctx, tx, o.SessionID)
		if err != nil || s == nil {
			return err
		}
		if c.Events != nil {
			return c.Events(ctx, tx, s, o, event)
		}
		return nil
	})
}
