package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/evm"
	"github.com/ronskii2/agentgate/internal/store"
)

func init() {
	register(&Command{
		Name:  "refunds",
		Short: "List x402 refunds due and record manual on-chain refunds",
		Usage: "list [--site ID] [--status due|refunded|all] [--json] | mark ENTRY_ID --tx 0x… [--site ID]",
		Run:   runRefunds,
	})
}

var txHashRe = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)

// RefundEntry is one refund_ledger row.
type RefundEntry struct {
	Site       string `json:"site"`
	ID         int64  `json:"id"`
	ReceiptID  int64  `json:"receipt_id"`
	Network    string `json:"network"`
	Asset      string `json:"asset"`
	Payer      string `json:"payer"`
	Amount     string `json:"amount_atomic"`
	AmountText string `json:"amount"`
	OriginalTx string `json:"original_tx,omitempty"`
	Reason     string `json:"reason"`
	Status     string `json:"status"`
	RefundTx   string `json:"refund_tx,omitempty"`
	CreatedAt  string `json:"created_at"`
	ResolvedAt string `json:"resolved_at,omitempty"`
}

func runRefunds(args []string, out io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(out, "Usage: agentgate refunds list [--site ID] [--status due|refunded|all] [--json]")
		fmt.Fprintln(out, "       agentgate refunds mark ENTRY_ID --tx 0x<tx hash of your refund> [--site ID]")
		return 2
	}
	switch args[0] {
	case "list":
		return refundsList(args[1:], out)
	case "mark":
		return refundsMark(args[1:], out)
	default:
		fmt.Fprintf(out, "%s unknown subcommand %q (list, mark)\n", styleErr.Render("error:"), args[0])
		return 2
	}
}

func refundsList(args []string, out io.Writer) int {
	fs := newFlags("refunds list", out, "[flags]")
	cfgPath := fs.String("config", "", "config file")
	site := fs.String("site", "", "site id (default: every site)")
	status := fs.String("status", "due", "due | refunded | all")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	where := map[string]string{"due": "WHERE status = 'refund_due'", "refunded": "WHERE status = 'refunded_manually'", "all": ""}[*status]
	if _, ok := map[string]bool{"due": true, "refunded": true, "all": true}[*status]; !ok {
		fmt.Fprintln(out, styleErr.Render("error:"), "--status must be due, refunded or all")
		return 2
	}
	cfg, sites, code := refundSites(out, *cfgPath, *site)
	if code != 0 {
		return code
	}
	ctx := context.Background()
	var entries []RefundEntry
	for _, s := range sites {
		db, err := openSiteDB(ctx, cfg, s.ID)
		if err != nil {
			fmt.Fprintln(out, styleWarn.Render("warning:"), err)
			continue
		}
		es, err := listRefunds(ctx, db, s, where)
		db.Close()
		if err != nil {
			fmt.Fprintln(out, styleErr.Render("error:"), err)
			return 1
		}
		entries = append(entries, es...)
	}
	if *asJSON {
		if entries == nil {
			entries = []RefundEntry{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(entries)
		return 0
	}
	if len(entries) == 0 {
		fmt.Fprintln(out, styleOK.Render("No refunds"), styleDim.Render("("+*status+")"))
		return 0
	}
	tw := tabwriter.NewWriter(out, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SITE\tID\tPAYER\tAMOUNT\tNETWORK\tREASON\tSTATUS\tCREATED\tREFUND TX")
	for _, e := range entries {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", e.Site, e.ID, e.Payer, e.AmountText, e.Network, e.Reason, e.Status, e.CreatedAt, e.RefundTx)
	}
	tw.Flush()
	fmt.Fprintln(out)
	fmt.Fprintln(out, styleDim.Render("AgentGate never holds funds: send each refund from your wallet, then record it with"))
	fmt.Fprintln(out, styleDim.Render("  agentgate refunds mark ENTRY_ID --tx 0x… --site SITE"))
	return 0
}

func refundsMark(args []string, out io.Writer) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(out, styleErr.Render("error:"), "usage: agentgate refunds mark ENTRY_ID --tx 0x… [--site ID]")
		return 2
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || id <= 0 {
		fmt.Fprintln(out, styleErr.Render("error:"), "ENTRY_ID must be the numeric id from 'agentgate refunds list'")
		return 2
	}
	fs := newFlags("refunds mark", out, "ENTRY_ID --tx 0x… [flags]")
	cfgPath := fs.String("config", "", "config file")
	site := fs.String("site", "", "site id (required when several sites are configured)")
	tx := fs.String("tx", "", "transaction hash of the refund you sent")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if !txHashRe.MatchString(*tx) {
		fmt.Fprintln(out, styleErr.Render("error:"), "--tx must be a 0x-prefixed 32-byte transaction hash")
		return 2
	}
	cfg, sites, code := refundSites(out, *cfgPath, *site)
	if code != 0 {
		return code
	}
	if len(sites) != 1 {
		fmt.Fprintln(out, styleErr.Render("error:"), "several sites are configured: pass --site")
		return 2
	}
	ctx := context.Background()
	db, err := openSiteDB(ctx, cfg, sites[0].ID)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	defer db.Close()
	res, err := db.ExecContext(ctx, `UPDATE refund_ledger SET status = 'refunded_manually', refund_tx = ?, resolved_at = ?
		WHERE id = ? AND status = 'refund_due'`, strings.ToLower(*tx), store.Now(), id)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var st string
		if db.QueryRowContext(ctx, `SELECT status FROM refund_ledger WHERE id = ?`, id).Scan(&st) != nil {
			fmt.Fprintf(out, "%s no refund entry %d on site %s\n", styleErr.Render("error:"), id, sites[0].ID)
		} else {
			fmt.Fprintf(out, "%s refund entry %d is already %s (the ledger is append-only)\n", styleErr.Render("error:"), id, st)
		}
		return 1
	}
	fmt.Fprintf(out, "%s entry %d marked refunded_manually (tx %s)\n", styleOK.Render("OK"), id, strings.ToLower(*tx))
	return 0
}

func refundSites(out io.Writer, cfgPath, site string) (*config.Config, []*config.Site, int) {
	cfg, _, err := loadConfig(cfgPath)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return nil, nil, 2
	}
	sites, err := selectSites(cfg, site)
	if err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return nil, nil, 2
	}
	return cfg, sites, 0
}

