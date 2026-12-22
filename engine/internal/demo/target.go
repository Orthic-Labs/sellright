package demo

import (
	"net/url"
	"strings"
)

// target is what `new URL(req.url, 'http://' + host)` makes of a request.
type target struct {
	host, hostname, path string
	query, search        string
}

func parseTarget(host, requestURI string) (target, bool) {
	rest := strings.ReplaceAll(requestURI, `\`, "/")
	rest, _, _ = strings.Cut(rest, "#")
	rest, query, _ := strings.Cut(rest, "?")
	// "//name/..." and "http://name/..." name a host of their own, which then has to pass the host list.
	lower := strings.ToLower(rest)
	for _, scheme := range []string{"http://", "https://", "//"} {
		if strings.HasPrefix(lower, scheme) {
			authority := strings.TrimLeft(rest[len(scheme):], "/")
			i := strings.IndexByte(authority, '/')
			if i < 0 {
				i = len(authority)
			}
			host, rest = authority[:i], authority[i:]
			break
		}
	}
	u, err := url.Parse("http://" + host)
	if host == "" || err != nil || u.User != nil || u.Host != host {
		return target{}, false
	}
	t := target{host: urlHost("http", host), hostname: strings.ToLower(u.Hostname()), path: normalPath(rest), query: query}
	if query != "" {
		t.search = "?" + query
	}
	return t, true
}

// normalPath resolves dot segments, written out or as %2e, and encodes what URL.pathname encodes.
func normalPath(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	var out []string
	for i, s := range parts {
		last := i == len(parts)-1
		switch strings.ReplaceAll(strings.ToLower(s), "%2e", ".") {
		case ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, encodeSegment(s))
			continue
		}
		if last {
			out = append(out, "")
		}
	}
	return "/" + strings.Join(out, "/")
}

func encodeSegment(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		c := s[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("\"<>`{}", c) >= 0 {
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
