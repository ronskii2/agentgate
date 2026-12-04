package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/ronskii2/agentgate/internal/config"
	"github.com/ronskii2/agentgate/internal/store"
)

func init() {
	register(&Command{
		Name:  "top",
		Short: "Live monitor of agent traffic, tokens served and revenue (agent_events)",
		Usage: "[--config FILE] [--site ID] [--window 15m] [--once]",
		Run:   runTop,
	})
}

// TopSnapshot aggregates agent_events over a window.
type TopSnapshot struct {
	Site          string
	Since         time.Time
	Requests      int64
	Agents        int64
	Errors        int64
	Tokens        int64
	HTMLSaved     int64
	RevenueMicros int64
	ShadowMicros  int64
	P50, P99      time.Duration
	ByProtocol    []TopRow
	ByAgent       []TopRow
	ByPath        []TopRow
}

// TopRow is one line of a breakdown.
type TopRow struct {
	Key           string
	Tier          string
	Requests      int64
	Tokens        int64
	RevenueMicros int64
	Errors        int64
	LastSeen      time.Time
}

// LoadTopSnapshot reads the aggregates of one site since a time.
func LoadTopSnapshot(ctx context.Context, db *store.DB, site string, since time.Time) (*TopSnapshot, error) {
	s := &TopSnapshot{Site: site, Since: since}
	ts := since.Unix()
	err := db.QueryRowContext(ctx, `SELECT count(*), count(DISTINCT agent_id), coalesce(sum(status_code >= 400), 0), coalesce(sum(estimated_tokens), 0),
		coalesce(sum(html_bytes_saved), 0), coalesce(sum(revenue_usd_micros), 0), coalesce(sum(shadow_usd_micros), 0)
		FROM agent_events WHERE ts >= ?`, ts).Scan(&s.Requests, &s.Agents, &s.Errors, &s.Tokens, &s.HTMLSaved, &s.RevenueMicros, &s.ShadowMicros)
	if err != nil {
		return nil, err
	}
	if s.Requests > 0 {
		pct := func(p float64) time.Duration {
			var us int64
			off := int64(float64(s.Requests-1) * p)
			_ = db.QueryRowContext(ctx, `SELECT latency_us FROM agent_events WHERE ts >= ? ORDER BY latency_us LIMIT 1 OFFSET ?`, ts, off).Scan(&us)
			return time.Duration(us) * time.Microsecond
		}
		s.P50, s.P99 = pct(0.50), pct(0.99)
	}
	group := func(col, extra string, limit int) ([]TopRow, error) {
		rows, err := db.QueryContext(ctx, `SELECT `+col+`, `+extra+`, count(*), coalesce(sum(estimated_tokens), 0), coalesce(sum(revenue_usd_micros), 0),
			coalesce(sum(status_code >= 400), 0), max(ts) FROM agent_events WHERE ts >= ? GROUP BY `+col+` ORDER BY count(*) DESC, `+col+` LIMIT ?`, ts, limit)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []TopRow
		for rows.Next() {
			var r TopRow
			var last int64
			if err := rows.Scan(&r.Key, &r.Tier, &r.Requests, &r.Tokens, &r.RevenueMicros, &r.Errors, &last); err != nil {
				return nil, err
			}
			r.LastSeen = time.Unix(last, 0)
			out = append(out, r)
		}
		return out, rows.Err()
	}
	if s.ByProtocol, err = group("protocol", "''", 12); err != nil {
		return nil, err
	}
	if s.ByAgent, err = group("agent_id", "max(auth_tier)", 10); err != nil {
		return nil, err
	}
	if s.ByPath, err = group("path", "''", 10); err != nil {
		return nil, err
	}
	return s, nil
}

