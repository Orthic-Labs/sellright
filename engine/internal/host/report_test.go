package host

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
)

func listening(t *testing.T) (*Host, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return &Host{ctx: t.Context(), out: &out, err: &errOut}, &out, &errOut
}

// The JSON of `status` is made from settings that are full of secrets, and holds none of them.
func TestStatusJSONHasNoSecrets(t *testing.T) {
	settings := config.ParseEnvFile(site{domain: "admin.shop.io", storefront: "shop.io, www.shop.io", tls: true, email: "me@shop.io", port: "5432"}.settings(dbroles.Secret(32)))
	settings["SMTP_PASS"], settings["STRIPE_SECRET_KEY"] = "synthetic-mail-password", "sk_live_synthetic"
	h, out, errOut := listening(t)
	r := describe(settings, "1.2.3")
	r.Services["sellright"], r.LastBackup = "active", "20260101T000000Z-nightly"
	r.judge(nil)
	must(t, h.printJSON(r))
	h.printStatus(r)
	for name, value := range settings {
		public := name == "SELLRIGHT_DOMAIN" || name == "SELLRIGHT_STOREFRONT_DOMAINS" || len(value) < 12 || strings.HasPrefix(value, "https://") || strings.HasPrefix(value, "/")
		if !public && strings.Contains(out.String()+errOut.String(), value) {
			t.Errorf("%s is shown", name)
		}
	}
	for _, word := range []string{"token", "setup", "postgres://", "sk_live"} {
		if strings.Contains(out.String(), word) {
			t.Errorf("%q is shown", word)
		}
	}
	var got statusReport
	must(t, json.NewDecoder(bytes.NewReader(out.Bytes())).Decode(&got))
	if !got.Healthy || got.AdminURL != "https://admin.shop.io/" || got.ShopURL != "https://shop.io/" || got.Services["sellright"] != "active" {
		t.Fatalf("%+v", got)
	}
}

// What people and their scripts read stays as it was in 0.1.
func TestStatusForPeople(t *testing.T) {
	h, out, _ := listening(t)
	r := describe(map[string]string{"SELLRIGHT_DOMAIN": "admin.shop.io", "SELLRIGHT_STOREFRONT_DOMAINS": "shop.io"}, "1.2.3")
	r.Services["sellright"], r.Services["storefront"], r.LastBackup, r.Maintenance = "active", "failed", "none", true
	r.judge(errors.New("GET /v1/readyz: 503"))
	h.printStatus(r)
	want := "SellRight 1.2.3\nAdmin       https://admin.shop.io/\nShop        https://shop.io/\nsellright   active\nstorefront  failed\n" +
		"Maintenance on: shoppers see a maintenance page (sudo sellright maintenance off)\nLast backup none\n"
	if out.String() != want || r.Problem != "the service is not well: GET /v1/readyz: 503 (see: sudo sellright logs)" {
		t.Fatalf("%q %q", out, r.Problem)
	}
}

