package ratelimit

import (
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

var mappedV4 = regexp.MustCompile(`(?i)^::ffff:(\d+\.\d+\.\d+\.\d+)$`)
var zoneShape = regexp.MustCompile(`^[0-9a-zA-Z.:-]+$`)

// ipFamily is Node's net.isIP: 4, 6 or 0.
func ipFamily(s string) int {
	addr, zone, zoned := strings.Cut(s, "%")
	if zoned && !zoneShape.MatchString(zone) {
		return 0
	}
	a, err := netip.ParseAddr(addr)
	switch {
	case err != nil:
		return 0
	case !a.Is4():
		return 6
	case zoned:
		return 0
	}
	return 4
}

// IPKey is the rate-limit identity of a client address. IPv4 stays whole: people behind one NAT are strangers. IPv6 is
// cut to its /64, because one subscriber normally owns all of it and would otherwise have an endless supply of keys.
// Anything that is not an address passes through. Use it for keys only, never for audit or logs.
func IPKey(ip string) string {
	raw := jsnum.Trim(ip)
	if m := mappedV4.FindStringSubmatch(raw); m != nil {
		return m[1]
	}
	if ipFamily(raw) != 6 {
		return raw
	}
	addr, _, _ := strings.Cut(raw, "%")
	b := netip.MustParseAddr(addr).As16()
	var groups [4]string
	for i := range groups {
		groups[i] = strconv.FormatUint(uint64(b[2*i])<<8|uint64(b[2*i+1]), 16)
	}
	return strings.Join(groups[:], ":") + "::/64"
}

// ClientIP returns the address a request is limited and audited by. Proxy headers count only when the TCP peer is a
// proxy the deployment controls: from anyone else they are the client's own words. X-Forwarded-For is never read.
func (c Config) ClientIP(r *http.Request) string {
	return pickClientIP(func(name string) string { v, _ := auth.Header(r, name); return v }, c, remoteHost(r))
}

// TrustedIngress reports whether the request came through such a proxy. Tenant-routing headers mean something only then.
func (c Config) TrustedIngress(r *http.Request) bool {
	return c.trustedPeer(normalizePeer(remoteHost(r)))
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil { // no TCP peer: an in-process request or a Unix socket
		return ""
	}
	return host
}

func (c Config) trustedPeer(peer string) bool {
	if peer == "" {
		return true
	}
	if len(c.TrustedProxies) > 0 {
		return inCIDRs(peer, c.TrustedProxies)
	}
	return isLocalProxy(peer)
}

func pickClientIP(header func(string) string, c Config, remote string) string {
	peer := normalizePeer(remote)
	if c.trustedPeer(peer) {
		if c.BehindCloudflare {
			if v := header("Cf-Connecting-Ip"); v != "" {
				return v
			}
		}
		if c.TrustedHeader != "" {
			if v := header(c.TrustedHeader); v != "" {
				return v
			}
		}
	}
	if peer == "" {
		return "unknown"
	}
	return peer
}

// normalizePeer strips the IPv4-mapped form of a dual-stack socket. "" means there is no peer address.
func normalizePeer(addr string) string {
	if m := mappedV4.FindStringSubmatch(addr); m != nil {
		addr = m[1]
	}
	if ipFamily(addr) == 0 {
		return ""
	}
	return addr
}

var localV6 = regexp.MustCompile(`(?i)^(::1$|f[cd][0-9a-f]{2}:|fe[89ab][0-9a-f]:)`)

// isLocalProxy: loopback, RFC 1918, CGNAT, link-local and IPv6 unique-local, the only places our own proxy connects from.
func isLocalProxy(addr string) bool {
	if ipFamily(addr) != 4 {
		return localV6.MatchString(addr)
	}
	b := netip.MustParseAddr(addr).As4()
	return b[0] == 127 || b[0] == 10 || (b[0] == 172 && b[1] >= 16 && b[1] <= 31) || (b[0] == 192 && b[1] == 168) ||
		(b[0] == 100 && b[1] >= 64 && b[1] <= 127) || (b[0] == 169 && b[1] == 254)
}

var cidrShape = regexp.MustCompile(`^([^/\s]+)(?:/(\d{1,3}))?$`)

func parseCIDR(raw string) (net string, bits, family int, ok bool) {
	m := cidrShape.FindStringSubmatch(jsnum.Trim(raw))
	if m == nil {
		return "", 0, 0, false
	}
	width := map[int]int{4: 32, 6: 128}[ipFamily(m[1])]
	if width == 0 {
		return "", 0, 0, false
	}
	bits = width
	if m[2] != "" {
		bits, _ = strconv.Atoi(m[2])
	}
	return m[1], bits, ipFamily(m[1]), bits <= width
}

// inCIDRs reports whether addr is in any entry. A malformed entry matches nothing.
func inCIDRs(addr string, cidrs []string) bool {
	family := ipFamily(addr)
	if family == 0 {
		return false
	}
	a := plainAddr(addr)
	for _, raw := range cidrs {
		if n, bits, f, ok := parseCIDR(raw); ok && f == family && netip.PrefixFrom(plainAddr(n), bits).Contains(a) {
			return true
		}
	}
	return false
}

func plainAddr(s string) netip.Addr {
	s, _, _ = strings.Cut(s, "%")
	return netip.MustParseAddr(s)
}
