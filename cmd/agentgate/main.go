// Command agentgate is a Caddy v2 distribution with the AgentGate modules built in.
package main

import (
	"os"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"

	// Standard Caddy modules (reverse_proxy, php_fastcgi, TLS, HTTP/3, logging...).
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	// AgentGate modules and config adapter.
	_ "github.com/ronskii2/agentgate/internal/adapter"
	"github.com/ronskii2/agentgate/internal/cli"
	_ "github.com/ronskii2/agentgate/internal/commerce"
	_ "github.com/ronskii2/agentgate/internal/gateway"
	"github.com/ronskii2/agentgate/internal/mcpserver"
	_ "github.com/ronskii2/agentgate/internal/pay402"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	caddy.CustomVersion = "AgentGate " + version
	mcpserver.Version = version
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "help", "-h", "--help":
			if len(os.Args) == 2 {
				cli.Help(os.Stdout)
				return
			}
		}
		if cmd, ok := cli.Lookup(os.Args[1]); ok {
			os.Exit(cmd.Run(os.Args[2:], os.Stdout))
		}
	} else {
		cli.Help(os.Stdout)
		return
	}
	os.Args = cli.RewriteCaddyArgs(os.Args)
	caddycmd.Main()
}