func TestUpdateCheckJSON(t *testing.T) {
	answer := "0.2.0\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer == "" || r.URL.Path != "/latest/download/VERSION" {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	check := func(have string) (updateReport, error, string) {
		h, out, errOut := listening(t)
		want, err := h.candidate(nil)
		err = h.tellUpdate(have, want, err)
		var r updateReport
		must(t, json.Unmarshal(out.Bytes(), &r))
		return r, err, out.String() + errOut.String()
	}
	t.Setenv("SELLRIGHT_RELEASES_URL", server.URL)
	if r, err, _ := check("0.1.2"); err != nil || r != (updateReport{Schema: 1, Installed: "0.1.2", Candidate: "0.2.0", UpdateAvailable: true}) {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err, _ := check("0.2.0"); err != nil || r.UpdateAvailable {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err, _ := check("0.3.0"); err != nil || r.UpdateAvailable {
		t.Fatalf("%+v %v", r, err)
	}
	// An address may hold a password: it is not repeated.
	answer = ""
	for _, address := range []string{strings.Replace(server.URL, "http://", "http://someone:synthetic-password@", 1), "http://someone:synthetic-password@127.0.0.1:1", "http://someone:synthetic-password@bad host"} {
		t.Setenv("SELLRIGHT_RELEASES_URL", address)
		r, err, all := check("0.1.2")
		if !errors.Is(err, errReported) || r.Problem == "" || r.UpdateAvailable || strings.Contains(all, "synthetic-password") {
			t.Fatalf("%+v %v", r, err)
		}
	}
	// Without --check it is a wrong option: words, and no document.
	for _, args := range [][]string{{"--json"}, {"--json", "--check=false"}} {
		h, out, errOut := listening(t)
		if code := h.exit("update", args, h.update(args)); code != 2 || out.Len() > 0 || !strings.Contains(errOut.String(), "--check") {
			t.Errorf("%v: exit %d, %q, %q", args, code, out, errOut)
		}
	}
}

// Whether JSON was asked for is read as the flags are.
func TestAnswersJSON(t *testing.T) {
	h, _, _ := listening(t)
	for _, c := range []struct {
		name, args string
		want       bool
	}{
		{"status", "--json", true}, {"status", "--json=1", true}, {"status", "-json=t", true}, {"status", "--json=TRUE", true},
		{"status", "--json --json=false", false}, {"status", "--json=false --json", true}, {"status", "--json=0", false},
		{"status", "json", false}, {"status", "-- --json", false},
		{"preflight", "--domain --json", false}, {"preflight", "--domain=a.shop.io --json", true},
		{"update", "--json", false}, {"update", "--json --check", true}, {"update", "1.2.3 --check=T --json", true},
		{"update", "--check --json --check=false", false}, {"update", "--files --check --json", false},
		{"backup", "--json", false},
	} {
		if got := h.answersJSON(c.name, strings.Fields(c.args)); got != c.want {
			t.Errorf("%s %s: %t", c.name, c.args, got)
		}
	}
}

// A port of an installed server is well only when what answers there is SellRight, is well itself, and serves the names of the
// settings. The engine's public side is the real one here.
func TestLocalAnswer(t *testing.T) {
	status := map[string]int{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := status[r.URL.Path]; code != 0 {
			w.WriteHeader(code)
		}
	})
	shop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("shop")) }))
	defer shop.Close()
	upstream, err := url.Parse(shop.URL)
	must(t, err)
	listen := func(h http.Handler) string {
		server := httptest.NewServer(h)
		t.Cleanup(server.Close)
		return strings.TrimPrefix(server.URL, "http://")
	}
	running := edge.Config{Domain: "admin.shop.io", Storefronts: []string{"shop.io", "www.shop.io"}, Upstream: upstream}
	front, err := edge.New(running, api, fstest.MapFS{"index.html": {Data: []byte("<html>admin</html>")}}, slog.New(slog.DiscardHandler))
	must(t, err)
	behindProxy, alone := listen(front.Handler()), listen(api)

	is := func(what string, err error, well bool) {
		t.Helper()
		if (err == nil) != well {
			t.Errorf("%s: %v", what, err)
		}
	}
	good := site{domain: "admin.shop.io", storefront: "shop.io,www.shop.io"}
	renamed := []site{{domain: "admin.shop.io", storefront: "new.shop.io"}, {domain: "admin.shop.io", storefront: "shop.io,new.shop.io"}, {domain: "shop.io"}}
	is("behind a proxy", localAnswer(t.Context(), behindProxy, good), true)
	for _, s := range renamed {
		is("not restarted for "+strings.Join(s.names(), " "), localAnswer(t.Context(), behindProxy, s), false)
	}
	withTLS := good
	withTLS.tls = true
	is("the API alone", localAnswer(t.Context(), alone, withTLS), true)
	status["/v1/readyz"] = http.StatusServiceUnavailable
	is("no database", localAnswer(t.Context(), behindProxy, good), false)
	status["/v1/readyz"], status["/v1/health"] = 0, http.StatusNotFound
	is("another program on the engine's port", localAnswer(t.Context(), alone, withTLS), false)

	// Port 80 with the engine's own redirect.
	running.TLS = true
	plain := listen(edge.Redirect(running))
	is("port 80", redirectsAll(t.Context(), plain, good), true)
	for _, s := range append(renamed[:2:2], site{domain: "new.shop.io"}) {
		is("port 80, not restarted for "+strings.Join(s.names(), " "), redirectsAll(t.Context(), plain, s), false)
	}
	for _, code := range []int{200, 301, 404} { // another program
		other := listen(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "https://"+r.Host+"/")
			w.WriteHeader(code)
		}))
		is("port 80 of another program", redirectsAll(t.Context(), other, good), false)
	}
}

