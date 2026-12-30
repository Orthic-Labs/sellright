// Package weburl reads the web addresses an operator or a shop's staff write, as the TypeScript engine's URL parser does.
package weburl

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/delivery/idna"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

var special = map[string]string{"http": "80", "https": "443", "ws": "80", "wss": "443", "ftp": "21"}

var (
	scheme      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.\-]*$`)
	numberLabel = regexp.MustCompile(`^(?:\d+|0[xX][0-9a-fA-F]*)$`)
)

// Hostname is new URL(raw).hostname, for what an operator writes as a store's hostname. false where new URL throws.
func Hostname(raw string) (string, bool) {
	raw = strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' })
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(raw)
	name, rest, ok := strings.Cut(raw, ":")
	if !ok || !scheme.MatchString(name) {
		return "", false
	}
	name = strings.ToLower(name)
	_, isSpecial := special[name]
	if name == "file" {
		return "", false // not a shop's address
	}
	if isSpecial {
		rest = strings.TrimLeft(strings.ReplaceAll(rest, `\`, "/"), "/")
	} else if rest, ok = strings.CutPrefix(rest, "//"); !ok {
		return "", true
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	at := strings.LastIndexByte(rest, '@')
	credentials := at >= 0
	rest = rest[at+1:]
	host, port := rest, ""
	if strings.HasPrefix(rest, "[") {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", false
		}
		host, port = rest[:end+1], rest[end+1:]
		if port != "" && port[0] != ':' {
			return "", false
		}
		port = strings.TrimPrefix(port, ":")
	} else if i := strings.IndexByte(rest, ':'); i >= 0 {
		host, port = rest[:i], rest[i+1:]
		if host == "" {
			return "", false
		}
	}
	if port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", false
		}
	}
	if host == "" {
		return "", !isSpecial && !credentials && port == ""
	}
	if strings.HasPrefix(host, "[") {
		a, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", false
		}
		if a.Is4In6() { // the URL standard writes these in hexadecimal
			b := a.As16()
			return "[::ffff:" + strconv.FormatUint(uint64(b[12])<<8|uint64(b[13]), 16) + ":" + strconv.FormatUint(uint64(b[14])<<8|uint64(b[15]), 16) + "]", true
		}
		return "[" + a.String() + "]", true
	}
	if !isSpecial { // an opaque host keeps its spelling; only controls and non-ASCII are percent-encoded
		if strings.ContainsAny(host, " <>[]^|\\\x00") {
			return "", false
		}
		var b strings.Builder
		for _, c := range []byte(host) {
			if c < 0x20 || c >= 0x7f {
				fmt.Fprintf(&b, "%%%02X", c)
			} else {
				b.WriteByte(c)
			}
		}
		return b.String(), true
	}
	decoded, err := url.PathUnescape(host)
	if err != nil {
		decoded = host
	}
	ascii, err := idna.ToASCII(decoded)
	if err != nil || ascii == "" || strings.ContainsFunc(ascii, func(r rune) bool { return r <= ' ' || r == 0x7f || strings.ContainsRune("#%/:<>?@[\\]^|", r) }) {
		return "", false
	}
	labels := strings.Split(strings.TrimSuffix(ascii, "."), ".")
	if numberLabel.MatchString(labels[len(labels)-1]) {
		return ipv4(labels)
	}
	return ascii, true
}

// ipv4 reads the URL standard's forms of an IPv4 address: fewer than four parts, hexadecimal and octal parts.
func ipv4(parts []string) (string, bool) {
	if len(parts) > 4 {
		return "", false
	}
	var address uint64
	for i, p := range parts {
		base := 10
		switch {
		case len(p) >= 2 && (p[:2] == "0x" || p[:2] == "0X"):
			base, p = 16, p[2:]
		case len(p) >= 2 && p[0] == '0':
			base, p = 8, p[1:]
		}
		var n uint64
		if p != "" {
			var err error
			if n, err = strconv.ParseUint(p, base, 64); err != nil {
				return "", false
			}
		}
		if i < len(parts)-1 {
			if n > 255 {
				return "", false
			}
			address |= n << (8 * (3 - i))
		} else {
			if n >= 1<<(8*(5-len(parts))) {
				return "", false
			}
			address |= n
		}
	}
	return netip.AddrFrom4([4]byte{byte(address >> 24), byte(address >> 16), byte(address >> 8), byte(address)}).String(), true
}

// Storefront is lib/storefront-url.ts normalizeStorefrontUrl: a shop's public address without a trailing slash. Return
// addresses of payments and links in mail are built from it: https only (plain http for a developer's own machine), no
// credentials, query or fragment, and a host that is a DNS name, a dotted IPv4 address or a bracketed IPv6 address.
func Storefront(raw string) (string, bool) {
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "", `\`, "/").Replace(strings.TrimFunc(jsnum.Trim(raw), func(r rune) bool { return r <= ' ' }))
	name, rest, ok := strings.Cut(raw, ":")
	name, rest = strings.ToLower(name), strings.TrimLeft(rest, "/")
	if !ok || (name != "https" && name != "http") {
		return "", false
	}
	host, ok := Hostname(name + "://" + rest)
	if !ok || (name == "http" && host != "localhost" && host != "127.0.0.1" && host != "[::1]") {
		return "", false
	}
	authority, tail := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority, tail = rest[:i], rest[i:]
	}
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		if strings.Trim(authority[:at], ":") != "" {
			return "", false // credentials
		}
		authority = authority[at+1:]
	}
	written, port := authority, ""
	if i := strings.LastIndexByte(authority, ':'); i > strings.LastIndexByte(authority, ']') {
		written, port = authority[:i], authority[i+1:]
	}
	if !plainHost(host, written) {
		return "", false
	}
	tail, fragment, _ := strings.Cut(tail, "#")
	path, query, _ := strings.Cut(tail, "?")
	if query != "" || fragment != "" {
		return "", false
	}
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", false
		}
		if strconv.FormatUint(n, 10) != special[name] {
			host += ":" + strconv.FormatUint(n, 10)
		}
	}
	return strings.TrimRight(name+"://"+host+normalPath(path), "/"), true
}

// Landing is a fixed address a browser is sent to: https, a plain host, no credentials, no fragment, at most 2048 bytes.
// Stricter than Storefront: what is written is what is kept, path and query included.
func Landing(raw string) (string, bool) {
	if len(raw) > 2048 || strings.ContainsAny(raw, `\#`) || strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Host == "" {
		return "", false
	}
	if _, ok := Storefront("https://" + u.Host); !ok {
		return "", false
	}
	return raw, true
}

