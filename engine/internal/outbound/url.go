package outbound

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
)

var (
	errRequired    = errors.New("Outbound URL is required")
	errTooLong     = errors.New("Outbound URL is too long")
	errAbsolute    = errors.New("Outbound URL must be absolute")
	errScheme      = errors.New("Outbound URL must use http or https")
	errCredentials = errors.New("Outbound URL must not include credentials")
)

// target is a parsed http or https URL in the form every browser and Node give it.
type target struct {
	https bool
	host  string     // lower case; an IPv4 host is dotted decimal; no brackets
	ip    netip.Addr // valid when host is an address
	port  string     // "" = default
	path  string     // starts with "/"
	query string     // with its "?", or ""
}

func (t target) scheme() string {
	if t.https {
		return "https"
	}
	return "http"
}

func (t target) hostPort() string {
	h := t.host
	if t.ip.Is6() {
		h = "[" + h + "]"
	}
	if t.port != "" {
		h += ":" + t.port
	}
	return h
}

func (t target) String() string { return t.scheme() + "://" + t.hostPort() + t.path + t.query }

// parse follows the WHATWG URL rules for http and https, which net/url does not: "http://0x7f.1/" and
// "http://2130706433/" are 127.0.0.1, "\" is "/", and tabs and newlines vanish. A check made on one reading of a URL is
// worthless when the request uses another. Hosts outside ASCII are refused; the punycode form works.
func parse(raw string) (target, error) {
	s := strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' })
	s = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(s)
	scheme, rest, ok := strings.Cut(s, ":")
	if !ok || !isScheme(scheme) {
		return target{}, errAbsolute
	}
	var t target
	defaultPort := "80"
	switch strings.ToLower(scheme) {
	case "http":
	case "https":
		t.https, defaultPort = true, "443"
	default:
		return target{}, errScheme
	}
	rest = strings.TrimLeft(rest, `/\`)
	rest, _, _ = strings.Cut(rest, "#")
	authority := rest
	if i := strings.IndexAny(rest, `/\?`); i >= 0 {
		authority, rest = rest[:i], rest[i:]
	} else {
		rest = ""
	}
	var credentials bool
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		credentials = authority[:i] != "" && authority[:i] != ":"
		authority = authority[i+1:]
	}
	host, port := authority, ""
	if i := strings.LastIndexByte(authority, ':'); i > strings.LastIndexByte(authority, ']') {
		host, port = authority[:i], authority[i+1:]
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || port[0] == '+' {
			return target{}, errAbsolute
		}
		if port = strconv.FormatUint(n, 10); port != defaultPort {
			t.port = port
		}
	}
	if !t.setHost(host) {
		return target{}, errAbsolute
	}
	if credentials {
		return target{}, errCredentials
	}
	p, q, hasQuery := strings.Cut(rest, "?")
	t.path = normalizePath(p)
	if hasQuery && q != "" {
		t.query = "?" + encodeSet(q, "\"#<>'")
	} else if hasQuery {
		t.query = "?"
	}
	return t, nil
}

func isScheme(s string) bool {
	for i := range len(s) {
		c := s[i] | 0x20
		if 'a' <= c && c <= 'z' || i > 0 && ('0' <= s[i] && s[i] <= '9' || strings.IndexByte("+-.", s[i]) >= 0) {
			continue
		}
		return false
	}
	return s != ""
}

func (t *target) setHost(h string) bool {
	if strings.HasPrefix(h, "[") {
		if !strings.HasSuffix(h, "]") || strings.Contains(h, "%") {
			return false
		}
		ip, err := netip.ParseAddr(h[1 : len(h)-1])
		if err != nil || !ip.Is6() {
			return false
		}
		t.ip, t.host = ip, ipv6String(ip)
		return true
	}
	b := make([]byte, 0, len(h))
	for i := 0; i < len(h); i++ {
		if h[i] == '%' && i+2 < len(h) {
			if n, err := strconv.ParseUint(h[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(n))
				i += 2
				continue
			}
		}
		b = append(b, h[i])
	}
	h = strings.ToLower(string(b))
	for i := range len(h) {
		if h[i] <= ' ' || h[i] >= 0x7f || strings.IndexByte(`#/:<>?@[\]^|%`, h[i]) >= 0 {
			return false
		}
	}
	if h == "" {
		return false
	}
	if ip, isNumber, ok := parseIPv4(h); isNumber {
		if !ok {
			return false
		}
		t.ip, h = ip, ip.String()
	}
	t.host = h
	return true
}

