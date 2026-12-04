# 03 — Documentation site behind an existing Nginx (sidecar)

Generated with:

```sh
agentgate init --domain docs.example.com --mode sidecar --server nginx --profile docs --root /var/www/docs
```

Nginx keeps serving the site and TLS. AgentGate listens on `127.0.0.1:8787` and
receives only what Nginx forwards: `/llms.txt`, `/llms-full.txt`, `*.md` and requests
with `Accept: text/markdown`, `/mcp`, and the `/.well-known/` agent documents.
AgentGate reads pages from the dedicated listener `127.0.0.1:8089`, which has no
forwarding rules, so a request can never loop between the two (and AgentGate answers
`508` if one ever does).

## Install

```sh
sudo cp nginx-agentgate.conf /etc/nginx/conf.d/
sudo cp agentgate-locations.conf agentgate-proxy.conf /etc/nginx/snippets/
```

In the public `server { listen 443 ssl; ... }` block of `docs.example.com`:

```nginx
include /etc/nginx/snippets/agentgate-locations.conf;

location / {
    error_page 418 = @agentgate_md;
    if ($agentgate_wants_md) { return 418; }
    try_files $uri $uri/ /index.php?$args;   # your existing rules
}
```

Then:

```sh
sudo nginx -t && sudo systemctl reload nginx
agentgate validate --config agentgate.yaml
agentgate run --config agentgate.yaml
agentgate sync --config agentgate.yaml --content    # first index without waiting 30 min
curl -s https://docs.example.com/llms.txt
curl -s -H 'Accept: text/markdown' https://docs.example.com/getting-started/
```

The Markdown served to agents is generated from the page HTML: scripts, styles,
navigation and forms are removed and links are kept. Token counts in `llms.txt` use
the offline `o200k_base` tokenizer and are an approximation for other model families.
