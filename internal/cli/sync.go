package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/ronskii2/agentgate/internal/commerce"
	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/netguard"
)

func init() {
	register(&Command{
		Name:  "sync",
		Short: "Run a content and catalog sync now; optionally push the catalog to an agent's ACP Feed API",
		Usage: "[--config FILE] [--site ID] [--content=false] [--catalog=false] [--acp-feed-push URL --feed-token-env VAR [--feed-id ID] [--target-country US]]",
		Run:   runSync,
	})
}

func runSync(args []string, out io.Writer) int {
	fs := newFlags("sync", out, "[flags]")
	cfgPath := fs.String("config", "", "config file (default ./agentgate.yaml or /etc/agentgate/agentgate.yaml)")
	site := fs.String("site", "", "site id (default: every site)")
	doContent := fs.Bool("content", true, "re-index pages for llms.txt / .md")
	doCatalog := fs.Bool("catalog", true, "sync the commerce catalog")
	pushURL := fs.String("acp-feed-push", "", "agent-hosted ACP Feed API base URL (https) to upsert products into")
	feedID := fs.String("feed-id", "", "existing feed id at the agent (default: create a feed)")
	tokenEnv := fs.String("feed-token-env", "", "environment variable holding the Feed API Bearer token")
	country := fs.String("target-country", "", "ISO 3166-1 alpha-2 country when creating a feed")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, _, err := loadConfig(*cfgPath)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 2
	}
	sites, err := selectSites(cfg, *site)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 2
	}
	if *pushURL != "" && len(sites) != 1 {
		fmt.Fprintln(out, styleErr.Render("error:"), "--acp-feed-push needs --site when several sites are configured")
		return 2
	}
	code := 0
	if *doContent || *doCatalog {
		code = syncViaAdmin(out, AdminClientFor(cfg), SyncTarget{Site: *site, Content: *doContent, Catalog: *doCatalog})
	}
	if *pushURL != "" && code == 0 {
		s := sites[0]
		if !s.Commerce.Enabled {
			fmt.Fprintf(out, "%s site %s: commerce is disabled\n", styleErr.Render("error:"), s.ID)
			return 1
		}
		token := ""
		if *tokenEnv != "" {
			if token = os.Getenv(*tokenEnv); token == "" {
				fmt.Fprintf(out, "%s %s is not set\n", styleErr.Render("error:"), *tokenEnv)
				return 2
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		db, err := openSiteDB(ctx, cfg, s.ID)
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return 1
		}
		defer db.Close()
		products, err := (&commerce.Core{DB: db, Cfg: &s.Commerce}).FeedProducts(ctx)
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return 1
		}
		push := &commerce.FeedPush{BaseURL: *pushURL, FeedID: *feedID, Token: token, TargetCountry: *country,
			Client: FeedPushClient()}
		res, err := push.Push(ctx, products)
		if res != nil && res.Created {
			fmt.Fprintf(out, "created feed %s (keep it: pass --feed-id %s next time)\n", res.FeedID, res.FeedID)
		}
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), "feed push:", err)
			return 1
		}
		fmt.Fprintf(out, "%s pushed %d product(s) to feed %s in %d batch(es)\n", styleOK.Render("OK"), res.Products, res.FeedID, res.Batches)
	}
	return code
}

// SyncTarget selects what to sync.
type SyncTarget struct {
	Site    string
	Content bool
	Catalog bool
}

// AdminClient talks to the running gateway's admin API.
type AdminClient struct {
	HTTP *http.Client
	Base string
}

// AdminClientFor returns the admin client of a configuration. Tests replace it.
var AdminClientFor = func(cfg *config.Config) *AdminClient {
	c, base := adminEndpoint(cfg)
	return &AdminClient{HTTP: c, Base: base}
}

// FeedPushClient returns the HTTP client for Feed API pushes (public https only).
// Tests replace it.
var FeedPushClient = func() *http.Client { return netguard.Client(netguard.Options{Timeout: 60 * time.Second}) }

func syncViaAdmin(out io.Writer, ac *AdminClient, t SyncTarget) int {
	body, _ := json.Marshal(gateway.SyncRequest{Site: t.Site, Content: t.Content, Catalog: t.Catalog})
	resp, err := ac.HTTP.Post(ac.Base+"/agentgate/sync", "application/json", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(out, "%s cannot reach the admin API (%v); is agentgate running with this config?\n", styleErr.Render("error:"), err)
		return 1
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(out, "%s admin API: HTTP %d %s\n", styleErr.Render("error:"), resp.StatusCode, bytes.TrimSpace(raw))
		return 1
	}
	var res struct {
		Results []gateway.SyncResult `json:"results"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), "admin API:", err)
		return 1
	}
	code := 0
	for _, r := range res.Results {
		fmt.Fprintf(out, "%s %s\n", styleTitle.Render("site"), r.Site)
		if c := r.Content; c != nil {
			fmt.Fprintf(out, "  content: %d seen, %d updated, %d unchanged, %d removed, %d client-rendered shells, %d errors\n",
				c.Seen, c.Updated, c.Unchanged, c.Removed, c.CSRShells, c.Errors)
		}
		if r.Offers != nil {
			fmt.Fprintf(out, "  catalog: %d offer(s)\n", *r.Offers)
		}
		for _, n := range r.Notes {
			fmt.Fprintln(out, " ", styleDim.Render(n))
		}
		for _, e := range r.Errors {
			fmt.Fprintln(out, " ", styleErr.Render("error:"), e)
			code = 1
		}
		fmt.Fprintln(out, styleDim.Render(fmt.Sprintf("  %.1fs", r.Seconds)))
	}
	return code
}
