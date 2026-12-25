package edge

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

var quiet = slog.New(slog.DiscardHandler)

func env(pairs ...string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		for i := 0; i < len(pairs); i += 2 {
			if pairs[i] == name {
				return pairs[i+1], true
			}
		}
		return "", false
	}
}

func TestConfig(t *testing.T) {
	if _, on, err := ConfigFrom(env()); on || err != nil {
		t.Fatal("an engine without SELLRIGHT_DOMAIN must have no edge", on, err)
	}
	c, on, err := ConfigFrom(env("SELLRIGHT_DOMAIN", "Admin.Example.com ", "SELLRIGHT_STOREFRONT_DOMAINS", "example.com, www.example.com,example.com", "SELLRIGHT_TLS", "auto", "SELLRIGHT_CERT_DIR", "/var/x"))
	if err != nil || !on || c.Domain != "admin.example.com" || strings.Join(c.Storefronts, " ") != "example.com www.example.com" || !c.TLS || c.Upstream.String() != defaultUpstream {
		t.Fatalf("%+v %v %v", c, on, err)
	}
	for name, bad := range map[string][]string{
		"scheme":      {"SELLRIGHT_DOMAIN", "https://admin.example.com"},
		"port":        {"SELLRIGHT_DOMAIN", "admin.example.com:443"},
		"same name":   {"SELLRIGHT_DOMAIN", "a.example.com", "SELLRIGHT_STOREFRONT_DOMAINS", "a.example.com"},
		"mode":        {"SELLRIGHT_DOMAIN", "a.example.com", "SELLRIGHT_TLS", "on"},
		"no cert dir": {"SELLRIGHT_DOMAIN", "a.example.com", "SELLRIGHT_TLS", "auto"},
		"bare name":   {"SELLRIGHT_DOMAIN", "localhost", "SELLRIGHT_TLS", "auto", "SELLRIGHT_CERT_DIR", "/x"},
		"an address":  {"SELLRIGHT_DOMAIN", "192.0.2.1", "SELLRIGHT_TLS", "auto", "SELLRIGHT_CERT_DIR", "/x"},
		"upstream":    {"SELLRIGHT_DOMAIN", "a.example.com", "SELLRIGHT_STOREFRONT_UPSTREAM", "unix:/x"},
	} {
		if _, _, err := ConfigFrom(env(bad...)); err == nil {
			t.Error(name, "was accepted")
		}
	}
}

// site is an edge in front of an API and a storefront that report what reached them.
func site(t *testing.T, useTLS bool) http.Handler {
	t.Helper()
	report := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			body, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				return
			}
			fmt.Fprintf(w, "%s %s host=%s fwd=%s proto=%s ip=%s cf=%s xff=%s from=%s body=%d", name, r.URL.Path, r.Host, r.Header.Get("X-Forwarded-Host"), r.Header.Get("X-Forwarded-Proto"),
				r.Header.Get("X-Real-IP"), r.Header.Get("CF-Connecting-IP"), r.Header.Get("X-Forwarded-For"), address(r.RemoteAddr), len(body))
		})
	}
	shop := httptest.NewServer(report("shop"))
	t.Cleanup(shop.Close)
	upstream, _ := url.Parse(shop.URL)
	dir := t.TempDir()
	for name, body := range map[string]string{"media/store/a.webp": "picture", "media/_derived/store/a.webp.__medium.webp": "smaller", "media/store/b.svg": "<svg/>", "secret.txt": "no"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../../secret.txt", filepath.Join(dir, "media/store/link.txt")); err != nil {
		t.Fatal(err)
	}
	admin := fstest.MapFS{"index.html": {Data: []byte("<html>admin</html>")}, "admin-static/app-1.js": {Data: []byte(strings.Repeat("let a = 1;\n", 500))}, "favicon.ico": {Data: []byte("icon")}}
	e, err := New(Config{Domain: "admin.example.com", Storefronts: []string{"shop.example.com"}, Upstream: upstream, TLS: useTLS, AssetDir: filepath.Join(dir, "media")}, report("api"), admin, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return e.Handler()
}