func listRefunds(ctx context.Context, db *store.DB, s *config.Site, where string) ([]RefundEntry, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, receipt_id, network, asset, payer_address, amount_atomic, coalesce(original_tx, ''),
		reason, status, coalesce(refund_tx, ''), created_at, coalesce(resolved_at, 0) FROM refund_ledger `+where+` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dec := siteDecimals(s)
	var out []RefundEntry
	for rows.Next() {
		var e RefundEntry
		var created, resolved int64
		if err := rows.Scan(&e.ID, &e.ReceiptID, &e.Network, &e.Asset, &e.Payer, &e.Amount, &e.OriginalTx, &e.Reason, &e.Status, &e.RefundTx, &created, &resolved); err != nil {
			return nil, err
		}
		e.Site = s.ID
		d, unit := dec(e.Network, e.Asset)
		e.AmountText = formatAtomic(e.Amount, d, unit)
		e.CreatedAt = time.Unix(created, 0).UTC().Format(time.RFC3339)
		if resolved > 0 {
			e.ResolvedAt = time.Unix(resolved, 0).UTC().Format(time.RFC3339)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// siteDecimals resolves token decimals for (network, asset) from the registry and
// the site's x402 config; unknown tokens print atomic units.
func siteDecimals(s *config.Site) func(network, asset string) (int, string) {
	return func(network, asset string) (int, string) {
		for _, t := range evm.Presets {
			if t.Network == network && strings.EqualFold(t.Asset, asset) {
				return t.Decimals, "USDC"
			}
		}
		if x := s.X402; strings.EqualFold(x.Asset, asset) && x.Decimals > 0 {
			return x.Decimals, "tokens"
		}
		return 0, "atomic units"
	}
}

// formatAtomic renders an atomic amount with the token decimals ("0.05 USDC").
func formatAtomic(atomic string, decimals int, unit string) string {
	v, ok := new(big.Int).SetString(atomic, 10)
	if !ok {
		return atomic
	}
	if decimals <= 0 {
		return v.String() + " " + unit
	}
	q, r := new(big.Int).QuoRem(v, new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil), new(big.Int))
	frac := fmt.Sprintf("%0*s", decimals, r.String())
	frac = strings.TrimRight(frac, "0")
	if frac == "" {
		return q.String() + " " + unit
	}
	return q.String() + "." + frac + " " + unit
}
