// Command bench runs the SPEC §8.1 measurements behind `make bench`:
//
//   - HTML proxying overhead: p99 of AgentGate minus p99 of stock Caddy v2, both
//     reverse-proxying the same local mock upstream (budget 1.5 ms);
//   - cached Markdown (*.md) p99 (budget 3.0 ms);
//   - idle RSS with 1 active site (10,000 indexed pages, 50,000 offers, the offline
//     BPE vocabulary loaded; budget 120 MiB) and the RSS added by a second active
//     site (budget 15 MiB);
//   - binary size (budget 95 MiB).
//
// Load comes from the vegeta CLI (1000 RPS, 100 connections, 60 s by default). Both
// servers listen on plain HTTP on loopback (AgentGate through its sidecar listener,
// which runs the same handler chain as front_proxy), so TLS cost, identical for both,
// is not part of the comparison. Results are written as Markdown to bench/results/.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type options struct {
	agentgate, caddy, vegeta string
	rate, conns              int
	duration, idle           time.Duration
	pages, offers            int
	out                      string
	keep                     bool
}

func main() {
	var o options
	flag.StringVar(&o.agentgate, "agentgate", "bin/agentgate", "AgentGate binary")
	flag.StringVar(&o.caddy, "caddy", "bin/caddy-stock", "stock Caddy v2 binary (same Caddy version, no AgentGate modules)")
	flag.StringVar(&o.vegeta, "vegeta", "vegeta", "vegeta binary")
	flag.IntVar(&o.rate, "rate", 1000, "requests per second")
	flag.IntVar(&o.conns, "connections", 100, "persistent connections")
	flag.DurationVar(&o.duration, "duration", 60*time.Second, "attack duration")
	flag.DurationVar(&o.idle, "idle", 30*time.Second, "idle time before reading RSS")
	flag.IntVar(&o.pages, "pages", 10000, "indexed pages per site")
	flag.IntVar(&o.offers, "offers", 50000, "offers in the catalog")
	flag.StringVar(&o.out, "out", "bench/results", "results directory")
	flag.BoolVar(&o.keep, "keep", false, "keep the temporary directory (logs, databases)")
	flag.Parse()
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

type attackResult struct {
	Name     string
	P50, P99 time.Duration
	Success  float64
	Codes    map[string]int
}

type check struct {
	Name, Budget, Measured string
	OK                     bool
}

func run(o options) error {
	for _, bin := range []string{o.agentgate, o.caddy} {
		if _, err := os.Stat(bin); err != nil {
			return fmt.Errorf("%s: %w (run `make bench`, which builds it)", bin, err)
		}
	}
	if _, err := exec.LookPath(o.vegeta); err != nil {
		return fmt.Errorf("vegeta not found (go install github.com/tsenart/vegeta/v12@latest, or VEGETA=/path/to/vegeta)")
	}
	dir, err := os.MkdirTemp("", "agb")
	if err != nil {
		return err
	}
	if o.keep {
		logf("working directory: %s", dir)
	} else {
		defer os.RemoveAll(dir)
	}

	origin, err := startOrigin(o.pages)
	if err != nil {
		return err
	}
	logf("mock upstream on %s (%d pages)", origin, o.pages)

	caddyAddr, agAddr := freeAddr(), freeAddr()
	caddyCfg := filepath.Join(dir, "caddy.json")
	if err := os.WriteFile(caddyCfg, []byte(fmt.Sprintf(`{"admin":{"disabled":true},"apps":{"http":{"servers":{"bench":{"listen":[%q],
"automatic_https":{"disable":true},"routes":[{"handle":[{"handler":"reverse_proxy","upstreams":[{"dial":%q}]}]}]}}}}}`, caddyAddr, origin)), 0o600); err != nil {
		return err
	}
	caddy, err := startProc(dir, "caddy", o.caddy, nil, "run", "--config", caddyCfg)
	if err != nil {
		return err
	}
	defer caddy.stop()

	catalog := filepath.Join(dir, "catalog.json")
	if err := writeCatalog(catalog, o.offers); err != nil {
		return err
	}
	cfg := filepath.Join(dir, "agentgate.yaml")
	if err := os.WriteFile(cfg, []byte(agentgateYAML(dir, agAddr, origin, catalog, o.pages)), 0o600); err != nil {
		return err
	}
	env := []string{"BENCH_ACP_KEYS=bench_key"}
	ag, err := startProc(dir, "agentgate", o.agentgate, env, "run", "--config", cfg)
	if err != nil {
		return err
	}
	defer ag.stop()
	for _, a := range []string{caddyAddr, agAddr} {
		if err := waitHTTP(a, "bench.example.test", "/bench"); err != nil {
			return err
		}
	}

	// Site 1: full index and catalog.
	start := time.Now()
	if err := cli(o.agentgate, env, "sync", "--config", cfg, "--site", "bench", "--content", "--catalog"); err != nil {
		return err
	}
	logf("site 1 synced in %s", time.Since(start).Round(time.Second))
	if code, body := get(agAddr, "bench.example.test", "/llms.txt", ""); code != 200 || !strings.Contains(body, "/docs/") {
		return fmt.Errorf("llms.txt after sync: HTTP %d", code)
	}
	if code, body := get(agAddr, "bench.example.test", "/docs/1.md", ""); code != 200 || !strings.Contains(body, "# Page 1") {
		return fmt.Errorf("markdown mirror after sync: HTTP %d %.200s", code, body)
	}
	rss1, err := idleRSS(ag.cmd.Process.Pid, o.idle)
	if err != nil {
		return err
	}
	logf("idle RSS, 1 active site: %.1f MiB", mib(rss1))

	// Site 2: activate, index, touch.
	if err := cli(o.agentgate, env, "sync", "--config", cfg, "--site", "bench2", "--content"); err != nil {
		return err
	}
	if code, _ := get(agAddr, "bench2.example.test", "/docs/2.md", ""); code != 200 {
		return fmt.Errorf("site 2 markdown: HTTP %d", code)
	}
	get(agAddr, "bench2.example.test", "/llms.txt", "")
	rss2, err := idleRSS(ag.cmd.Process.Pid, o.idle)
	if err != nil {
		return err
	}
	logf("idle RSS, 2 active sites: %.1f MiB", mib(rss2))

	// Latency.
	var results []attackResult
	for _, a := range []struct{ name, addr, path, accept string }{
		{"stock Caddy, HTML", caddyAddr, "/bench", ""},
		{"AgentGate, HTML", agAddr, "/bench", ""},
		{"AgentGate, *.md", agAddr, "/docs/%d.md", ""},
	} {
		r, err := attack(o, dir, a.name, a.addr, a.path)
		if err != nil {
			return err
		}
		logf("%s: p50 %s p99 %s success %.2f%%", r.Name, r.P50, r.P99, r.Success*100)
		results = append(results, r)
	}

	binInfo, _ := os.Stat(o.agentgate)
	overhead := results[1].P99 - results[0].P99
	checks := []check{
		{"HTML proxying overhead (p99 vs stock Caddy)", "≤ 1.5 ms", ms(overhead), overhead <= 1500*time.Microsecond && results[1].Success == 1},
		{"Cached Markdown p99", "≤ 3.0 ms", ms(results[2].P99), results[2].P99 <= 3*time.Millisecond && results[2].Success == 1},
		{fmt.Sprintf("Idle RSS, 1 site (%d pages, %d offers)", o.pages, o.offers), "≤ 120 MiB", fmt.Sprintf("%.1f MiB", mib(rss1)), mib(rss1) <= 120},
		{"Additional active site", "≤ +15 MiB", fmt.Sprintf("%+.1f MiB", mib(rss2-rss1)), mib(rss2-rss1) <= 15},
		{"Binary size (linux, -trimpath -s -w)", "≤ 95 MiB", fmt.Sprintf("%.1f MiB", mib(binInfo.Size())), mib(binInfo.Size()) <= 95},
	}
	path, err := writeReport(o, results, checks)
	if err != nil {
		return err
	}
	logf("report: %s", path)
	for _, c := range checks {
		if !c.OK {
			return fmt.Errorf("budget missed: %s = %s (budget %s)", c.Name, c.Measured, c.Budget)
		}
	}
	return nil
}

// --- mock upstream -----------------------------------------------------------

func startOrigin(pages int) (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	page := func(title string) []byte {
		var b bytes.Buffer
		fmt.Fprintf(&b, `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>%s</title>
<meta name="description" content="Benchmark page %s."><link rel="stylesheet" href="/style.css">
<script>window.dataLayer=window.dataLayer||[];function gtag(){dataLayer.push(arguments)}</script></head><body>
<header><nav><a href="/">Home</a> <a href="/docs/">Docs</a> <a href="/pricing">Pricing</a></nav></header><main><article><h1>%s</h1>`, title, title, title)
		for i := 0; i < 40; i++ {
			fmt.Fprintf(&b, `<h2>Section %d</h2><p>AgentGate benchmark content paragraph %d. It has <a href="/docs/%d">links</a>, <strong>emphasis</strong>
and enough text to be a realistic documentation page that an agent would read as Markdown instead of HTML.</p>
<ul><li>First item</li><li>Second item with <code>inline code</code></li></ul>`, i, i, i)
		}
		b.WriteString(`<pre><code>curl -s https://example.com/api/v1/items</code></pre></article></main><footer>© Example</footer></body></html>`)
		return b.Bytes()
	}
	bench := page("Benchmark")
	mux := http.NewServeMux()
	mux.HandleFunc("/bench", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(bench)
	})
	mux.HandleFunc("/docs/", func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/docs/"))
		if err != nil || n < 0 || n >= pages {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page(fmt.Sprintf("Page %d", n)))
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		bw := bufio.NewWriter(w)
		bw.WriteString(`<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
		for i := 0; i < pages; i++ {
			fmt.Fprintf(bw, "<url><loc>/docs/%d</loc></url>", i)
		}
		bw.WriteString("</urlset>")
		bw.Flush()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page("Home"))
	})
	go http.Serve(ln, mux) //nolint:errcheck // lives for the whole run
	return ln.Addr().String(), nil
}

func writeCatalog(path string, n int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	bw.WriteString("[")
	for i := 0; i < n; i++ {
		if i > 0 {
			bw.WriteString(",\n")
		}
		fmt.Fprintf(bw, `{"offer_id":"sku_%d","title":"Benchmark product %d","description":"A product used to size the offers table and the ACP feed.","price_minor":%d,"currency":"USD","availability":"in_stock","source_url":"https://bench.example.test/p/%d","category":"Benchmarks","brand":"Example"}`, i, i, 100+i%9000, i)
	}
	bw.WriteString("]")
	if err := bw.Flush(); err != nil {
		return err
	}
	return f.Close()
}

func agentgateYAML(dir, listen, origin, catalog string, pages int) string {
	site := func(id, domain string, commerce bool) string {
		s := fmt.Sprintf(`  - id: %q
    domains: [%q]
    upstream: "http://%s"
    content:
      enabled: true
      sitemap_url: "/sitemap.xml"
      docs_sync_interval: "24h"
      max_pages: %d
    mcp:
      enabled: true
      path: "/mcp"
`, id, domain, origin, pages)
		if commerce {
			s += fmt.Sprintf(`    commerce:
      enabled: true
      protocols: ["acp", "mcp"]
      catalog_sync_interval: "24h"
      merchant:
        legal_name: "Bench Ltd"
        display_name: "Bench"
        support_email: "help@bench.example.test"
        terms_url: "https://bench.example.test/terms"
        privacy_url: "https://bench.example.test/privacy"
        return_policy_url: "https://bench.example.test/returns"
        shipping_countries: ["US"]
      driver: "digital"
      digital:
        catalog_file: %q
      acp:
        allowed_keys_env: "BENCH_ACP_KEYS"
`, catalog)
		}
		return s
	}
	return fmt.Sprintf(`global:
  mode: "sidecar"
  sidecar_listen: %q
  data_dir: %q
  admin_socket: "unix/%s"
  log_level: "ERROR"
sites:
%s%s`, listen, filepath.Join(dir, "data"), filepath.Join(dir, "admin.sock"), site("bench", "bench.example.test", true), site("bench2", "bench2.example.test", false))
}

// --- processes -----------------------------------------------------------------

type proc struct {
	cmd *exec.Cmd
	log *os.File
}

func startProc(dir, name, bin string, env []string, args ...string) (*proc, error) {
	lf, err := os.Create(filepath.Join(dir, name+".log"))
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = lf, lf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &proc{cmd: cmd, log: lf}, nil
}

func (p *proc) stop() {
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = p.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
	}
	p.log.Close()
}

func cli(bin string, env []string, args ...string) error {
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("agentgate %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func freeAddr() string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

var client = &http.Client{Timeout: 10 * time.Second}

func get(addr, host, path, accept string) (int, string) {
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
	req.Host = host
	req.Header.Set("User-Agent", benchUA)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func waitHTTP(addr, host, path string) error {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if code, _ := get(addr, host, path, ""); code == 200 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%s did not answer %s within 30s", addr, path)
}

// idleRSS waits, then reads VmRSS (bytes) of pid.
func idleRSS(pid int, idle time.Duration) (int64, error) {
	time.Sleep(idle)
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, fmt.Errorf("reading RSS (Linux only): %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			f := strings.Fields(line)
			kb, _ := strconv.ParseInt(f[1], 10, 64)
			return kb * 1024, nil
		}
	}
	return 0, errors.New("VmRSS not found")
}

// --- vegeta --------------------------------------------------------------------

const benchUA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

func attack(o options, dir, name, addr, path string) (attackResult, error) {
	var targets bytes.Buffer
	n := 1
	if strings.Contains(path, "%d") {
		n = 200 // rotate over 200 cached pages
	}
	for i := 0; i < n; i++ {
		p := path
		if n > 1 {
			p = fmt.Sprintf(path, i)
		}
		fmt.Fprintf(&targets, "GET http://%s%s\nHost: bench.example.test\nUser-Agent: %s\n\n", addr, p, benchUA)
	}
	tf := filepath.Join(dir, "targets.txt")
	if err := os.WriteFile(tf, targets.Bytes(), 0o600); err != nil {
		return attackResult{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.duration+2*time.Minute)
	defer cancel()
	atk := exec.CommandContext(ctx, o.vegeta, "attack", "-targets", tf, "-rate", strconv.Itoa(o.rate), "-duration", o.duration.String(),
		"-connections", strconv.Itoa(o.conns), "-max-connections", strconv.Itoa(o.conns), "-keepalive=true", "-timeout", "5s")
	rep := exec.CommandContext(ctx, o.vegeta, "report", "-type", "json")
	pipe, err := atk.StdoutPipe()
	if err != nil {
		return attackResult{}, err
	}
	rep.Stdin = pipe
	var out bytes.Buffer
	rep.Stdout = &out
	if err := rep.Start(); err != nil {
		return attackResult{}, err
	}
	if err := atk.Run(); err != nil {
		return attackResult{}, fmt.Errorf("vegeta attack: %w", err)
	}
	if err := rep.Wait(); err != nil {
		return attackResult{}, fmt.Errorf("vegeta report: %w", err)
	}
	var r struct {
		Latencies struct {
			P50 int64 `json:"50th"`
			P99 int64 `json:"99th"`
		} `json:"latencies"`
		Success     float64        `json:"success"`
		StatusCodes map[string]int `json:"status_codes"`
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		return attackResult{}, fmt.Errorf("vegeta report: %w", err)
	}
	return attackResult{Name: name, P50: time.Duration(r.Latencies.P50), P99: time.Duration(r.Latencies.P99), Success: r.Success, Codes: r.StatusCodes}, nil
}

// --- report --------------------------------------------------------------------

func writeReport(o options, results []attackResult, checks []check) (string, error) {
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return "", err
	}
	var b strings.Builder
	now := time.Now().UTC()
	fmt.Fprintf(&b, "# AgentGate benchmark — %s\n\n", now.Format("2006-01-02 15:04 UTC"))
	fmt.Fprintf(&b, "Method: SPEC §8.1 (`make bench`). vegeta %d RPS, %d persistent connections, %s per run, against a local mock upstream; ", o.rate, o.conns, o.duration)
	b.WriteString("both servers on plain HTTP over loopback (AgentGate through its sidecar listener, same handler chain as `front_proxy`).\n\n")
	fmt.Fprintf(&b, "Machine: %s/%s, %d CPUs, %s, kernel %s. Reference environment of the SPEC: Linux x86_64, 2 vCPU, 4 GiB RAM.\n\n",
		runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), memTotal(), kernel())
	b.WriteString("| Check | Budget | Measured | Result |\n| --- | --- | --- | --- |\n")
	for _, c := range checks {
		res := "PASS"
		if !c.OK {
			res = "**FAIL**"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", c.Name, c.Budget, c.Measured, res)
	}
	b.WriteString("\n| Run | p50 | p99 | Success | Status codes |\n| --- | --- | --- | --- | --- |\n")
	for _, r := range results {
		codes, _ := json.Marshal(r.Codes)
		fmt.Fprintf(&b, "| %s | %s | %s | %.2f%% | `%s` |\n", r.Name, ms(r.P50), ms(r.P99), r.Success*100, codes)
	}
	if results[1].P99 < results[0].P99 {
		b.WriteString("\nA negative overhead means the difference is below the run-to-run noise of this machine.\n")
	}
	path := filepath.Join(o.out, now.Format("2006-01-02-1504")+".md")
	return path, os.WriteFile(path, []byte(b.String()), 0o644)
}

func memTotal() string {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			f := strings.Fields(line)
			kb, _ := strconv.ParseFloat(f[1], 64)
			return fmt.Sprintf("%.1f GiB RAM", kb/1024/1024)
		}
	}
	return "unknown RAM"
}

func kernel() string {
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.TrimSpace(string(b))
}

func ms(d time.Duration) string { return fmt.Sprintf("%.3f ms", float64(d)/float64(time.Millisecond)) }
func mib(n int64) float64       { return float64(n) / (1 << 20) }
func logf(f string, a ...any)   { fmt.Fprintf(os.Stderr, "bench: "+f+"\n", a...) }
