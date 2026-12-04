package commerce

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/ronskii2/agentgate/internal/store"
)

// Inbound order webhooks: WooCommerce (wc3/_webhooks.md; digest §3.5) and the
// generic "webhook" driver (docs/drivers/webhook.md). Both update the orders row and
// enqueue the platform notification in one transaction.

const (
	// WooWebhookPath and MerchantWebhookPath are served on every site with the
	// matching driver.
	WooWebhookPath      = "/_agentgate/webhooks/woocommerce"
	MerchantWebhookPath = "/_agentgate/webhooks/merchant"
)

// ServeWooWebhook handles POST /_agentgate/webhooks/woocommerce.
func (c *Core) ServeWooWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := readBody(r)
	if err != nil || len(body) > maxBody {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	secret := os.Getenv(c.Cfg.WooCommerce.WebhookSecretEnv)
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-WC-Webhook-Signature"))
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	if secret == "" || !hmac.Equal(sig, m.Sum(nil)) {
		c.Log.Warn("commerce: rejected WooCommerce webhook with a bad signature")
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// Ignore webhooks for non-order resources (e.g. product/coupon deletion) so
	// deleting product #101 can never cancel order #101.
	if res := strings.TrimSpace(r.Header.Get("X-WC-Webhook-Resource")); res != "" && !strings.EqualFold(res, "order") {
		w.WriteHeader(http.StatusOK)
		return
	}
	if topic := strings.TrimSpace(r.Header.Get("X-WC-Webhook-Topic")); topic != "" && !strings.HasPrefix(strings.ToLower(topic), "order.") {
		w.WriteHeader(http.StatusOK)
		return
	}
	deliveryID := r.Header.Get("X-WC-Webhook-Delivery-ID")
	var o struct {
		ID      int64  `json:"id"`
		Status  string `json:"status"`
		Refunds []struct {
			ID    int64  `json:"id"`
			Total string `json:"total"`
		} `json:"refunds"`
		Currency string `json:"currency"`
	}
	// A correctly signed but unparseable body (e.g. the creation ping) is
	// acknowledged so that WooCommerce does not disable the webhook.
	if json.Unmarshal(body, &o) != nil || o.ID == 0 {
		w.WriteHeader(http.StatusOK)
		return
	}
	minor := MinorUnit(o.Currency)
	refunds := func() (out []Tracking) {
		for _, rf := range o.Refunds {
			v, err := ParseDecimal(strings.TrimPrefix(rf.Total, "-"), minor)
			if err == nil && v > 0 {
				out = append(out, Tracking{Kind: "refund", AmountMinor: v, Number: "wc_refund_" + strconv.FormatInt(rf.ID, 10)})
			}
		}
		return
	}()
	status := wooStatus(o.Status)
	upstreamID := strconv.FormatInt(o.ID, 10)
	err = c.updateOrderDedup(r.Context(), upstreamID, "woocommerce", deliveryID, func(ord *Order) (string, bool) {
		return applyUpstream(ord, status, nil, refunds)
	})
	if errors.Is(err, errOrderPending) {
		// WooCommerce does not retry 5xx webhooks and disables a webhook after 5
		// consecutive failures. Stash the update in kv so finish() applies it
		// atomically once the order row is created, and acknowledge with 202.
		pw := pendingWooWebhook{DeliveryID: deliveryID, Status: status, Refunds: refunds}
		if b, merr := json.Marshal(pw); merr == nil {
			_ = c.DB.SetKV(r.Context(), pendingWooKey(upstreamID), string(b))
		}
		c.Log.Info("commerce: WooCommerce webhook arrived while session is still processing; buffered and acknowledging 202", zap.Int64("order", o.ID))
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if err != nil {
		c.Log.Error("commerce: applying WooCommerce order update failed", zap.Int64("order", o.ID), zap.Error(err))
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

type pendingWooWebhook struct {
	DeliveryID string     `json:"delivery_id,omitempty"`
	Status     string     `json:"status,omitempty"`
	Refunds    []Tracking `json:"refunds,omitempty"`
}

func pendingWooKey(upstreamOrderID string) string { return "pending_woo:" + upstreamOrderID }

func wooStatus(s string) string {
	switch s {
	case "completed":
		return OrderShipped
	case "cancelled", "failed", "trash":
		return OrderCanceled
	case "refunded":
		return OrderRefunded
	case "processing", "on-hold":
		return OrderProcessing
	}
	return ""
}

// applyUpstream merges an upstream status, tracking and refunds into an order and
// returns the outbox event label.
func applyUpstream(o *Order, status string, track *Tracking, refunds []Tracking) (string, bool) {
	changed := false
	event := EventUpdated
	now := store.Now()
	for _, rf := range refunds {
		dup := false
		for _, t := range o.Tracking {
			if t.Kind == "refund" && t.Number == rf.Number {
				dup = true
			}
		}
		if !dup {
			rf.OccurredAt = now
			o.Tracking = append(o.Tracking, rf)
			changed, event = true, EventRefunded
		}
	}
	if track != nil && (track.Number != "" || track.URL != "") {
		dup := false
		for _, t := range o.Tracking {
			if t.Kind == "" && t.Number == track.Number && t.Status == track.Status {
				dup = true
			}
		}
		if !dup {
			track.OccurredAt = now
			o.Tracking = append(o.Tracking, *track)
			changed = true
			if event != EventRefunded {
				event = EventShipped
			}
		}
	}
	if status != "" && status != o.Status && o.Status != OrderRefunded {
		// Terminal canceled orders never revert to processing/shipped/delivered;
		// delivered/shipped never go back to processing.
		if !(o.Status == OrderCanceled && status != OrderRefunded) &&
			!(status == OrderProcessing && (o.Status == OrderShipped || o.Status == OrderDelivered)) &&
			!(status == OrderShipped && o.Status == OrderDelivered) {
			o.Status = status
			changed = true
			switch status {
			case OrderShipped, OrderDelivered:
				if event == EventUpdated {
					event = EventShipped
				}
			case OrderRefunded:
				event = EventRefunded
			}
		}
	}
	return event, changed
}

// MerchantEvent is the body of a generic-driver order update.
type MerchantEvent struct {
	EventID  string `json:"event_id"`
	OrderID  string `json:"order_id"`
	Status   string `json:"status"` // processing | shipped | delivered | canceled | refunded
	Tracking *struct {
		Carrier string `json:"carrier"`
		Number  string `json:"tracking_number"`
		URL     string `json:"tracking_url"`
	} `json:"tracking"`
	Refund *struct {
		ID          string `json:"refund_id"`
		AmountMinor int64  `json:"amount_minor"`
	} `json:"refund"`
}

// ServeMerchantWebhook handles POST /_agentgate/webhooks/merchant (generic driver).
func (c *Core) ServeMerchantWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := readBody(r)
	if err != nil || len(body) > maxBody {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if !VerifyHMAC([]byte(os.Getenv(c.Cfg.Webhook.SecretEnv)), r.Header.Get(SignatureHeader), body, time.Now(), 5*time.Minute) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_signature"})
		return
	}
	var ev MerchantEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.EventID == "" || ev.OrderID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "event_id and order_id are required"})
		return
	}
	switch ev.Status {
	case "", OrderProcessing, OrderShipped, OrderDelivered, OrderCanceled, OrderRefunded:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("unknown status %q", ev.Status)})
		return
	}
	err = c.updateOrderDedup(r.Context(), ev.OrderID, "merchant", ev.EventID, func(o *Order) (string, bool) {
		var tr *Tracking
		if ev.Tracking != nil {
			st := OrderShipped
			if ev.Status == OrderDelivered {
				st = OrderDelivered
			}
			tr = &Tracking{Carrier: ev.Tracking.Carrier, Number: ev.Tracking.Number, URL: ev.Tracking.URL, Status: st}
		}
		var refunds []Tracking
		if ev.Refund != nil && ev.Refund.AmountMinor > 0 {
			id := ev.Refund.ID
			if id == "" {
				id = ev.EventID
			}
			refunds = append(refunds, Tracking{Kind: "refund", AmountMinor: ev.Refund.AmountMinor, Number: id})
		}
		return applyUpstream(o, ev.Status, tr, refunds)
	})
	if errors.Is(err, errOrderPending) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "order_pending"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"received": true})
}
