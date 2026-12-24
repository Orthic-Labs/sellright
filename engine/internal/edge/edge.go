package edge

import (
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"slices"
	"strings"
	"time"
)

// bodyLimit is the largest request that passes: the admin's upload limit (10 MiB) and its envelope. The API has tighter limits
// of its own behind it.
const bodyLimit = 11 << 20

// cloudflare is https://www.cloudflare.com/ips/ as of 2026-10-16. CF-Connecting-IP is believed on a connection from one of
// these alone.
var cloudflare = prefixes("173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18", "108.162.192.0/18", "190.93.240.0/20",
	"188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17", "162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32", "2a06:98c0::/29", "2c0f:f248::/32")

func prefixes(list ...string) (out []netip.Prefix) {
	for _, p := range list {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// The names a public route of the engine answers on: the admin's domain (and any name that is not a storefront's), and every
// storefront domain.
const (
	onAdmin = 1 << iota
	onShop
)

// owned are the public routes outside /v1 and /assets that are the engine's: every such route of server/routes.json, by
// method and exact path. All answer on both kinds of name. An installed app may have been given either the API's address or
// the product's website: licences are found by app key, not by host. Saved passwords (the app file) are those of the admin's
// domain for the admin app and of the shop's domain for shoppers. The storefront has no page at any of these paths; every
// other path under /api/, /releases/ and /.well-known/ stays with whoever owns the name.
var owned = []struct {
	method, path string
	names        int
}{
	{http.MethodPost, "/api/licenses/activate", onAdmin | onShop},
	{http.MethodPost, "/api/licenses/refresh", onAdmin | onShop},
	{http.MethodPost, "/api/licenses/deactivate", onAdmin | onShop},
	{http.MethodPost, "/api/licenses/trial", onAdmin | onShop},
	{http.MethodGet, "/releases/latest.json", onAdmin | onShop},
	{http.MethodGet, "/.well-known/apple-app-site-association", onAdmin | onShop},
}

// engines reports whether this request on this kind of name is for one of the owned routes. HEAD goes with GET, and a
// browser's preflight with the route it asks about: the API answers both.
func engines(r *http.Request, name int) bool {
	method := r.Method
	switch method {
	case http.MethodHead:
		method = http.MethodGet
	case http.MethodOptions:
		method = r.Header.Get("Access-Control-Request-Method")
	}
	for _, o := range owned {
		if o.path == r.URL.Path && o.method == method && o.names&name != 0 {
			return true
		}
	}
	return false
}

// Edge routes a public request. Make one with New.
type Edge struct {
	cfg    Config
	api    http.Handler
	admin  http.Handler
	assets http.Handler
	shop   *httputil.ReverseProxy
	log    *slog.Logger
}

// New puts the public side in front of api. admin is the built admin, nil when the binary has none.
func New(cfg Config, api http.Handler, admin fs.FS, log *slog.Logger) (*Edge, error) {
	pages, err := newAdmin(admin)
	if err != nil {
		return nil, err
	}
	e := &Edge{cfg: cfg, api: api, admin: pages, assets: assets(cfg.AssetDir), log: log}
	e.shop = &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(cfg.Upstream)
			// The storefront finds its store by the public name. It listens on this machine only and believes these headers.
			p.Out.Host = p.In.Host
			p.Out.Header.Set("X-Forwarded-Host", p.In.Host)
			p.Out.Header.Set("X-Forwarded-Proto", e.scheme(p.In))
			// Without HTTPS here a proxy is in front, and it says who the visitor is.
			if cfg.TLS || p.In.Header.Get("X-Real-IP") == "" {
				p.Out.Header.Set("X-Real-IP", address(p.In.RemoteAddr))
			}
		},
		Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext, ResponseHeaderTimeout: time.Minute, MaxIdleConnsPerHost: 64, IdleConnTimeout: 90 * time.Second},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Error("storefront did not answer", "err", err)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "The shop is starting or not reachable. Please try again in a moment.", http.StatusBadGateway)
		},
	}
	return e, nil
}

// address is the host of host:port.
func address(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return remote
	}
	return host
}

// client is who really sent the request, as host:port. Behind Cloudflare that is what Cloudflare says; otherwise it is the
// other end of the connection.
func client(r *http.Request) string {
	peer, err := netip.ParseAddr(address(r.RemoteAddr))
	if err != nil {
		return r.RemoteAddr
	}
	peer = peer.Unmap()
	if !slices.ContainsFunc(cloudflare, func(p netip.Prefix) bool { return p.Contains(peer) }) {
		return r.RemoteAddr
	}
	visitor, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("CF-Connecting-IP")))
	if err != nil {
		return r.RemoteAddr
	}
	return net.JoinHostPort(visitor.String(), "0")
}

func (e *Edge) scheme(r *http.Request) string {
	if e.cfg.TLS || r.Header.Get("X-Forwarded-Proto") == "https" {
		return "https"
	}
	return "http"
}

func (e *Edge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	if e.cfg.TLS {
		// Nothing is in front of this process but, perhaps, Cloudflare: whatever a visitor claims about addresses and hosts goes.
		r.RemoteAddr = client(r)
		for _, name := range []string{"X-Real-IP", "X-Forwarded-For", "X-Forwarded-Host", "CF-Connecting-IP", "Forwarded"} {
			r.Header.Del(name)
		}
		r.Header.Set("X-Forwarded-Proto", "https")
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	host := strings.ToLower(r.Host)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	shop := slices.Contains(e.cfg.Storefronts, host)
	if e.cfg.TLS && !shop && host != e.cfg.Domain {
		http.Error(w, "No such site.", http.StatusMisdirectedRequest)
		return
	}
	name := onAdmin
	if shop {
		name = onShop
	}
	switch path := r.URL.Path; {
	case path == "/v1" || strings.HasPrefix(path, "/v1/") || engines(r, name):
		e.api.ServeHTTP(w, r)
	case strings.HasPrefix(path, "/assets/"):
		e.assets.ServeHTTP(w, r)
	case shop:
		e.shop.ServeHTTP(w, r)
	default:
		e.admin.ServeHTTP(w, r)
	}
}

// Handler is the edge with compression.
func (e *Edge) Handler() http.Handler { return compress(e) }