var dnsName = regexp.MustCompile(`^[a-z0-9_-]+(\.[a-z0-9_-]+)*\.?$`)

// plainHost refuses what the URL standard lets through and no shop's address holds: other characters in a name, and an
// IPv4 address written any other way than as four decimal parts.
func plainHost(host, written string) bool {
	if strings.HasPrefix(host, "[") {
		return true
	}
	if a, err := netip.ParseAddr(host); err == nil && a.Is4() {
		return strings.ToLower(written) == host
	}
	last := host[strings.LastIndexByte(strings.TrimSuffix(host, "."), '.')+1:]
	return dnsName.MatchString(host) && (last == "" || last[0] < '0' || last[0] > '9')
}

// normalPath is the pathname of an http(s) URL: dot segments resolved, and what the standard encodes in a path encoded.
func normalPath(path string) string {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	out := make([]string, 0, len(segments))
	for i, s := range segments {
		switch strings.ReplaceAll(strings.ToLower(s), "%2e", ".") {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		case ".":
		default:
			var b strings.Builder
			for _, c := range []byte(s) {
				if c <= 0x20 || c >= 0x7f || strings.IndexByte("\"#<>?^`{}", c) >= 0 {
					fmt.Fprintf(&b, "%%%02X", c)
				} else {
					b.WriteByte(c)
				}
			}
			out = append(out, b.String())
			continue
		}
		if i == len(segments)-1 {
			out = append(out, "")
		}
	}
	return "/" + strings.Join(out, "/")
}