// The settings of an installed server are read as the engine reads them.
func TestConfigured(t *testing.T) {
	good := func() map[string]string {
		return config.ParseEnvFile(site{domain: "admin.shop.io", storefront: "shop.io", tls: true, port: "5432"}.settings(dbroles.Secret(32)))
	}
	mixed := good()
	mixed["SELLRIGHT_DOMAIN"], mixed["SELLRIGHT_STOREFRONT_DOMAINS"] = "Admin.Shop.io", " Shop.io, WWW.shop.io"
	s, certs, err := configured(mixed)
	must(t, err)
	if s.domain != "admin.shop.io" || s.storefront != "shop.io,www.shop.io" || !s.tls || certs != certDir {
		t.Fatalf("%+v %q", s, certs)
	}
	for name, value := range map[string]string{
		"SELLRIGHT_TLS": "yes", "SELLRIGHT_DOMAIN": "", "SELLRIGHT_STOREFRONT_DOMAINS": "https://synthetic-value", "SELLRIGHT_CERT_DIR": "certs",
	} {
		bad := good()
		bad[name] = value
		if _, _, err := configured(bad); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "synthetic-value") {
			t.Errorf("%s=%q: %v", name, value, err)
		}
	}
}

func TestPreflight(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	certs := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	private, err := x509.MarshalECPrivateKey(key)
	must(t, err)
	issue := func(file, name string, until time.Time) {
		c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name}, NotBefore: now.AddDate(0, -2, 0), NotAfter: until}
		der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
		must(t, err)
		// As the engine keeps them: the key first.
		must(t, os.WriteFile(filepath.Join(certs, file), append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...), 0o600))
	}
	issue("admin.shop.io", "admin.shop.io", now.AddDate(0, 1, 0))
	issue("old.shop.io", "old.shop.io", now.AddDate(0, 0, -1))
	issue("other.shop.io", "someone.else", now.AddDate(0, 1, 0))
	around := surroundings{certDir: certs, now: now,
		machine:  func(site) []probe { return []probe{{"machine", "system", pass, ""}, {"machine", "disk", pass, ""}} },
		portFree: func(string) error { return nil },
		answers:  func(context.Context, string, site) error { return nil },
		// Addresses of a CDN, not of this machine.
		lookup: func(context.Context, string) ([]string, error) { return []string{"203.0.113.7", "2001:db8::7"}, nil },
	}
	result := func(r preflightReport, area, name string) string {
		for _, p := range r.Probes {
			if p.Area == area && p.Name == name {
				return p.Result
			}
		}
		return "none"
	}
	expect := func(r preflightReport, ok bool, want ...string) {
		t.Helper()
		for i := 0; i < len(want); i += 3 {
			if got := result(r, want[i], want[i+1]); got != want[i+2] {
				t.Errorf("%s %s: %s, want %s", want[i], want[i+1], got, want[i+2])
			}
		}
		if r.OK != ok {
			t.Errorf("ok %t: %+v", r.OK, r)
		}
	}
	s := site{domain: "admin.shop.io", storefront: "shop.io", tls: true}

	expect(look(t.Context(), s, false, around), true, "local", "port 443", pass, "local", "port 4100", pass, "dns", "admin.shop.io", pass, "certificate", "https", skip)
	expect(look(t.Context(), s, true, around), true, "certificate", "admin.shop.io", pass, "certificate", "shop.io", warn)

	// DNS is missing: that is told by itself, and the local ports stay well.
	nameless := around
	nameless.lookup = func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }
	expect(look(t.Context(), s, false, nameless), true, "dns", "admin.shop.io", warn, "dns", "shop.io", warn, "local", "port 80", pass)

	// A local port is taken: that is told by itself, and DNS stays well.
	taken := around
	taken.portFree = func(address string) error {
		if address == ":443" {
			return errors.New("port 443 is in use by another program")
		}
		return nil
	}
	expect(look(t.Context(), s, false, taken), false, "local", "port 443", fail, "local", "port 80", pass, "dns", "shop.io", pass)

	expect(look(t.Context(), site{domain: "admin.shop.io"}, true, around), true, "local", "port 443", "none", "certificate", "https", skip, "proxy", "https", warn)
	expect(look(t.Context(), site{domain: "old.shop.io", storefront: "other.shop.io", tls: true}, true, around), false, "certificate", "old.shop.io", fail, "certificate", "other.shop.io", fail, "local", "port 443", pass)

	h, out, errOut := listening(t)
	must(t, h.printJSON(look(t.Context(), s, true, around)))
	if strings.Contains(out.String()+errOut.String(), "PRIVATE") || !json.Valid(out.Bytes()) {
		t.Fatal(out)
	}
	full := around
	full.machine = func(site) []probe { return []probe{{"machine", "disk", fail, "only 1 GB"}} }
	expect(look(t.Context(), s, false, full), false, "machine", "disk", fail)
	expect(look(t.Context(), s, true, full), true, "machine", "disk", warn)
}

