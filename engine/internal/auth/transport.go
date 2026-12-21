package auth

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Header reads a request header as the TypeScript engine sees it: repeated headers are joined, not cut to the first one,
// and bytes are Latin-1. Taking only the first of two Authorization headers would accept a request the other engine
// refuses.
func Header(r *http.Request, name string) (string, bool) {
	values := r.Header.Values(name)
	if len(values) == 0 {
		return "", false
	}
	sep := ", "
	if strings.EqualFold(name, "Cookie") {
		sep = "; "
	}
	trimmed := make([]string, len(values))
	for i, v := range values {
		trimmed[i] = strings.Trim(v, " \t\r\n")
	}
	return latin1(strings.Join(trimmed, sep)), true
}

func latin1(s string) string {
	for i := range len(s) {
		if s[i] >= 0x80 {
			out := make([]rune, len(s))
			for j := range len(s) {
				out[j] = rune(s[j])
			}
			return string(out)
		}
	}
	return s
}

// jsSpace is \s in a JavaScript regular expression.
const jsSpace = `[\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

var bearerShape = regexp.MustCompile(`(?i)^Bearer` + jsSpace + `+([^\n\r\x{2028}\x{2029}]+)$`)

// Bearer returns the token of an Authorization header, or "".
func Bearer(authorization string) string {
	if m := bearerShape.FindStringSubmatch(authorization); m != nil {
		return m[1]
	}
	return ""
}

func bearerOf(r *http.Request) string {
	h, _ := Header(r, "Authorization")
	return Bearer(h)
}

// RequestPath is the path the TypeScript router matches: dot segments resolved, then percent-decoded except for reserved
// characters, so an encoded slash never becomes a separator. Every path rule in this package uses it, and the router must
// match on the same value.
func RequestPath(r *http.Request) string {
	p := rawPath(r)
	if strings.Contains(p, "%") {
		p = decodeURILoose(strings.ReplaceAll(p, "%25", "%2525"))
	}
	return p
}

// rawPath is URL.pathname: still percent-encoded, dot segments resolved.
func rawPath(r *http.Request) string {
	p := r.URL.EscapedPath()
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !dotSegment.MatchString(p) {
		return p
	}
	var out []string
	parts := strings.Split(p[1:], "/")
	for i, seg := range parts {
		last := i == len(parts)-1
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
			out = append(out, seg)
		}
	}
	return "/" + strings.Join(out, "/")
}

var dotSegment = regexp.MustCompile(`(?i)/(\.|%2e){1,2}(/|$)`)
var escapes = regexp.MustCompile(`(?:%[0-9A-Fa-f]{2})+`)

// decodeURILoose is Hono's tryDecodeURI: decode the whole string, else every run that decodes.
func decodeURILoose(s string) string {
	if out, ok := decodeURI(s); ok {
		return out
	}
	return escapes.ReplaceAllStringFunc(s, func(m string) string {
		if out, ok := decodeURI(m); ok {
			return out
		}
		return m
	})
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// decodeURI leaves the escapes of reserved characters alone and fails on a bad escape or invalid UTF-8.
func decodeURI(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) {
			return "", false
		}
		hi, ok1 := unhex(s[i+1])
		lo, ok2 := unhex(s[i+2])
		if !ok1 || !ok2 {
			return "", false
		}
		if c := hi<<4 | lo; strings.IndexByte(";/?:@&=+$,#", c) >= 0 {
			b.WriteString(s[i : i+3])
		} else {
			b.WriteByte(c)
		}
		i += 2
	}
	return b.String(), utf8.ValidString(b.String())
}

// decodeURIComponent fails on a bad escape or invalid UTF-8.
func decodeURIComponent(s string) (string, bool) {
	out, err := url.PathUnescape(s)
	return out, err == nil && utf8.ValidString(out)
}

// looseBase64 is Buffer.from(s, 'base64'): both alphabets, foreign characters skipped, stops at padding.
func looseBase64(s string) []byte {
	clean := make([]byte, 0, len(s))
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
			clean = append(clean, c)
		case c == '-':
			clean = append(clean, '+')
		case c == '_':
			clean = append(clean, '/')
		case c == '=':
			return decodeWhole(clean)
		}
	}
	return decodeWhole(clean)
}

func decodeWhole(clean []byte) []byte {
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
	}
	out, _ := base64.RawStdEncoding.AppendDecode(nil, bytes.Clone(clean))
	return out
}

// jsNumber writes a finite number of ordinary size as JavaScript does.
func jsNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
