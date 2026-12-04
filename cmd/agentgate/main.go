// Command agentgate is a Caddy v2 distribution with the AgentGate modules built in.
package main

import (
	caddycmd "github.com/caddyserver/caddy/v2/cmd"

	// Standard Caddy modules (reverse_proxy, php_fastcgi, TLS, HTTP/3, logging...).
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	// AgentGate modules, config adapter and CLI commands.
	_ "github.com/ronskii2/agentgate/internal/adapter"
	_ "github.com/ronskii2/agentgate/internal/gateway"
)

func main() {
	caddycmd.Main()
}
