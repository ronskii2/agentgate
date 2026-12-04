// Package access implements bot identification and the public-web allowlist of the
// access priority matrix (SPEC §5.1).
package access

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Class is the coarse kind of client.
type Class string

const (
	ClassHuman   Class = "browser_or_unknown"
	ClassSearch  Class = "search_bot"
	ClassPreview Class = "preview_bot"
	ClassAI      Class = "ai_agent"
	ClassTool    Class = "http_tool"
)

// Tier is the authentication tier recorded in telemetry (agent_events.auth_tier).
type Tier string

const (
	TierAnonymous      Tier = "anonymous"
	TierUAClaimed      Tier = "ua_claimed"
	TierSearchVerified Tier = "search_verified"
	TierSearchSpoofed  Tier = "search_spoofed"
	TierWebBotAuth     Tier = "web_bot_auth"
	TierX402           Tier = "x402_paid"
	TierPlatformKey    Tier = "platform_key"
)

// Identity is the result of identifying a request.
type Identity struct {
	Class   Class
	AgentID string // matched bot token, "" for unknown clients
	Tier    Tier
	IP      netip.Addr
}

type searchBot struct {
	token    string
	suffixes []string
}

// Search engines verified by forward-confirmed reverse DNS (SPEC §5.1.4).
var searchBots = []searchBot{
	{"Googlebot", []string{".googlebot.com", ".google.com", ".googleusercontent.com"}},
	{"Bingbot", []string{".search.msn.com"}},
	{"Applebot", []string{".applebot.apple.com"}},
	{"DuckDuckBot", []string{".duckduckgo.com"}},
	{"YandexBot", []string{".yandex.ru", ".yandex.net", ".yandex.com"}},
}

// Link-preview bots (SPEC §5.1.4).
var previewBots = []string{
	"TelegramBot", "Slackbot", "Twitterbot", "Discordbot", "WhatsApp", "facebookexternalhit", "LinkedInBot",
}

// Self-declared AI agents and crawlers, for telemetry only. A User-Agent claim never
// grants any privilege.
var aiAgents = []string{
	"ChatGPT-User", "OAI-SearchBot", "GPTBot", "Claude-User", "Claude-SearchBot", "ClaudeBot", "anthropic-ai",
	"Claude-Code", "PerplexityBot", "Perplexity-User", "Google-CloudVertexBot", "Gemini-Deep-Research", "Amazonbot",
	"Applebot-Extended", "Bytespider", "CCBot", "meta-externalagent", "meta-externalfetcher", "cohere-ai",
	"MistralAI-User", "DuckAssistBot", "YouBot", "Diffbot", "codex", "Cursor",
}

var tools = []string{"curl/", "Wget/", "python-requests", "python-httpx", "aiohttp", "Go-http-client", "node-fetch", "undici", "axios/", "okhttp"}

// Options configures an Identifier.
type Options struct {
	VerifySearchRDNS bool
	PreviewPerMinute int
	Resolver         Resolver
}

// Resolver abstracts DNS for tests.
type Resolver interface {
	LookupAddr(ctx context.Context, addr string) ([]string, error)
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// Identifier classifies requests and verifies search bots.
type Identifier struct {
	opts    Options
	res     Resolver
	cacheMu sync.Mutex
	cache   map[string]rdnsEntry
	Preview *SubnetLimiter
}

type rdnsEntry struct {
	ok      bool
	expires time.Time
}

// NewIdentifier creates an identifier.
func NewIdentifier(o Options) *Identifier {
	r := o.Resolver
	if r == nil {
		r = net.DefaultResolver
	}
	if o.PreviewPerMinute <= 0 {
		o.PreviewPerMinute = 60
	}
	return &Identifier{opts: o, res: r, cache: map[string]rdnsEntry{}, Preview: NewSubnetLimiter(o.PreviewPerMinute)}
}

// Identify classifies a request by User-Agent and, for search bots, verifies the
// claim with FCrDNS against the real client IP (already resolved through
// trusted_proxies by Caddy).
func (id *Identifier) Identify(ctx context.Context, ua string, ip netip.Addr) Identity {
	out := Identity{Class: ClassHuman, Tier: TierAnonymous, IP: ip}
	for _, b := range searchBots {
		if containsFold(ua, b.token) {
			out.Class, out.AgentID, out.Tier = ClassSearch, b.token, TierUAClaimed
			if id.opts.VerifySearchRDNS {
				if id.verifyFCrDNS(ctx, ip, b) {
					out.Tier = TierSearchVerified
				} else {
					out.Tier = TierSearchSpoofed
				}
			}
			return out
		}
	}
	for _, t := range previewBots {
		if containsFold(ua, t) {
			out.Class, out.AgentID, out.Tier = ClassPreview, t, TierUAClaimed
			return out
		}
	}
	for _, t := range aiAgents {
		if containsFold(ua, t) {
			out.Class, out.AgentID, out.Tier = ClassAI, t, TierUAClaimed
			return out
		}
	}
	for _, t := range tools {
		if strings.Contains(ua, t) {
			out.Class, out.AgentID = ClassTool, strings.TrimSuffix(t, "/")
			return out
		}
	}
	return out
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// verifyFCrDNS performs forward-confirmed reverse DNS: the PTR name of ip must end
// with one of the bot's domains and must resolve back to ip.
func (id *Identifier) verifyFCrDNS(ctx context.Context, ip netip.Addr, b searchBot) bool {
	if !ip.IsValid() {
		return false
	}
	key := b.token + "|" + ip.String()
	id.cacheMu.Lock()
	if e, ok := id.cache[key]; ok && time.Now().Before(e.expires) {
		id.cacheMu.Unlock()
		return e.ok
	}
	id.cacheMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ok := false
	names, err := id.res.LookupAddr(ctx, ip.String())
	if err == nil {
	outer:
		for _, n := range names {
			n = strings.TrimSuffix(strings.ToLower(n), ".")
			matched := false
			for _, suf := range b.suffixes {
				if strings.HasSuffix(n, suf) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			addrs, err := id.res.LookupHost(ctx, n)
			if err != nil {
				continue
			}
			for _, a := range addrs {
				if pa, err := netip.ParseAddr(a); err == nil && pa.Unmap() == ip.Unmap() {
					ok = true
					break outer
				}
			}
		}
	}
	ttl := 24 * time.Hour
	if !ok {
		ttl = time.Hour
	}
	id.cacheMu.Lock()
	if len(id.cache) > 100000 {
		id.cache = map[string]rdnsEntry{}
	}
	id.cache[key] = rdnsEntry{ok: ok, expires: time.Now().Add(ttl)}
	id.cacheMu.Unlock()
	return ok
}