func ask(h http.Handler, method, target, from string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = from
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestEachNameGetsItsOwnSite(t *testing.T) {
	h := site(t, true)
	for _, c := range []struct {
		target string
		status int
		want   string
	}{
		{"https://admin.example.com/v1/health", 200, "api /v1/health"},
		{"https://shop.example.com/v1/shop/config", 200, "api /v1/shop/config host=shop.example.com"},
		{"https://shop.example.com/products/knife", 200, "shop /products/knife host=shop.example.com fwd=shop.example.com proto=https ip=198.51.100.7"},
		{"https://admin.example.com/", 200, "<html>admin</html>"},
		{"https://admin.example.com/orders/1001", 200, "<html>admin</html>"},
		{"https://admin.example.com/admin-static/none.js", 404, "Not found"},
		{"https://admin.example.com/v1x", 200, "<html>admin</html>"},
		{"https://shop.example.com/assets/store/a.webp", 200, "picture"},
		{"https://admin.example.com/assets/store/a.webp", 200, "picture"},
		{"https://shop.example.com/assets/store/a.webp?preset=card&format=avif", 200, "smaller"},
		{"https://shop.example.com/assets/store/a.webp?preset=xl", 200, "picture"},
		{"https://shop.example.com/assets/store/a.webp?preset=../../secret", 200, "picture"},
		{"https://admin.example.com/assets/store/", 404, "Not found"},
		{"https://admin.example.com/assets/store/link.txt", 404, "Not found"},
		{"https://admin.example.com/assets/%2e%2e/secret.txt", 404, "Not found"},
		{"https://admin.example.com/assets/store/none.webp", 404, "Not found"},
		{"https://other.example.com/", 421, "No such site."},
	} {
		w := ask(h, "GET", c.target, "198.51.100.7:4000")
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want %d %q", c.target, w.Code, w.Body, c.status, c.want)
		}
	}
	if w := ask(h, "POST", "https://admin.example.com/orders", "198.51.100.7:1"); w.Code != http.StatusMethodNotAllowed {
		t.Error("the admin pages answered a POST:", w.Code)
	}
}

// A visitor who invents an address would get a sign-in budget of their own.
func TestAVisitorCannotClaimAnAddress(t *testing.T) {
	h := site(t, true)
	claims := []string{"X-Real-IP", "10.0.0.1", "X-Forwarded-For", "10.0.0.2", "CF-Connecting-IP", "203.0.113.9", "X-Forwarded-Host", "other.example.com", "X-Forwarded-Proto", "http"}
	for from, want := range map[string]string{"198.51.100.7:4000": "198.51.100.7", "104.16.3.4:4000": "203.0.113.9", "10.0.0.5:4000": "10.0.0.5", "[2606:4700::1]:4000": "203.0.113.9"} {
		for _, target := range []string{"https://admin.example.com/v1/x", "https://shop.example.com/x"} {
			got := ask(h, "GET", target, from, claims...).Body.String()
			if strings.Contains(got, "10.0.0.1") || strings.Contains(got, "10.0.0.2") || strings.Contains(got, "other.example.com") || !strings.Contains(got, "proto=https") {
				t.Errorf("%s from %s: a claim got through: %s", target, from, got)
			}
			if field := map[bool]string{true: "from=", false: "ip="}[strings.Contains(target, "/v1/")]; !strings.Contains(got, field+want+" ") {
				t.Errorf("%s from %s: %s, want %s%s", target, from, got, field, want)
			}
		}
	}
	// Behind a proxy of the merchant's own, that proxy's headers are for the engine's own rules to judge.
	if got := ask(site(t, false), "GET", "http://admin.example.com/v1/x", "127.0.0.1:4000", "X-Real-IP", "203.0.113.9").Body.String(); !strings.Contains(got, "ip=203.0.113.9") {
		t.Error(got)
	}
}

func TestHeadersAndCompression(t *testing.T) {
	h := site(t, true)
	w := ask(h, "GET", "https://admin.example.com/admin-static/app-1.js", "198.51.100.7:1", "Accept-Encoding", "br, gzip")
	z, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := io.ReadAll(z); len(raw) != 5500 || w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Error(len(raw), w.Header())
	}
	page := ask(h, "GET", "https://admin.example.com/", "198.51.100.7:1")
	for name, want := range map[string]string{"Content-Security-Policy": adminCSP, "Cache-Control": "no-cache", "X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff", "Strict-Transport-Security": "max-age=31536000"} {
		if got := page.Header().Get(name); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if again := ask(h, "GET", "https://admin.example.com/", "198.51.100.7:1", "If-None-Match", page.Header().Get("ETag")); again.Code != http.StatusNotModified {
		t.Error("an unchanged page was sent again:", again.Code)
	}
	if svg := ask(h, "GET", "https://shop.example.com/assets/store/b.svg", "198.51.100.7:1"); !strings.Contains(svg.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Error("an uploaded file could run scripts on the shop's origin")
	}
	if off := ask(h, "GET", "https://admin.example.com/", "198.51.100.7:1", "Accept-Encoding", "gzip;q=0"); off.Header().Get("Content-Encoding") != "" {
		t.Error("compressed for a client that refuses it")
	}
}