// parseIPv4 reads the decimal, octal and hexadecimal one- to four-part forms. isNumber is true when the last label is
// numeric, in which case the host is an address or it is invalid, never a name.
func parseIPv4(h string) (_ netip.Addr, isNumber, ok bool) {
	parts := strings.Split(h, ".")
	if parts[len(parts)-1] == "" {
		if len(parts) == 1 {
			return netip.Addr{}, false, false
		}
		parts = parts[:len(parts)-1]
	}
	number := func(s string) (uint64, bool) {
		if s == "" {
			return 0, false
		}
		base := 10
		if strings.HasPrefix(s, "0x") {
			s, base = s[2:], 16
		} else if len(s) > 1 && s[0] == '0' {
			s, base = s[1:], 8
		}
		if s == "" {
			return 0, true
		}
		if strings.ContainsAny(s, "+-_") {
			return 0, false
		}
		n, err := strconv.ParseUint(s, base, 64)
		if errors.Is(err, strconv.ErrRange) {
			return 1 << 40, true // a number, and out of range for every part
		}
		return n, err == nil
	}
	last := parts[len(parts)-1]
	_, numeric := number(last)
	if last == "" || !numeric && strings.Trim(last, "0123456789") != "" {
		return netip.Addr{}, false, false
	}
	if len(parts) > 4 {
		return netip.Addr{}, true, false
	}
	var v uint64
	for i, p := range parts {
		n, ok := number(p)
		if !ok {
			return netip.Addr{}, true, false
		}
		if i < len(parts)-1 {
			if n > 255 {
				return netip.Addr{}, true, false
			}
			v |= n << (8 * (3 - i))
		} else {
			if n >= 1<<(8*(5-len(parts))) {
				return netip.Addr{}, true, false
			}
			v |= n
		}
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true, true
}

// ipv6String compresses the first longest run of two or more zero groups and never writes a dotted tail.
func ipv6String(ip netip.Addr) string {
	b := ip.As16()
	var g [8]uint64
	for i := range g {
		g[i] = uint64(b[2*i])<<8 | uint64(b[2*i+1])
	}
	start, length := -1, 1
	for i := 0; i < 8; i++ {
		j := i
		for j < 8 && g[j] == 0 {
			j++
		}
		if j-i > length {
			start, length = i, j-i
		}
		i = max(i, j-1)
	}
	var s strings.Builder
	for i := 0; i < 8; i++ {
		if i == start {
			s.WriteString("::")
			i += length - 1
			continue
		}
		if i > 0 && i != start+length {
			s.WriteByte(':')
		}
		s.WriteString(strconv.FormatUint(g[i], 16))
	}
	return s.String()
}

func normalizePath(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	var out []string
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, seg := range segments {
		last := i == len(segments)-1
		switch strings.ReplaceAll(strings.ToLower(seg), "%2e", ".") {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		case ".":
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, encodeSet(seg, "\"#<>?^`{}"))
		}
	}
	return "/" + strings.Join(out, "/")
}

func encodeSet(s, set string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	s = strings.ToValidUTF8(s, "�")
	for i := range len(s) {
		if c := s[i]; c <= ' ' || c >= 0x7f || strings.IndexByte(set, c) >= 0 {
			b.WriteString(string([]byte{'%', hex[c>>4], hex[c&15]}))
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