// Without the domain, a command that must not ask stops and says which argument it needs.
func TestMissingArgumentsDoNotAsk(t *testing.T) {
	h, out, _ := listening(t)
	if err := h.askSite(&site{}, true); err == nil || !strings.Contains(err.Error(), "--domain") {
		t.Fatal(err)
	}
	if err := h.preflight(nil); err == nil || !strings.Contains(err.Error(), "--domain") || out.Len() > 0 {
		t.Fatal(err)
	}
	pipe, w, err := os.Pipe()
	must(t, err)
	defer pipe.Close()
	w.Close()
	h.in = pipe
	if err := h.confirm("?"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatal(err)
	}
}

// Whatever stops a command that was asked for JSON, a program still gets one document of the known form and a failing exit code.
func TestJSONEvenWhenNothingCanBeRead(t *testing.T) {
	unreadable := errors.New("open /etc/sellright/sellright.env: permission denied")
	for _, c := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{"status", []string{"--json"}, map[string]any{"schema": 1.0, "installed": false, "maintenance": false, "healthy": false, "problem": unreadable.Error()}},
		{"preflight", []string{"--domain", "admin.shop.io", "-json"}, map[string]any{"schema": 1.0, "ok": false, "probes": []any{}, "problem": unreadable.Error()}},
		{"update", []string{"--check", "--json=true"}, map[string]any{"schema": 1.0, "installed": "", "updateAvailable": false, "problem": unreadable.Error()}},
	} {
		h, out, errOut := listening(t)
		if code := h.exit(c.name, c.args, unreadable); code != 1 || errOut.Len() > 0 {
			t.Errorf("%s: exit %d, %q", c.name, code, errOut)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v %s", c.name, err, out)
		}
	}
	for _, c := range []struct {
		name string
		args []string
		err  error
		code int
		said string
	}{
		{"status", nil, unreadable, 1, "sellright: " + unreadable.Error() + "\n"},
		{"backup", []string{"--json"}, unreadable, 1, "sellright: " + unreadable.Error() + "\n"}, // it has no JSON answer
		{"status", []string{"--json"}, errReported, 1, ""},
		{"status", []string{"--json", "--wrong"}, flag.ErrHelp, 2, ""},
	} {
		h, out, errOut := listening(t)
		if code := h.exit(c.name, c.args, c.err); code != c.code || out.Len() > 0 || errOut.String() != c.said {
			t.Errorf("%s %v: exit %d, %q, %q", c.name, c.args, code, out, errOut)
		}
	}
}
