// Package outbound makes requests to addresses an operator typed in: webhooks, mailing-list servers and similar. It
// refuses private, special and own-host addresses, connects only to the address it checked, follows no redirect and
// buffers a bounded response.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// MaxResponseBytes caps a peer's response. The largest legitimate ones are paginated lists and campaign HTML.
const MaxResponseBytes = 8 << 20

var (
	ErrPrivate      = errors.New("Outbound URL must not target private network hosts")
	ErrPrivateDNS   = errors.New("Outbound URL must not resolve to private network addresses")
	ErrSelf         = errors.New("Outbound URL must not target this host")
	ErrSelfDNS      = errors.New("Outbound URL must not resolve to this host")
	ErrUnresolved   = errors.New("Outbound URL host could not be resolved")
	ErrRedirect     = errors.New("Outbound redirects are not allowed")
	ErrInTheClear   = errors.New("Outbound credentials need an https address")
	ErrTooLarge     = errors.New("Outbound response exceeds 8388608 byte limit")
	ErrLimit        = errors.New("Outbound response is larger than expected")
	ErrBodyless     = errors.New("Outbound response must not contain a body")
	ErrDeadline     = errors.New("request deadline exceeded")
	errInventory    = errors.New("Invalid OUTBOUND_SELF_IPS inventory")
	errInterface    = errors.New("Invalid host network interface address")
	errTestOverride = errors.New("outbound test hooks are refused unless NODE_ENV=test")
)

// Options configures a Client. The hooks replace DNS, the host's addresses and the connection in tests.
type Options struct {
	Env     string // NODE_ENV
	SelfIPs string // OUTBOUND_SELF_IPS: public addresses of this host that its interfaces do not show

	TestLookup     func(ctx context.Context, host string) ([]netip.Addr, error)
	TestInterfaces func() ([]net.Addr, error)
	TestDial       func(ctx context.Context, network, address string) (net.Conn, error)
	TestPlain      bool // the stand-ins speak no TLS: credentials may go to http addresses
}

type Client struct {
	inventory  map[netip.Addr]bool
	lookup     func(ctx context.Context, host string) ([]netip.Addr, error)
	interfaces func() ([]net.Addr, error)
	dial       func(ctx context.Context, network, address string) (net.Conn, error)
	plain      bool
}

func New(o Options) (*Client, error) {
	if (o.TestLookup != nil || o.TestInterfaces != nil || o.TestDial != nil || o.TestPlain) && o.Env != "test" {
		return nil, errTestOverride
	}
	c := &Client{inventory: map[netip.Addr]bool{}, lookup: lookup, interfaces: net.InterfaceAddrs, plain: o.TestPlain,
		dial: (&net.Dialer{Timeout: 30 * time.Second}).DialContext}
	if strings.TrimSpace(o.SelfIPs) != "" {
		for s := range strings.SplitSeq(o.SelfIPs, ",") {
			ip, err := netip.ParseAddr(strings.TrimSpace(s))
			if err != nil || ip.Zone() != "" {
				return nil, errInventory
			}
			c.inventory[ip.Unmap()] = true
		}
	}
	if o.TestLookup != nil {
		c.lookup = o.TestLookup
	}
	if o.TestInterfaces != nil {
		c.interfaces = o.TestInterfaces
	}
	if o.TestDial != nil {
		c.dial = o.TestDial
	}
	return c, nil
}

func lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func blockedPrefixes() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "127.0.0.0/8", "100.64.0.0/10", "169.254.0.0/16", "172.16.0.0/12", "192.168.0.0/16",
		"192.0.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127",        // unspecified and loopback
		"fc00::/7",      // unique local
		"fe80::/10",     // link local
		"ff00::/8",      // multicast
		"2001:db8::/32", // documentation
		"2001::/32",     // Teredo
		"2002::/16",     // 6to4
		"64:ff9b::/32",  // NAT64
		"100::/64",      // discard only
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

// IsPrivateOrSpecial reports an address that must not be contacted. Anything that is not a plain address is blocked.
func IsPrivateOrSpecial(address string) bool {
	ip, err := netip.ParseAddr(normalizeHost(address))
	return err != nil || blocked(ip)
}