func usd(micros int64) string { return fmt.Sprintf("$%.4f", float64(micros)/1e6) }

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// Render draws a snapshot as text (used by the TUI and --once).
func (s *TopSnapshot) Render(width int) string {
	var b strings.Builder
	head := lipgloss.NewStyle().Bold(true)
	b.WriteString(head.Render(fmt.Sprintf("agentgate top — site %s — since %s", s.Site, s.Since.Local().Format("15:04:05"))) + "\n\n")
	fmt.Fprintf(&b, "requests %d   agents %d   errors %d   latency p50 %s p99 %s\n", s.Requests, s.Agents, s.Errors, s.P50, s.P99)
	fmt.Fprintf(&b, "tokens served %d   HTML bytes saved %s   x402 revenue %s   shadow (dry-run) %s\n\n",
		s.Tokens, humanBytes(s.HTMLSaved), usd(s.RevenueMicros), usd(s.ShadowMicros))
	section := func(title string, rows []TopRow, keyW int, tier bool) {
		b.WriteString(head.Render(title) + "\n")
		if len(rows) == 0 {
			b.WriteString(styleDim.Render("  no traffic in this window") + "\n\n")
			return
		}
		if tier {
			fmt.Fprintf(&b, "  %-*s %-14s %8s %10s %10s %6s %s\n", keyW, "AGENT", "TIER", "REQ", "TOKENS", "REVENUE", "ERR", "LAST")
		} else {
			fmt.Fprintf(&b, "  %-*s %8s %10s %10s %6s\n", keyW, strings.ToUpper(strings.TrimSuffix(title, "s")), "REQ", "TOKENS", "REVENUE", "ERR")
		}
		for _, r := range rows {
			if tier {
				fmt.Fprintf(&b, "  %-*s %-14s %8d %10d %10s %6d %s\n", keyW, trunc(r.Key, keyW), trunc(r.Tier, 14), r.Requests, r.Tokens, usd(r.RevenueMicros), r.Errors, r.LastSeen.Local().Format("15:04:05"))
			} else {
				fmt.Fprintf(&b, "  %-*s %8d %10d %10s %6d\n", keyW, trunc(r.Key, keyW), r.Requests, r.Tokens, usd(r.RevenueMicros), r.Errors)
			}
		}
		b.WriteString("\n")
	}
	keyW := 40
	if width > 0 && width < 110 {
		keyW = max(16, width-70)
	}
	section("Protocols", s.ByProtocol, 14, false)
	section("Agents", s.ByAgent, keyW, true)
	section("Paths", s.ByPath, keyW+14, false)
	return b.String()
}

func runTop(args []string, out io.Writer) int {
	fs := newFlags("top", out, "[flags]")
	cfgPath := fs.String("config", "", "config file")
	site := fs.String("site", "", "site id (default: the first site; Tab switches in the TUI)")
	window := fs.Duration("window", 15*time.Minute, "time window")
	once := fs.Bool("once", false, "print one snapshot and exit (no TUI)")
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
	ctx := context.Background()
	if *once {
		code := 0
		for _, s := range sites {
			db, err := openSiteDB(ctx, cfg, s.ID)
			if err != nil {
				fmt.Fprintln(out, styleErr.Render("error:"), err)
				code = 1
				continue
			}
			snap, err := LoadTopSnapshot(ctx, db, s.ID, time.Now().Add(-*window))
			db.Close()
			if err != nil {
				fmt.Fprintln(out, styleErr.Render("error:"), err)
				code = 1
				continue
			}
			fmt.Fprint(out, snap.Render(0))
		}
		return code
	}
	m := &topModel{cfg: cfg, sites: sites, window: *window, windows: []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, 24 * time.Hour}}
	defer m.closeDB()
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithOutput(os.Stdout))
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(out, styleErr.Render("error:"), err)
		return 1
	}
	return 0
}

type topModel struct {
	cfg     *config.Config
	sites   []*config.Site
	idx     int
	db      *store.DB
	window  time.Duration
	windows []time.Duration
	snap    *TopSnapshot
	err     error
	width   int
}

type tickMsg time.Time

func (m *topModel) closeDB() {
	if m.db != nil {
		m.db.Close()
		m.db = nil
	}
}

func (m *topModel) refresh() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if m.db == nil {
		m.db, m.err = openSiteDB(ctx, m.cfg, m.sites[m.idx].ID)
		if m.err != nil {
			return
		}
	}
	m.snap, m.err = LoadTopSnapshot(ctx, m.db, m.sites[m.idx].ID, time.Now().Add(-m.window))
}

func tick() tea.Cmd { return tea.Tick(2*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }

func (m *topModel) Init() tea.Cmd {
	m.refresh()
	return tick()
}

func (m *topModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "q", "ctrl+c", "esc":
			return m, tea.Quit
		case "tab":
			m.closeDB()
			m.idx = (m.idx + 1) % len(m.sites)
			m.refresh()
		case "w":
			for i, w := range m.windows {
				if w == m.window {
					m.window = m.windows[(i+1)%len(m.windows)]
					m.refresh()
					return m, nil
				}
			}
			m.window = m.windows[0]
			m.refresh()
		case "r":
			m.refresh()
		}
	case tea.WindowSizeMsg:
		m.width = msg.Width
	case tickMsg:
		m.refresh()
		return m, tick()
	}
	return m, nil
}

func (m *topModel) View() string {
	help := styleDim.Render(fmt.Sprintf("window %s · q quit · w window · tab site (%d/%d) · r refresh", m.window, m.idx+1, len(m.sites)))
	if m.err != nil {
		return styleErr.Render("error: ") + m.err.Error() + "\n\n" + help + "\n"
	}
	if m.snap == nil {
		return "loading…\n" + help + "\n"
	}
	return m.snap.Render(m.width) + help + "\n"
}
