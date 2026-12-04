package commerce

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// FeedPush pushes the catalog to an agent-hosted ACP Feed API
// (openapi.feed.yaml, 2026-04-17): POST /feeds creates a feed when FeedID is
// empty, then PATCH /feeds/{id}/products upserts products in batches. The Feed API
// is hosted by the agent; merchants call it (SPEC_LOCK_NOTES A1).
type FeedPush struct {
	BaseURL       string // agent Feed API base, e.g. https://feeds.agent.example
	FeedID        string
	Token         string // Bearer token issued by the agent during onboarding
	TargetCountry string // ISO 3166-1 alpha-2, used when creating a feed
	BatchSize     int
	Client        *http.Client
}

// FeedPushResult reports a push.
type FeedPushResult struct {
	FeedID   string
	Created  bool
	Products int
	Batches  int
}

type feedAPIError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Param   string `json:"param,omitempty"`
}

// Push sends products (as produced by Core.FeedProducts) to the Feed API.
func (f *FeedPush) Push(ctx context.Context, products any) (*FeedPushResult, error) {
	b, err := json.Marshal(products)
	if err != nil {
		return nil, err
	}
	var list []json.RawMessage
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("the catalog is empty: nothing to push (run a catalog sync first)")
	}
	base := strings.TrimRight(f.BaseURL, "/")
	if !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("feed API URL must be https")
	}
	res := &FeedPushResult{FeedID: f.FeedID}
	if res.FeedID == "" {
		in := map[string]string{}
		if f.TargetCountry != "" {
			in["target_country"] = strings.ToUpper(f.TargetCountry)
		}
		var meta struct {
			ID string `json:"id"`
		}
		if err := f.call(ctx, http.MethodPost, base+"/feeds", in, http.StatusCreated, &meta); err != nil {
			return nil, fmt.Errorf("create feed: %w", err)
		}
		if meta.ID == "" {
			return nil, fmt.Errorf("create feed: response has no id")
		}
		res.FeedID, res.Created = meta.ID, true
	}
	size := f.BatchSize
	if size <= 0 {
		size = 500
	}
	for i := 0; i < len(list); i += size {
		end := min(i+size, len(list))
		var ack struct {
			ID       string `json:"id"`
			Accepted bool   `json:"accepted"`
		}
		path := base + "/feeds/" + url.PathEscape(res.FeedID) + "/products"
		if err := f.call(ctx, http.MethodPatch, path, map[string]any{"products": list[i:end]}, http.StatusOK, &ack); err != nil {
			return res, fmt.Errorf("upsert products %d-%d: %w", i+1, end, err)
		}
		if !ack.Accepted {
			return res, fmt.Errorf("upsert products %d-%d: the feed API did not accept the batch", i+1, end)
		}
		res.Products += end - i
		res.Batches++
	}
	return res, nil
}

func (f *FeedPush) call(ctx context.Context, method, url string, in any, want int, out any) error {
	body, _ := json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("API-Version", ACPVersion)
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
	resp, err := f.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != want {
		var e feedAPIError
		if json.Unmarshal(raw, &e) == nil && e.Code != "" {
			return fmt.Errorf("HTTP %d %s: %s", resp.StatusCode, e.Code, e.Message)
		}
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}
