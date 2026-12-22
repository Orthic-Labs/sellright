package operator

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

// urlHostname is new URL(raw).hostname, for what an operator writes as a store's hostname. false where new URL throws.
func urlHostname(raw string) (string, bool) {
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

// storefrontURL is lib/storefront-url.ts normalizeStorefrontUrl: https only (plain http for a developer's own machine),
// no credentials, query or fragment, no trailing slash. adminsettings holds the same function unexported.
func storefrontURL(raw string) (string, bool) {
	raw = strings.NewReplacer("\t", "", "\n", "", "\r", "", `\`, "/").Replace(strings.TrimFunc(jsnum.Trim(raw), func(r rune) bool { return r <= ' ' }))
	name, rest, ok := strings.Cut(raw, ":")
	name, rest = strings.ToLower(name), strings.TrimLeft(rest, "/")
	if !ok || (name != "https" && name != "http") {
		return "", false
	}
	host, ok := urlHostname(name + "://" + rest)
	if !ok || (name == "http" && host != "localhost" && host != "127.0.0.1" && host != "[::1]") {
		return "", false
	}
	// url.Parse refuses an encoded hostname, so it reads only what follows the authority.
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
	u, err := url.Parse("https://x" + strings.ReplaceAll(tail, " ", "%20"))
	if err != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if i := strings.LastIndexByte(authority, ':'); i > strings.LastIndexByte(authority, ']') && i < len(authority)-1 {
		port, err := strconv.ParseUint(authority[i+1:], 10, 16)
		if err != nil {
			return "", false
		}
		if strconv.FormatUint(port, 10) != special[name] {
			host += ":" + strconv.FormatUint(port, 10)
		}
	}
	path, err := u.Parse(u.EscapedPath()) // without dot segments
	if err != nil {
		return "", false
	}
	return strings.TrimRight(name+"://"+host+path.EscapedPath(), "/"), true
}
