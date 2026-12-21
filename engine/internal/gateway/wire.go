package gateway

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/unicode"
)

// TestEndpoint redirects a provider client to a fake. It is honoured only when Env is "test" and the URL is a loopback
// http address; the real host becomes the first path segment, as the sandbox's fake provider expects.
type TestEndpoint struct {
	Env     string // NODE_ENV
	BaseURL string // "" = the real provider
}

// Origins returns the function that maps a provider host to the origin requests go to. Provider hosts are constants
// in the client packages; there is no setting that points a production engine at another host.
func (t TestEndpoint) Origins(hosts ...string) (func(host string) string, error) {
	allowed := map[string]string{}
	for _, h := range hosts {
		allowed[h] = "https://" + h
	}
	if t.BaseURL != "" {
		u, err := url.Parse(t.BaseURL)
		if err != nil || t.Env != "test" || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, ErrTestEndpoint
		}
		if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
			return nil, ErrTestEndpoint
		}
		for h := range allowed {
			allowed[h] = strings.TrimRight(t.BaseURL, "/") + "/" + h
		}
	}
	return func(host string) string { return allowed[host] }, nil // an unlisted host yields "", which no request can use
}

// NewHTTPClient is the client for provider calls: no proxy from the environment, no redirects, HTTP/1.1 as the source
// uses, and no transparent gzip unless asked.
func NewHTTPClient(gzip bool) *http.Client {
	var p http.Protocols
	p.SetHTTP1(true)
	return &http.Client{
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     4 * time.Second, // below the usual server idle limit, so a money request rarely meets a dead socket
			MaxIdleConnsPerHost: 8,
			DisableCompression:  !gzip,
			Protocols:           &p,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NoReplay stops net/http from resending the request by itself. When a reused connection dies the transport repeats a
// GET, and a POST that has an Idempotency-Key, without telling the caller: attempts would no longer be bounded.
//
// It decides by looking for a rewindable body and for that header under its canonical name. So the header is stored in
// lower case (names on the wire are case-insensitive), and a GET gets an empty body that cannot be rewound, which sends
// nothing.
func NoReplay(req *http.Request) *http.Request {
	req.GetBody = nil
	if v, ok := req.Header["Idempotency-Key"]; ok {
		delete(req.Header, "Idempotency-Key")
		req.Header["idempotency-key"] = v
	}
	if req.Method == http.MethodGet {
		req.Body = io.NopCloser(strings.NewReader(""))
	}
	return req
}

var (
	errStatus   = errors.New("gateway request did not return success")
	errEmpty    = errors.New("gateway returned an empty response")
	errTooLarge = errors.New("gateway response exceeds limit")
)

// MaxResponseBytes caps a form or XML provider response.
const MaxResponseBytes = 1 << 20

// ReadBody reads a successful response of at most MaxResponseBytes as text. Any other status is an error, including a
// redirect, which is never followed.
func ReadBody(res *http.Response) (string, error) {
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return "", errStatus
	}
	if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusResetContent {
		return "", errEmpty
	}
	b, err := ReadCapped(res.Body, MaxResponseBytes)
	if err != nil {
		return "", err
	}
	return DecodeUTF8(b), nil
}

func ReadCapped(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errTooLarge
	}
	return b, err
}

// DecodeUTF8 decodes as Node does: each maximal invalid sequence becomes one U+FFFD and a byte order mark is kept.
func DecodeUTF8(b []byte) string {
	out, err := unicode.UTF8.NewDecoder().Bytes(b)
	if err != nil {
		return strings.ToValidUTF8(string(b), "�")
	}
	return string(out)
}

// Field is one form field. A slice keeps the order the source sends.
type Field struct{ Name, Value string }

// EncodeForm is URLSearchParams.toString(). url.QueryEscape differs on "*" and "~".
func EncodeForm(fields []Field) string {
	var b strings.Builder
	for i, f := range fields {
		if i > 0 {
			b.WriteByte('&')
		}
		escape(&b, f.Name, "*-._", true)
		b.WriteByte('=')
		escape(&b, f.Value, "*-._", true)
	}
	return b.String()
}

// Escape percent-encodes everything but ASCII letters, digits and the characters in keep.
func Escape(s, keep string) string {
	var b strings.Builder
	escape(&b, s, keep, false)
	return b.String()
}

func escape(b *strings.Builder, s, keep string, plus bool) {
	const hex = "0123456789ABCDEF"
	s = strings.ToValidUTF8(s, "�")
	for i := range len(s) {
		c := s[i]
		switch {
		case 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte(keep, c) >= 0:
			b.WriteByte(c)
		case c == ' ' && plus:
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
}

// Form is a parsed application/x-www-form-urlencoded response.
type Form []Field

// ParseForm is new URLSearchParams(s): it never fails, keeps malformed escapes as text and drops one leading "?".
// url.ParseQuery rejects input the source accepts.
func ParseForm(s string) Form {
	var out Form
	for part := range strings.SplitSeq(strings.TrimPrefix(s, "?"), "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		out = append(out, Field{unescape(k), unescape(v)})
	}
	return out
}

func unescape(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			b = append(b, ' ')
		case s[i] == '%' && i+2 < len(s) && unhex(s[i+1]) >= 0 && unhex(s[i+2]) >= 0:
			b = append(b, byte(unhex(s[i+1])<<4|unhex(s[i+2])))
			i += 2
		default:
			b = append(b, s[i])
		}
	}
	return DecodeUTF8(b)
}

func unhex(c byte) int {
	switch {
	case '0' <= c && c <= '9':
		return int(c - '0')
	case 'a' <= c && c <= 'f':
		return int(c-'a') + 10
	case 'A' <= c && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

// Get returns the first value of name, or nil. Absent and empty differ in stored metadata.
func (f Form) Get(name string) *string {
	for i := range f {
		if f[i].Name == name {
			return &f[i].Value
		}
	}
	return nil
}

// SliceUTF16 is String.prototype.slice(0, n): n counts UTF-16 units, and a pair cut in half becomes U+FFFD, which is
// what the source sends.
func SliceUTF16(s string, n int) string {
	if len(s) <= n {
		return s
	}
	u := utf16.Encode([]rune(s))
	return string(utf16.Decode(u[:min(n, len(u))]))
}

// SignableBody reports whether the source, which decodes the body to text before hashing it, would hash these bytes
// unchanged.
func SignableBody(b []byte) bool {
	return utf8.Valid(b) && !(len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF)
}
