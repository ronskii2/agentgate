package commerce

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestFeedPushCreatesFeedAndUpsertsInBatches(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	var upserted int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer feed-token" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/feeds":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in["target_country"] != "US" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"type":"invalid_request","code":"invalid_target_country","message":"bad"}`))
				return
			}
			w.WriteHeader(201)
			_, _ = w.Write([]byte(`{"id":"feed_8f3K2x","target_country":"US","updated_at":"2026-03-01T00:00:00Z"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/feeds/feed_8f3K2x/products":
			var in struct {
				Products []map[string]any `json:"products"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			upserted += len(in.Products)
			_, _ = w.Write([]byte(`{"id":"feed_8f3K2x","accepted":true}`))
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"type":"invalid_request","code":"feed_not_found","message":"Feed not found","param":"id"}`))
		}
	}))
	defer srv.Close()
	products := []map[string]any{{"id": "p1"}, {"id": "p2"}, {"id": "p3"}}
	f := &FeedPush{BaseURL: srv.URL + "/v1/", Token: "feed-token", TargetCountry: "us", BatchSize: 2, Client: srv.Client()}
	res, err := f.Push(context.Background(), products)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.FeedID != "feed_8f3K2x" || res.Products != 3 || res.Batches != 2 || upserted != 3 {
		t.Fatalf("result %+v upserted %d calls %v", res, upserted, calls)
	}
	// Unknown feed id: the API error code is surfaced.
	f = &FeedPush{BaseURL: srv.URL + "/v1", FeedID: "feed_missing", Token: "feed-token", Client: srv.Client()}
	if _, err := f.Push(context.Background(), products); err == nil || !strings.Contains(err.Error(), "feed_not_found") {
		t.Fatalf("missing feed: %v", err)
	}
	f = &FeedPush{BaseURL: "http://feeds.example", Client: srv.Client()}
	if _, err := f.Push(context.Background(), products); err == nil {
		t.Fatal("plain http must be refused")
	}
	if _, err := (&FeedPush{BaseURL: srv.URL, Client: srv.Client()}).Push(context.Background(), []map[string]any{}); err == nil {
		t.Fatal("empty catalog must be refused")
	}
}
