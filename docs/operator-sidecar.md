# Operator guide: `sidecar` mode

In `sidecar` mode your existing Nginx, Apache or LiteSpeed keeps serving the domain
and terminating TLS. AgentGate listens on loopback (`global.sidecar_listen`,
`127.0.0.1:8787` by default) and the web server forwards only the agent-facing
requests to it:

- `/llms.txt`, `/llms-full.txt`, `/llms-{section}.txt`, `*.md` mirrors and requests
  with `Accept: text/markdown`;
- the MCP endpoint (`/mcp`);
- `/.well-known/ucp`, `/.well-known/acp.json`, `/.well-known/jwks.json`;
- `/acp/…` (ACP checkout), `/ucp/v1/…` (UCP), `/_agentgate/…` (feeds, order pages, webhooks);
- any route you protect with x402.

Everything else — and all human traffic — stays exactly as it is.

## Loop protection

AgentGate fetches pages from your site to build Markdown and llms.txt. Those requests
must never be forwarded back to AgentGate:

- **Nginx**: AgentGate reads pages from a dedicated listener (`127.0.0.1:8089`) that
  serves the site with no forwarding rules. `agentgate init` writes it.
- **Apache / LiteSpeed**: AgentGate adds a random `X-AgentGate-Internal-Bypass` token
  (stored in `global.internal_bypass_token_file`) to its own requests and the
  generated rewrite rules skip forwarding when the token matches.

If a request still loops, AgentGate answers `508 Loop Detected` instead of recursing.

## 1. Generate

```sh
agentgate init --domain docs.example.com --mode sidecar --server nginx   --profile docs --out /etc/agentgate
agentgate init --domain shop.example.com --mode sidecar --server apache  --profile wordpress --out /etc/agentgate
agentgate init --domain shop.example.com --mode sidecar --server litespeed --profile wordpress --out /etc/agentgate
```

Output: `agentgate.yaml` plus the web-server files. Each generated file starts with
installation instructions.

## 2. Install the web-server rules

**Nginx** ([full example](../examples/03-docs-sidecar-nginx/)):

```sh
sudo cp nginx-agentgate.conf /etc/nginx/conf.d/
sudo cp agentgate-locations.conf agentgate-proxy.conf /etc/nginx/snippets/
```

In the public `server {}` block add `include /etc/nginx/snippets/agentgate-locations.conf;`
and, inside `location / { … }`:

```nginx
error_page 418 = @agentgate_md;
if ($agentgate_wants_md) { return 418; }
```

Then `sudo nginx -t && sudo systemctl reload nginx`.

**Apache**: enable `mod_proxy`, `mod_proxy_http`, `mod_rewrite` and `mod_headers`,
then `Include` the generated `apache-agentgate.conf` inside the `<VirtualHost>` of the
site. **LiteSpeed / OpenLiteSpeed**: paste the generated rules into the virtual host's
rewrite section and add AgentGate as an external app / proxy backend on
`127.0.0.1:8787`, as the file describes.

The forwarding rules must pass `Host`, `X-Forwarded-For` and `X-Forwarded-Proto`;
`global.trusted_proxies` lists the addresses AgentGate accepts them from (loopback by
default). Responses negotiated by `Accept` carry `Vary: Accept`; make sure no CDN
caches them without it.

## 3. Run

```sh
agentgate validate --config /etc/agentgate/agentgate.yaml
agentgate run --config /etc/agentgate/agentgate.yaml
```

Use the systemd unit from the [front_proxy guide](operator-front-proxy.md#3-run-as-a-service)
without `AmbientCapabilities` (no privileged ports are needed).

## 4. Check

```sh
curl -s https://docs.example.com/llms.txt | head
curl -sI -H 'Accept: text/markdown' https://docs.example.com/ | grep -i -E 'content-type|vary|x-estimated-tokens'
agentgate audit https://docs.example.com
```

Day-to-day operations (sync, refunds, top, backups, upgrades) are the same as in the
[front_proxy guide](operator-front-proxy.md#5-day-to-day-operations).
