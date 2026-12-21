package outbound

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func interfaces() ([]net.Addr, error) {
	return []net.Addr{&net.IPNet{IP: net.ParseIP("93.184.216.34"), Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("fe80::1"), Mask: net.CIDRMask(64, 128)}}, nil
}

func client(t *testing.T, dns map[string][]string, dial func(context.Context, string, string) (net.Conn, error)) *Client {
	t.Helper()
	c, err := New(Options{Env: "test", SelfIPs: "198.41.0.4,2606:4700::1111", TestInterfaces: interfaces, TestDial: dial,
		TestLookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			var out []netip.Addr
			for _, a := range dns[host] {
				out = append(out, netip.MustParseAddr(a))
			}
			return out, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Every verdict and every normalised URL comes from the TypeScript checker, with the same names, interfaces and
// inventory.
func TestMatchesTypeScriptCorpus(t *testing.T) {
	dir := os.Getenv("ENGINE_GATEWAY_CORPUS")
	if dir == "" {
		dir = "testdata"
	}
	f, err := os.Open(dir + "/outbound.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type row struct {
		Kind  string
		In    json.RawMessage
		Out   json.RawMessage
		Error string
	}
	var rows []row
	dns := map[string][]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var r row
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Kind == "dns" {
			if err := json.Unmarshal(r.In, &dns); err != nil {
				t.Fatal(err)
			}
			continue
		}
		rows = append(rows, r)
	}
	c := client(t, dns, nil)
	n, bad := map[string]int{}, 0
	for _, r := range rows {
		n[r.Kind]++
		var in struct{ URL, Address string }
		if err := json.Unmarshal(r.In, &in); err != nil {
			t.Fatal(err)
		}
		switch r.Kind {
		case "url":
			var want string
			_ = json.Unmarshal(r.Out, &want)
			got, err := c.AssertSafe(t.Context(), in.URL)
			if err != nil {
				n["refused"]++
			}
			if errors.Is(err, errScheme) && r.Error == errAbsolute.Error() {
				continue // another scheme that is also malformed: both refuse it, for a different reason
			}
			if errors.Is(err, errAbsolute) && strings.Contains(in.URL, `\\/é`) {
				continue // the path landed in the host position; hosts outside ASCII are refused here on purpose
			}
			if got != want || (err == nil) != (r.Error == "") || (err != nil && err.Error() != r.Error) {
				if bad++; bad <= 20 {
					t.Errorf("%q: got %q %v, want %q %s", in.URL, got, err, want, r.Error)
				}
			}
		case "address":
			if got := IsPrivateOrSpecial(in.Address); string(r.Out) != map[bool]string{true: "true", false: "false"}[got] {
				bad++
				t.Errorf("%q: private %t, want %s", in.Address, got, r.Out)
			}
		}
	}
	if n["url"] == 0 || n["address"] == 0 || n["refused"] == 0 || n["refused"] == n["url"] || len(dns) == 0 {
		t.Errorf("the corpus is missing cases: %v", n)
	}
	t.Logf("%v, %d mismatches", n, bad)
}

func TestInternationalHostsAreRefused(t *testing.T) {
	if _, err := client(t, nil, nil).AssertSafe(t.Context(), "https://bücher.example/"); !errors.Is(err, errAbsolute) {
		t.Errorf("got %v", err)
	}
}

func TestTestHooksNeedTestEnvironment(t *testing.T) {
	for _, env := range []string{"", "production", "development"} {
		if _, err := New(Options{Env: env, TestInterfaces: interfaces}); err == nil {
			t.Errorf("NODE_ENV=%q accepted a test hook", env)
		}
	}
	for _, bad := range []string{"localhost", "1.2.3.4,,", "fe80::1%eth0", "1.2.3.4/8"} {
		if _, err := New(Options{SelfIPs: bad}); err == nil {
			t.Errorf("accepted the inventory %q", bad)
		}
	}
}

func TestRequests(t *testing.T) {
	var hits atomic.Int32
	var seen *http.Request
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		seen, body = r, string(b)
		switch r.URL.Path {
		case "/redirect-private":
			w.Header().Set("Location", "http://127.0.0.1/admin")
			w.WriteHeader(302)
		case "/redirect-self":
			w.Header().Set("Location", "https://[::ffff:93.184.216.34]:8443/admin")
			w.WriteHeader(302)
		case "/redirect-public":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(307)
		case "/redirect-bare":
			w.WriteHeader(301)
		case "/big", "/big-declared":
			if r.URL.Path == "/big-declared" {
				w.Header().Set("Content-Length", "8388609")
			}
			_, _ = w.Write(make([]byte, MaxResponseBytes+1))
		case "/exact":
			_, _ = w.Write(make([]byte, MaxResponseBytes))
		case "/partial":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("x"))
		case "/stall":
			w.WriteHeader(200)
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		case "/empty":
			w.WriteHeader(204)
		default:
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	var dialed string
	c := client(t, map[string][]string{"hook.example": {"8.8.8.8", "8.8.4.4"}}, func(ctx context.Context, network, address string) (net.Conn, error) {
		dialed = address
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	})
	do := func(path string) (*Response, error) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return c.Do(ctx, Request{Method: "POST", URL: "http://hook.example:8080" + path, Header: http.Header{"X-Signature": {"s"}}, Body: []byte("payload")})
	}
	res, err := do("/ok?a=1")
	if err != nil || string(res.Body) != "ok" || res.Status != 200 {
		t.Fatalf("%+v %v", res, err)
	}
	if dialed != "8.8.8.8:8080" || seen.Host != "hook.example:8080" || body != "payload" || seen.Header.Get("X-Signature") != "s" {
		t.Errorf("dialed %s, host %s, body %q", dialed, seen.Host, body)
	}
	for _, h := range []string{"User-Agent", "Accept-Encoding"} {
		if _, ok := seen.Header[h]; ok {
			t.Errorf("sent %s, which the source does not", h)
		}
	}
	for path, want := range map[string]error{"/redirect-private": ErrPrivate, "/redirect-self": ErrSelf, "/redirect-public": ErrRedirect,
		"/redirect-bare": ErrRedirect, "/big": ErrTooLarge, "/big-declared": ErrTooLarge, "/partial": io.ErrUnexpectedEOF, "/stall": context.DeadlineExceeded} {
		before := hits.Load()
		if res, err := do(path); !errors.Is(err, want) || res != nil {
			t.Errorf("%s: got %v, want %v", path, err, want)
		}
		if hits.Load() != before+1 {
			t.Errorf("%s: %d requests", path, hits.Load()-before)
		}
	}
	if res, err := do("/exact"); err != nil || len(res.Body) != MaxResponseBytes {
		t.Errorf("a response at the limit failed: %v", err)
	}
	if res, err := do("/empty"); err != nil || len(res.Body) != 0 {
		t.Errorf("204: %v", err)
	}
	if _, err := c.Do(t.Context(), Request{URL: "https://hook.example/"}); err == nil || !strings.Contains(err.Error(), "tls") {
		t.Errorf("an https URL must negotiate TLS: %v", err)
	}
}

func TestWithDeadline(t *testing.T) {
	err := WithDeadline(t.Context(), 20*time.Millisecond, func(ctx context.Context) error { <-ctx.Done(); return context.Cause(ctx) })
	if !errors.Is(err, ErrDeadline) {
		t.Errorf("got %v", err)
	}
	stop := errors.New("shutdown")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(stop)
	ran := false
	if err := WithDeadline(ctx, time.Second, func(context.Context) error { ran = true; return nil }); !errors.Is(err, stop) || ran {
		t.Errorf("a cancelled parent ran the work: %v", err)
	}
	// A lookup that ignores its context must not lead to a request after the deadline.
	c := client(t, map[string][]string{"hook.example": {"8.8.8.8"}}, func(context.Context, string, string) (net.Conn, error) {
		t.Error("connected after the deadline")
		return nil, errors.New("no")
	})
	inner := c.lookup
	c.lookup = func(ctx context.Context, h string) ([]netip.Addr, error) { <-ctx.Done(); return inner(ctx, h) }
	err = WithDeadline(t.Context(), 20*time.Millisecond, func(ctx context.Context) error {
		_, err := c.Do(ctx, Request{URL: "http://hook.example/"})
		return err
	})
	if !errors.Is(err, ErrDeadline) {
		t.Errorf("got %v", err)
	}
}
