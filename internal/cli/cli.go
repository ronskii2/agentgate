// Package cli implements the agentgate subcommands (SPEC §7.3 Phase 4). Commands
// that are not listed here (run, start, stop, reload, adapt, ...) are handled by the
// embedded Caddy command line.
package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Command is an AgentGate subcommand.
type Command struct {
	Name  string
	Short string
	Usage string
	Run   func(args []string, out io.Writer) int
}

var commands = map[string]*Command{}

func register(c *Command) { commands[c.Name] = c }

// Lookup returns the AgentGate command for name.
func Lookup(name string) (*Command, bool) {
	c, ok := commands[name]
	return c, ok
}

var (
	styleOK    = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	styleWarn  = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleErr   = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	styleTitle = lipgloss.NewStyle().Bold(true).Underline(true)
	styleDim   = lipgloss.NewStyle().Faint(true)
)

// Help prints the AgentGate command list.
func Help(out io.Writer) {
	fmt.Fprintln(out, "AgentGate — gateway for the agentic web (Caddy v2 distribution)")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Usage: agentgate <command> [flags]")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "AgentGate commands:")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(out, "  %-10s %s\n", n, commands[n].Short)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Server commands (from Caddy): run, start, stop, reload, adapt, fmt, version, list-modules, ...")
	fmt.Fprintln(out, "  agentgate run                      uses ./agentgate.yaml or /etc/agentgate/agentgate.yaml")
	fmt.Fprintln(out, "  agentgate run --config FILE.yaml   the agentgate adapter is selected automatically")
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Run 'agentgate <command> -h' for command flags.")
}

// DefaultConfigPaths are searched when no --config is given.
var DefaultConfigPaths = []string{"agentgate.yaml", "/etc/agentgate/agentgate.yaml"}

// FindConfig resolves the config path from an explicit flag value or the defaults.
func FindConfig(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	for _, p := range DefaultConfigPaths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no config file: pass --config or create %s", strings.Join(DefaultConfigPaths, " or "))
}

// RewriteCaddyArgs makes Caddy's run/start/reload/adapt/validate commands use the
// agentgate adapter for YAML configs and find agentgate.yaml by default.
func RewriteCaddyArgs(args []string) []string {
	if len(args) < 2 {
		return args
	}
	switch args[1] {
	case "run", "start", "stop", "reload", "adapt":
	default:
		return args
	}
	hasConfig, hasAdapter := false, false
	cfgPath := ""
	for i, a := range args[2:] {
		switch {
		case a == "--config" || a == "-config" || a == "-c":
			hasConfig = true
			if i+3 < len(args)+1 && i+3 <= len(args)-1 {
				cfgPath = args[i+3]
			}
		case strings.HasPrefix(a, "--config="):
			hasConfig = true
			cfgPath = strings.TrimPrefix(a, "--config=")
		case a == "--adapter" || strings.HasPrefix(a, "--adapter="):
			hasAdapter = true
		}
	}
	out := append([]string{}, args...)
	if !hasConfig {
		if p, err := FindConfig(""); err == nil {
			out = append(out, "--config", p)
			cfgPath = p
		}
	}
	ext := strings.ToLower(filepath.Ext(cfgPath))
	if !hasAdapter && (ext == ".yaml" || ext == ".yml") {
		out = append(out, "--adapter", "agentgate")
	}
	return out
}

func newFlags(name string, out io.Writer, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() {
		fmt.Fprintf(out, "Usage: agentgate %s %s\n\n", name, usage)
		fs.PrintDefaults()
	}
	return fs
}

// multiFlag collects repeated or comma-separated values.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*m = append(*m, p)
		}
	}
	return nil
}