// A page the storefront streams must arrive in pieces, compressed or not.
func TestAStreamStaysAStream(t *testing.T) {
	next := make(chan struct{})
	s := httptest.NewServer(compress(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "first")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-next
		_, _ = io.WriteString(w, "second")
	})))
	defer s.Close()
	r, err := http.Get(s.URL) // the client asks for gzip and unpacks it
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	if !r.Uncompressed {
		t.Error("not compressed")
	}
	first := make([]byte, 5)
	if _, err := io.ReadFull(r.Body, first); err != nil || string(first) != "first" {
		t.Fatal(string(first), err)
	}
	close(next)
	if rest, err := io.ReadAll(r.Body); err != nil || string(rest) != "second" {
		t.Error(string(rest), err)
	}
}

func TestAnOversizedRequestStops(t *testing.T) {
	r := httptest.NewRequest("POST", "https://admin.example.com/v1/x", bytes.NewReader(make([]byte, bodyLimit+1)))
	w := httptest.NewRecorder()
	site(t, true).ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Error(w.Code)
	}
}

func TestADeadStorefrontSaysSo(t *testing.T) {
	upstream, _ := url.Parse("http://127.0.0.1:1")
	e, err := New(Config{Domain: "admin.example.com", Storefronts: []string{"shop.example.com"}, Upstream: upstream, TLS: true}, http.NotFoundHandler(), nil, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if w := ask(e.Handler(), "GET", "https://shop.example.com/", "198.51.100.7:1"); w.Code != http.StatusBadGateway || w.Header().Get("Cache-Control") != "no-store" {
		t.Error(w.Code, w.Header())
	}
	if w := ask(e.Handler(), "GET", "https://admin.example.com/", "198.51.100.7:1"); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no admin pages") {
		t.Error(w.Code, w.Body)
	}
}

// The admin's own build must work under the policy this package sends, so both name the same one.
func TestThePolicyIsTheAdminsOwn(t *testing.T) {
	raw, err := os.ReadFile("../../../packages/admin/src/lib/csp.ts")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(raw), "CSP_PROD = [")
	list, _, _ = strings.Cut(list, "].join")
	var parts []string
	for line := range strings.Lines(list) {
		if _, rest, ok := strings.Cut(line, `"`); ok {
			directive, _, _ := strings.Cut(rest, `"`)
			parts = append(parts, directive)
		}
	}
	if got := strings.Join(parts, "; "); got != adminCSP {
		t.Errorf("csp.ts has\n%s\nthis package sends\n%s", got, adminCSP)
	}
}

// The whole public side: HTTPS with a stored certificate, HTTP/2, and plain HTTP sent on to HTTPS.
func TestListen(t *testing.T) {
	dir, pool := t.TempDir(), x509.NewCertPool()
	pool.AddCert(storeCertificate(t, dir, "admin.example.com"))
	defer func(a, b string) { plainAddr, secureAddr = a, b }(plainAddr, secureAddr)
	plainAddr, secureAddr = "127.0.0.1:0", "127.0.0.1:0"
	l, err := Listen(Config{Domain: "admin.example.com", TLS: true, CertDir: dir}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Proto) }), quiet)
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan error, 2)
	l.Serve(failed)
	dial := func(ctx context.Context, _, addr string) (net.Conn, error) {
		target := l.sockets[1].Addr().String()
		if strings.HasSuffix(addr, ":80") {
			target = l.sockets[0].Addr().String()
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", target)
	}
	c := &http.Client{Transport: &http.Transport{DialContext: dial, TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true}}
	r, err := c.Get("http://admin.example.com/orders?x=1")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if string(body) != "HTTP/2.0" || r.Request.URL.String() != "https://admin.example.com/orders?x=1" {
		t.Error(string(body), r.Request.URL)
	}
	if _, err := c.Get("https://other.example.com/"); err == nil {
		t.Error("a name that is not configured got a certificate")
	}
	if r, err := c.Get("http://other.example.com/"); err != nil || r.StatusCode != http.StatusMisdirectedRequest {
		t.Error("a name that is not configured was sent on", err)
	}
	c.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := l.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

// An owner whose certificate does not come finds the reason in the log, once; a scanner's made-up names leave no trace.
func TestAMissingCertificateIsExplained(t *testing.T) {
	var out bytes.Buffer
	get := explain(func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return nil, errors.New("no such host") }, []string{"admin.example.com"}, slog.New(slog.NewTextHandler(&out, nil)))
	for _, name := range []string{"Admin.example.com", "admin.example.com.", "scan.example.net", ""} {
		if _, err := get(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Error("the error is gone")
		}
	}
	if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, `domain=admin.example.com err="no such host"`) {
		t.Error(s)
	}
}

// storeCertificate puts a self-made certificate where the manager keeps the ones it obtained.
func storeCertificate(t *testing.T, dir, name string) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(60 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: secret}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	if err := os.WriteFile(filepath.Join(dir, name), file, 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}