func blocked(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Zone() != "" {
		return true
	}
	ip = ip.Unmap() // an IPv4 address written as IPv6 is judged as IPv4
	for _, p := range blockedPrefixes() {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func normalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

func privateName(h string) bool {
	switch h {
	case "localhost", "localhost.localdomain", "ip6-localhost", "ip6-loopback":
		return true
	}
	return strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local")
}

// self returns the host's own addresses. It reads the interfaces on every check: they change at run time.
func (c *Client) self() (map[netip.Addr]bool, error) {
	out := map[netip.Addr]bool{}
	for ip := range c.inventory {
		out[ip] = true
	}
	addrs, err := c.interfaces()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		s, _, _ := strings.Cut(a.String(), "/")
		ip, err := netip.ParseAddr(s)
		if err != nil {
			return nil, errInterface
		}
		out[ip.WithZone("").Unmap()] = true
	}
	return out, nil
}

// check parses raw, resolves it and returns the one address the request may use. Every address the name resolves to
// must be allowed, not only the one chosen.
func (c *Client) check(ctx context.Context, raw string) (target, netip.Addr, error) {
	none := netip.Addr{}
	if err := ctx.Err(); err != nil {
		return target{}, none, context.Cause(ctx)
	}
	if strings.TrimSpace(raw) == "" {
		return target{}, none, errRequired
	}
	if jsnum.Len(raw) > 2048 {
		return target{}, none, errTooLong
	}
	t, err := parse(raw)
	if err != nil {
		return target{}, none, err
	}
	host := normalizeHost(t.host)
	if host == "" || privateName(host) {
		return target{}, none, ErrPrivate
	}
	if t.ip.IsValid() {
		if blocked(t.ip) {
			return target{}, none, ErrPrivate
		}
		own, err := c.self()
		if err != nil {
			return target{}, none, err
		}
		if own[t.ip.Unmap()] {
			return target{}, none, ErrSelf
		}
		return t, t.ip, nil
	}
	ips, err := c.lookup(ctx, host)
	if ctx.Err() != nil {
		return target{}, none, context.Cause(ctx)
	}
	if err != nil {
		return target{}, none, fmt.Errorf("%w: %w", ErrUnresolved, err)
	}
	if len(ips) == 0 {
		return target{}, none, ErrUnresolved
	}
	for _, ip := range ips {
		if blocked(ip) {
			return target{}, none, ErrPrivateDNS
		}
	}
	own, err := c.self() // after the lookup, which can take long enough for the interfaces to change
	if err != nil {
		return target{}, none, err
	}
	for _, ip := range ips {
		if own[ip.Unmap()] {
			return target{}, none, ErrSelfDNS
		}
	}
	return t, ips[0], nil
}

// AssertSafe validates raw and returns it in normal form without its fragment.
func (c *Client) AssertSafe(ctx context.Context, raw string) (string, error) {
	t, _, err := c.check(ctx, raw)
	if err != nil {
		return "", err
	}
	return t.String(), nil
}

// Request is one outbound request. Method "" is GET.
type Request struct {
	Method, URL string
	Header      http.Header
	Body        []byte

	// To takes the body of a successful response as it arrives, up to Limit bytes, instead of Response.Body. Whoever reads it must
	// wait for Do: a body that breaks off or is too long is an error only at its end.
	To    io.Writer
	Limit int64
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Do validates the URL, sends the request to the validated address and buffers the response. The deadline comes from
// ctx. A redirect is an error, after its destination has been checked too, so the error names a private one. A request with an
// Authorization header only goes to an https address.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	t, ip, err := c.check(ctx, r.URL)
	if err != nil {
		return nil, err
	}
	if !t.https && !c.plain && r.Header.Get("Authorization") != "" {
		return nil, ErrInTheClear
	}
	res, err := c.send(ctx, t, ip, r)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil {
		return nil, err
	}
	if res.Status >= 300 && res.Status < 400 {
		if loc := res.Header.Get("Location"); loc != "" {
			next, err := resolveLocation(t, loc)
			if err != nil {
				return nil, err
			}
			if _, _, err := c.check(ctx, next); err != nil {
				return nil, err
			}
		}
		return nil, ErrRedirect
	}
	return res, nil
}

// resolveLocation makes a redirect target absolute, only to report what it points at.
func resolveLocation(base target, loc string) (string, error) {
	if scheme, _, ok := strings.Cut(loc, ":"); ok && isScheme(scheme) {
		return loc, nil
	}
	loc = strings.ReplaceAll(loc, `\`, "/")
	switch {
	case strings.HasPrefix(loc, "//"):
		return base.scheme() + ":" + loc, nil
	case strings.HasPrefix(loc, "/"):
		return base.scheme() + "://" + base.hostPort() + loc, nil
	default:
		dir := base.path[:strings.LastIndexByte(base.path, '/')+1]
		return base.scheme() + "://" + base.hostPort() + dir + loc, nil
	}
}

func (c *Client) send(ctx context.Context, t target, ip netip.Addr, r Request) (*Response, error) {
	port := t.port
	if port == "" {
		port = map[bool]string{true: "443", false: "80"}[t.https]
	}
	pinned := net.JoinHostPort(ip.String(), port)
	tr := &http.Transport{ // one connection to one checked address, so nothing is pooled or proxied
		DialContext:         func(ctx context.Context, network, _ string) (net.Conn, error) { return c.dial(ctx, network, pinned) },
		TLSHandshakeTimeout: 30 * time.Second,
		DisableKeepAlives:   true,
		DisableCompression:  true, // the cap counts what is buffered
	}
	defer tr.CloseIdleConnections()
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, t.String(), strings.NewReader(string(r.Body)))
	if err != nil {
		return nil, err
	}
	req.GetBody = nil
	if len(r.Body) == 0 {
		req.Body = http.NoBody
	}
	for k, v := range r.Header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header["User-Agent"] = []string{""} // sends none, as the source
	}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	bodyless := method == http.MethodHead || res.StatusCode == 204 || res.StatusCode == 205 || res.StatusCode == 304
	if r.To != nil && !bodyless && res.StatusCode < 300 {
		if res.ContentLength > r.Limit {
			return nil, ErrLimit
		}
		n, err := io.Copy(r.To, io.LimitReader(res.Body, r.Limit+1))
		if err != nil {
			return nil, err
		}
		if n > r.Limit {
			return nil, ErrLimit
		}
		return &Response{Status: res.StatusCode, Header: res.Header}, nil
	}
	if !bodyless && res.ContentLength > MaxResponseBytes {
		return nil, ErrTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if bodyless && len(body) > 0 {
		return nil, ErrBodyless
	}
	if len(body) > MaxResponseBytes {
		return nil, ErrTooLarge
	}
	return &Response{Status: res.StatusCode, Header: res.Header, Body: body}, nil
}

// WithDeadline runs fn under an absolute deadline covering all of its I/O. fn must pass its context on. The cause of
// an expired context is ErrDeadline.
func WithDeadline(ctx context.Context, d time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeoutCause(ctx, d, ErrDeadline)
	defer cancel()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return fn(ctx)
}
