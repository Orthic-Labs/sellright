package demo

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func TestRefusesAnythingButTheIsolatedDemo(t *testing.T) {
	good := func() environment {
		return environment{"DATABASE_URL": "postgresql://app@localhost:1/sellright_demo?host=%2Ftmp", "SELLRIGHT_DEMO": "1", "SMTP_ENABLED": "false", "JOBS_ENABLED": "0", "GATEWAY_ACCOUNTS_JSON": "[]", "STRIPE_SECRET_KEY": ""}
	}
	if err := refuse(good()); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{
		{"DATABASE_URL", "postgresql://app@localhost:1/dd_sellright"}, {"DATABASE_URL", "postgresql://app@localhost:1/sellright_demo?dbname=dd_sellright"},
		{"DATABASE_URL", "postgresql://app@localhost:1/sellright_demo_test"}, {"DATABASE_URL", ""}, {"SELLRIGHT_DEMO", "true"}, {"SMTP_ENABLED", "true"}, {"SMTP_ENABLED", ""}, {"JOBS_ENABLED", "1"},
		{"STRIPE_SECRET_KEY", "secretvalue"}, {"STRIPE_SECRET_KEY_LIVE", "secretvalue"}, {"STRIPE_SECRET_KEY_TEST", "secretvalue"}, {"STRIPE_PUBLISHABLE_KEY", "secretvalue"}, {"STRIPE_WEBHOOK_SECRET", "secretvalue"},
		{"STRIPE_SECRET_KEY_FILE", "/x"}, {"SMTP_HOST", "secretvalue"}, {"GMAIL_USER", "secretvalue"}, {"EMAIL_PASS", "secretvalue"}, {"APNS_KEY_P8", "secretvalue"}, {"SOURCE_DATABASE_URL", "secretvalue"},
		{"GATEWAY_ACCOUNTS_JSON_FILE", "/x"}, {"GATEWAY_ACCOUNTS_JSON", `[{"id":"secretvalue"}]`},
	} {
		e := good()
		e[c[0]] = c[1]
		err := refuse(e)
		if err == nil {
			t.Errorf("%s=%s was accepted", c[0], c[1])
		} else if strings.Contains(err.Error(), "secretvalue") {
			t.Errorf("%s: the message shows the value", c[0])
		}
	}
}

func TestRuntimeFileReplacesInheritedCredentials(t *testing.T) {
	read := func(string) ([]byte, error) {
		return []byte(`{"DATABASE_URL":"runtime","DATABASE_URL_OWNER":"owner","SMTP_ENABLED":"false"}`), nil
	}
	e, err := loadEnvironment([]string{"DEMO_RUNTIME_CONFIG=/r", "DATABASE_URL=inherited", "STRIPE_SECRET_KEY=x", "SMTP_HOST=y", "PATH=/bin"}, read)
	if err != nil {
		t.Fatal(err)
	}
	if e["DATABASE_URL"] != "runtime" || e["DATABASE_URL_OWNER"] != "" || e["STRIPE_SECRET_KEY"] != "" || e["SMTP_HOST"] != "" || e["PATH"] != "/bin" {
		t.Errorf("environment: %v", e)
	}
}

func TestOutboundHTTPIsRefused(t *testing.T) {
	before := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = before })
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	disableOutbound()
	for _, client := range []*http.Client{http.DefaultClient, {Timeout: time.Second}, {Transport: http.DefaultTransport.(*http.Transport).Clone()}} {
		if res, err := client.Get(server.URL); err == nil {
			res.Body.Close()
			t.Error("a request left the process")
		}
	}
}

func TestTargetAndValues(t *testing.T) {
	for _, c := range []struct{ host, uri, hostname, path, search string }{
		{"demo.sellright.cc", "/a/../v1/x?y=1", "demo.sellright.cc", "/v1/x", "?y=1"},
		{"127.0.0.1:4310", "/assets/%2e%2e/secret", "127.0.0.1", "/secret", ""},
		{"DEMO.sellright.cc:80", "/v1/./a/..", "demo.sellright.cc", "/v1/", ""},
		{"demo.sellright.cc", "//evil.example/v1/me", "evil.example", "/v1/me", ""},
		{"demo.sellright.cc", "http://evil.example/", "evil.example", "/", ""},
	} {
		got, ok := parseTarget(c.host, c.uri)
		if !ok || got.hostname != c.hostname || got.path != c.path || got.search != c.search {
			t.Errorf("%s %s: %+v %t", c.host, c.uri, got, ok)
		}
	}
	v, err := parseJSON([]byte(`{"b":"<é>","2":1,"a":[1.50,1e21,-0,null],"1":true,"b":"<z>"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(stringify(v)); got != `{"1":true,"2":1,"b":"<z>","a":[1.5,1e+21,0,null]}` {
		t.Error(got)
	}
	if _, err := deletionOrder([]string{"a", "b"}, [][2]string{{"a", "b"}, {"b", "a"}}); err == nil {
		t.Error("a cycle was ordered")
	}
	order, err := deletionOrder([]string{"parent", "child"}, [][2]string{{"child", "parent"}, {"child", "child"}})
	if err != nil || strings.Join(order, ",") != "child,parent" {
		t.Error(order, err)
	}
}

// ── with a database ──

type client struct {
	t       *testing.T
	d       *Demo
	host    string
	cookies map[string]string
}

func (c *client) send(method, path, body string, headers ...string) (*httptest.ResponseRecorder, any) {
	c.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host, r.RemoteAddr = c.host, "127.0.0.1:50000"
	r.Header.Set("User-Agent", "Mozilla/5.0")
	if method != "GET" && method != "HEAD" {
		r.Header.Set("Origin", "https://"+c.host)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Csrf-Token", c.cookies["sr_csrf"])
	}
	var jar []string
	for k, v := range c.cookies {
		jar = append(jar, k+"="+v)
	}
	if jar != nil {
		r.Header.Set("Cookie", strings.Join(jar, "; "))
	}
	for i := 0; i+1 < len(headers); i += 2 {
		if headers[i+1] == "" {
			r.Header.Del(headers[i])
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	c.d.ServeHTTP(w, r)
	for _, set := range w.Result().Cookies() {
		if set.Value == "" {
			delete(c.cookies, set.Name)
		} else {
			c.cookies[set.Name] = set.Value
		}
	}
	v, _ := parseJSON(w.Body.Bytes())
	return w, v
}

func (c *client) want(status int, method, path, body string, headers ...string) any {
	c.t.Helper()
	w, v := c.send(method, path, body, headers...)
	if w.Code != status {
		c.t.Fatalf("%s %s: %d, want %d: %s", method, path, w.Code, status, w.Body.String())
	}
	return v
}

func addStore(t *testing.T, id, slug, config string) {
	t.Helper()
	if _, err := testdb.Owner(t).Exec(t.Context(), `INSERT INTO store(id,slug,name,currency,config) VALUES($1,$2,'SellRight Demo','USD',$3::jsonb)`, id, slug, config); err != nil {
		t.Fatal(err)
	}
}

func newDemo(t *testing.T) *Demo {
	t.Helper()
	d := emptyDemo(t)
	addStore(t, baselineStore, "demo", `{"demo":true,"payments":{"stripe":false}}`)
	return d
}

// A new demo database needs no seed step: the first start gives it its one permanent store.
func TestAnEmptyDatabaseGetsItsBaseline(t *testing.T) {
	d := emptyDemo(t)
	if _, err := d.assertDatabase(t.Context()); err == nil {
		t.Fatal("an empty database was accepted")
	}
	for range 2 {
		if err := d.ensureBaseline(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.assertDatabase(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, "SELECT count(*) FROM store"); n != 1 {
		t.Fatalf("%d stores", n)
	}
}

// A database that already holds something else is neither changed nor served.
func TestAMerchantsDatabaseIsLeftAlone(t *testing.T) {
	d := emptyDemo(t)
	addStore(t, "00000000-0000-4000-8000-0000000000aa", "merchant", "{}")
	if err := d.ensureBaseline(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, "SELECT count(*) FROM store"); n != 1 {
		t.Fatalf("%d stores", n)
	}
	if _, err := d.assertDatabase(t.Context()); err == nil {
		t.Fatal("a merchant's database was accepted")
	}
}

func emptyDemo(t *testing.T) *Demo {
	t.Helper()
	app, _ := testdb.Env(t)
	testdb.Reset(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db := testdb.Open(t, "6")
	cfg := testdb.Config(t, app, "6")
	engine, err := compose.New(context.Background(), cfg, db, log, compose.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { engine.Close(context.Background()) })
	root := t.TempDir()
	for name, content := range map[string]string{
		"admin/index.html": "<html><head></head><body>admin</body></html>", "demo/demo-admin.js": "//toolbar", "demo/secret.txt": "no", "assets/demo-seed/desk-tray.webp": "picture", "outside.txt": "no",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	storefront := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(stringify(newObject("url", r.URL.RequestURI(), "host", r.Host, "cookie", r.Header.Get("Cookie"), "body", string(body))))
	}))
	t.Cleanup(storefront.Close)
	return &Demo{db: db, api: engine.Server.Handler(), settlement: engine.Settlement(), changed: engine.StoreChanged, log: log, bindHost: "127.0.0.1", now: time.Now,
		assetDir: filepath.Join(root, "assets"), adminRoot: filepath.Join(root, "admin"), demoDir: filepath.Join(root, "demo"),
		storefront: strings.TrimPrefix(storefront.URL, "http://"), proxy: &http.Transport{}, functions: map[string]bool{"abc": true}}
}

func count(t *testing.T, d *Demo, query string, args ...any) (n int) {
	t.Helper()
	if err := testdb.Owner(t).QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestVisitorJourney(t *testing.T) {
	d := newDemo(t)
	a := &client{t: t, d: d, host: "demo.sellright.cc", cookies: map[string]string{}}

	// A probe never makes a sandbox; a browser's page load does, and the storefront sees it at once.
	a.send("HEAD", "/shop", "")
	a.send("GET", "/shop", "", "User-Agent", "curl/8")
	if n := count(t, d, "SELECT count(*) FROM store"); n != 1 {
		t.Fatalf("a probe made a store: %d", n)
	}
	w, page := a.send("GET", "/shop?q=1", "", "Cookie", "sr_demo=forged; sr_cart=00000000-0000-4000-8000-000000000000; countryCode=US; other=1")
	cookie, _ := get(page, "cookie").(string)
	if w.Code != 200 || len(w.Result().Cookies()) != 4 || get(page, "url") != "/shop?q=1" || get(page, "host") != d.storefront {
		t.Fatalf("document: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(cookie, "sr_demo="+a.cookies["sr_demo"]) || !strings.Contains(cookie, "countryCode=US") || !strings.Contains(cookie, "sr_cart=0000") || strings.Contains(cookie, "other") || strings.Contains(cookie, "forged") {
		t.Fatal("storefront cookie: " + cookie)
	}
	slug := get(a.want(200, "GET", "/demo/session", ""), "slug").(string)
	if got := get(a.want(200, "GET", "/v1/readyz", ""), "activeVisitors"); got != 1.0 {
		t.Fatal("activeVisitors", got)
	}
	var storeID string
	if err := testdb.Owner(t).QueryRow(t.Context(), "SELECT id::text FROM store WHERE slug=$1", slug).Scan(&storeID); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, `SELECT count(*) FROM "order" WHERE store_id=$1 AND state='Paid' AND metadata->>'syntheticDemo'='true'`, storeID); n != 3 {
		t.Fatal("paid sample orders:", n)
	}

	// Cart, estimate, checkout: paid by the demo, with the synthetic identity whatever was sent.
	products := a.want(200, "GET", "/v1/shop/catalog/products", "", "X-Store-Slug", "demo")
	if !strings.Contains(string(stringify(products)), "studio-notebook") {
		t.Fatal("another store's catalogue was served")
	}
	cart := a.want(200, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-TOTE","quantity":2}]}`)
	token := get(cart, "token").(string)
	revision := string(stringify(get(cart, "revision")))
	a.want(200, "POST", "/v1/shop/cart/estimate", `{"cartToken":"`+token+`","shippingMethodCode":"express","couponCode":"WELCOME10"}`)
	checkout := `{"cartToken":"` + token + `","expectedRevision":` + revision + `,"shippingMethodCode":"standard","email":"real.person@example.com"}`
	a.want(400, "POST", "/v1/shop/checkout", checkout)
	placed := a.want(200, "POST", "/v1/shop/checkout", checkout, "Idempotency-Key", "k1")
	if get(placed, "state") != "Paid" || get(placed, "simulated") != true {
		t.Fatal(string(stringify(placed)))
	}
	if n := count(t, d, `SELECT count(*) FROM "order" WHERE store_id=$1 AND code=$2 AND shipping_address->>'line1'='1 Demo Avenue' AND state='Paid'`, storeID, get(placed, "code")); n != 1 {
		t.Fatal("the order kept the visitor's identity or is unpaid")
	}
	if n := count(t, d, `SELECT count(*) FROM payment WHERE store_id=$1 AND method='manual' AND provider_ref LIKE 'demo:%'`, storeID); n != 4 {
		t.Fatal("synthetic payments:", n)
	}

	// Refusals.
	a.want(403, "POST", "/v1/shop/cart", `{"items":[]}`, "Origin", "https://evil.example")
	a.want(403, "POST", "/v1/shop/cart", `{"items":[]}`, "Origin", "")
	a.want(403, "POST", "/v1/shop/cart", `{"items":[]}`, "X-Csrf-Token", "wrong")
	// A cookie and header that agree are not enough: the token must be the one issued with the sandbox.
	issued := a.cookies["sr_csrf"]
	a.cookies["sr_csrf"] = "forged"
	a.want(403, "POST", "/v1/shop/cart", `{"items":[]}`)
	a.cookies["sr_csrf"] = issued
	a.want(403, "GET", "/v1/admin/system/checklist", "")
	a.want(403, "POST", "/v1/shop/auth/register", "{}")
	a.want(413, "POST", "/v1/shop/cart", `{"a":"`+strings.Repeat("x", 12000)+`"}`)
	a.want(401, "GET", "/v1/admin/me", "", "Authorization", "Basic x")
	a.host = "evil.example"
	a.want(403, "GET", "/shop", "")
	a.host = "demo.sellright.cc"
	for path, status := range map[string]int{"/assets/demo-seed/desk-tray.webp": 200, "/assets/demo-seed/none.webp": 404, "/assets//etc/hostname": 400, "/assets/": 400, "/admin": 200, "/admin/orders": 200,
		"/admin/none.js": 404, "/demo-admin.js": 200, "/robots.txt": 200, "/enter": 303} {
		a.want(status, "GET", path, "")
	}
	a.want(405, "POST", "/shop", "")
	if w, _ := a.send("GET", "/admin/login", ""); !strings.Contains(w.Body.String(), `<script src="/demo-admin.js" defer></script></head>`) {
		t.Fatal(w.Body)
	}
	// The postcode function, by its exact hash, with a session.
	a.want(200, "POST", "/checkout?qfunc=abc", "{}", "Content-Type", "application/qwik-json", "X-Qrl", "abc", "X-Csrf-Token", "")
	a.want(403, "POST", "/checkout?qfunc=abd", "{}", "Content-Type", "application/qwik-json", "X-Qrl", "abd", "X-Csrf-Token", "")

	// A second visitor sees nothing of the first.
	b := &client{t: t, d: d, host: "127.0.0.1", cookies: map[string]string{}}
	login := b.want(200, "POST", "/v1/admin/login", `{"email":" ADMIN ","password":"admin","returnToken":true}`, "Origin", "")
	bearer := "Bearer " + get(login, "token").(string)
	if len(b.cookies) != 0 {
		t.Fatal("a native login set cookies")
	}
	b.want(403, "POST", "/v1/admin/login", `{"email":"admin","password":"admin"}`, "Origin", "")
	b.want(401, "POST", "/v1/admin/login", `{"email":"admin","password":"Admin"}`)
	b.want(200, "GET", "/v1/admin/me", "", "Authorization", bearer)
	b.want(404, "GET", "/v1/shop/cart/"+token, "", "Authorization", bearer)
	b.want(200, "POST", "/v1/admin/logout", "", "Authorization", bearer, "Origin", "")
	b.want(401, "GET", "/v1/admin/me", "", "Authorization", bearer)

	// Reset removes this visitor's rows and nothing else.
	before := count(t, d, "SELECT count(*) FROM store")
	a.want(200, "POST", "/demo/reset", "{}")
	if len(a.cookies) != 1 || a.cookies[siteCookie] != shopSite || count(t, d, "SELECT count(*) FROM store") != before-1 || count(t, d, `SELECT count(*) FROM "order" WHERE store_id=$1`, storeID) != 0 ||
		count(t, d, "SELECT count(*) FROM admin_user WHERE email=$1", slug+"@demo.invalid") != 0 {
		t.Fatal("reset left rows behind")
	}
	if err := d.remove(t.Context(), baselineStore); err == nil {
		t.Fatal("the baseline can be removed")
	}
}

func TestVisitorCapExpiryAndSafety(t *testing.T) {
	d := newDemo(t)
	a := &client{t: t, d: d, host: "demo.sellright.cc", cookies: map[string]string{}}
	a.want(200, "POST", "/demo/session", "{}")
	owner := testdb.Owner(t)
	fill := `INSERT INTO store(slug,name,currency,config) SELECT 'demo-v-'||replace(gen_random_uuid()::text,'-',''),'x','USD',
    jsonb_build_object('demo',true,'demoSession',1,'expiresAt','2090-01-01T00:00:00.000Z') FROM generate_series(1,59)`
	if _, err := owner.Exec(t.Context(), fill); err != nil {
		t.Fatal(err)
	}
	other := &client{t: t, d: d, host: "demo.sellright.cc", cookies: map[string]string{}}
	other.want(400, "POST", "/demo/session", "{}")
	if v := other.want(503, "GET", "/shop", ""); get(v, "error") != errCapacity.Error() {
		t.Fatal(string(stringify(v)))
	}
	if n := count(t, d, "SELECT count(*) FROM store"); n != 61 {
		t.Fatal("stores:", n)
	}
	// The activity limit.
	if _, err := owner.Exec(t.Context(), `INSERT INTO audit_log(store_id,actor,entity,action) SELECT id,'x','x','x' FROM store, generate_series(1,250) WHERE config->>'adminId' IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	a.want(400, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-TOTE","quantity":1}]}`)
	a.want(200, "GET", "/v1/shop/catalog/products", "")

	// Expiry: the token stops working, then cleanup removes the rows.
	d.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	a.want(401, "GET", "/demo/session", "")
	if _, err := owner.Exec(t.Context(), "DELETE FROM store WHERE name='x'"); err != nil {
		t.Fatal(err)
	}
	if err := d.clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(t, d, "SELECT count(*) FROM store"); n != 1 {
		t.Fatal("expired visitor kept:", n)
	}
	// A store that could take money, or is not a demo's, stops readiness and cleanup.
	for _, config := range []string{`{"demo":true,"payments":{"cod":true}}`, `{"demo":false}`} {
		if _, err := owner.Exec(t.Context(), "UPDATE store SET config=$1::jsonb", config); err != nil {
			t.Fatal(err)
		}
		a.want(400, "GET", "/v1/readyz", "")
		if err := d.clean(t.Context()); err == nil {
			t.Fatal("cleanup ran on " + config)
		}
	}
}

func TestProvisioningLeavesNothingWhenItFails(t *testing.T) {
	d := newDemo(t)
	d.api = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	if _, err := d.provision(t.Context(), shopSite); err != errSample {
		t.Fatal(err)
	}
	if n := count(t, d, "SELECT count(*) FROM store"); n != 1 {
		t.Fatal("a half-made sandbox stayed:", n)
	}
}

func TestRequestCapAndCleanupFailure(t *testing.T) {
	d := newDemo(t)
	minute := time.Now()
	d.now = func() time.Time { return minute } // the cap counts by the clock's minute
	c := &client{t: t, d: d, host: "demo.sellright.cc", cookies: map[string]string{}}
	for range perMinute {
		c.want(200, "GET", "/robots.txt", "", "X-Real-Ip", "203.0.113.5")
	}
	c.want(429, "GET", "/robots.txt", "", "X-Real-Ip", "203.0.113.5")
	c.want(200, "GET", "/robots.txt", "", "X-Real-Ip", "203.0.113.6")
	// A peer that is no local proxy cannot name its own address.
	h := func(string) (string, bool) { return "203.0.113.9", true }
	if got := visitorKey("198.51.100.1:2", h); got != "198.51.100.1" {
		t.Error(got)
	}
	d.cleanupFailed.Store(true)
	if v := c.want(503, "GET", "/v1/readyz", ""); get(v, "status") != "error" {
		t.Error(string(stringify(v)))
	}
}

// Visitors arriving together each get a sandbox of their own; run with the race detector.
func TestConcurrentVisitors(t *testing.T) {
	d := newDemo(t)
	var wg sync.WaitGroup
	tokens := make([]string, 4)
	for i := range tokens {
		wg.Go(func() {
			c := &client{t: t, d: d, host: "demo.sellright.cc", cookies: map[string]string{}}
			w, _ := c.send("GET", "/shop", "")
			if w.Code != 200 {
				t.Error(w.Code, w.Body.String())
			}
			tokens[i] = c.cookies["sr_demo"]
		})
	}
	wg.Wait()
	slices.Sort(tokens)
	if len(slices.Compact(tokens)) != 4 || tokens[0] == "" || count(t, d, "SELECT count(*) FROM store") != 5 {
		t.Error("visitors share or lack a sandbox:", len(tokens))
	}
}

// A visitor may ask for a site without a shop, and arrange its galleries.
func TestPortfolioVisitor(t *testing.T) {
	d := newDemo(t)
	a := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	if w, _ := a.send("GET", "/?site=portfolio", ""); w.Code != 200 || len(w.Result().Cookies()) != 4 || !strings.Contains(w.Header().Values("Set-Cookie")[0], "; Secure") {
		t.Fatalf("document: %d %v", w.Code, w.Header())
	}
	slugs := func() (out []string) {
		t.Helper()
		for _, g := range get(a.want(200, "GET", "/v1/shop/galleries", ""), "items").([]any) {
			out = append(out, get(g, "slug").(string))
		}
		return out
	}
	if got := slugs(); !slices.Equal(got, []string{"first-light", "dunes", "open-water", "nightfall", "field-notes"}) {
		t.Fatal(got)
	}
	a.want(403, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-TOTE","quantity":1}]}`) // it sells nothing
	// What the pages ask first: without it they show a shop under the storefront's built-in name.
	if site := a.want(200, "GET", "/v1/shop/identity", ""); get(site, "selling") != false || get(site, "galleries") != true || get(site, "storeName") != "Northlight Studio" {
		t.Fatal(string(stringify(site)))
	}
	shop := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	shop.send("GET", "/shop", "")
	if site := shop.want(200, "GET", "/v1/shop/identity", ""); get(site, "selling") != (absent{}) || get(site, "storeName") != sampleName(shopSite) {
		t.Fatal(string(stringify(site)))
	}
	stores := get(a.want(200, "POST", "/v1/admin/login", `{"email":"admin","password":"admin"}`), "stores").([]any)
	if get(stores[0], "selling") != false || get(stores[0], "name") != "Northlight Studio" {
		t.Fatal(string(stringify(stores[0])))
	}
	if me := string(stringify(a.want(200, "GET", "/v1/admin/me", ""))); !strings.Contains(me, `"selling":false`) {
		t.Fatal(me)
	}

	ids := map[string]string{}
	var top []string
	for _, c := range get(a.want(200, "GET", "/v1/admin/collections", ""), "items").([]any) {
		ids[get(c, "slug").(string)] = get(c, "id").(string)
	}
	for _, s := range []string{"nightfall", "first-light", "dunes", "open-water", "field-notes"} {
		top = append(top, `"`+ids[s]+`"`)
	}
	a.want(200, "PUT", "/v1/admin/collections/reorder", `{"collectionIds":[`+strings.Join(top, ",")+`]}`)
	a.want(200, "PATCH", "/v1/admin/collections/"+ids["dunes"], `{"name":"Sand","published":false}`)
	if got := slugs(); !slices.Equal(got, []string{"nightfall", "first-light", "open-water", "field-notes"}) {
		t.Fatal(got)
	}
	a.want(400, "PATCH", "/v1/admin/collections/"+ids["dunes"], `{"rules":{}}`)
	a.want(400, "PUT", "/v1/admin/collections/reorder", `{"collectionIds":["x"]}`)
	a.want(403, "DELETE", "/v1/admin/collections/"+ids["dunes"], "")
	a.want(403, "PATCH", "/v1/admin/settings/selling", `{"selling":true}`)

	// Another visitor still starts with a shop.
	b := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	b.send("GET", "/shop", "")
	if !strings.Contains(string(stringify(b.want(200, "GET", "/v1/shop/catalog/products", ""))), "studio-notebook") {
		t.Fatal("the shop demo has no products")
	}
	a.want(200, "POST", "/demo/reset", "{}")
	if n := count(t, d, "SELECT count(*) FROM asset WHERE path LIKE 'demo-seed/portfolio-%'"); n != 0 {
		t.Fatal("reset left pictures:", n)
	}
}

// One visitor turns the demo from a shop into a portfolio, lets it sell prints, and comes back to the shop as they left it.
func TestVisitorSwitchesTheKindOfSite(t *testing.T) {
	d := newDemo(t)
	a := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	a.send("GET", "/shop", "")
	turn := func(path, to, site string) {
		t.Helper()
		if w, _ := a.send("GET", path, ""); w.Code != 303 || w.Header().Get("Location") != to {
			t.Fatalf("%s: %d %q %s", path, w.Code, w.Header().Get("Location"), w.Body)
		}
		if s := a.want(200, "GET", "/demo/session", ""); get(s, "site") != site {
			t.Fatal(string(stringify(s)))
		}
	}
	name := func() any { return get(a.want(200, "GET", "/v1/shop/identity", ""), "storeName") }
	me := func() string { return string(stringify(a.want(200, "GET", "/v1/admin/me", ""))) }
	product := get(a.want(200, "GET", "/v1/admin/products", ""), "items").([]any)[0]
	a.want(200, "PATCH", "/v1/admin/products/"+get(product, "id").(string), `{"name":"My own cup"}`)
	shopToken := a.cookies["sr_demo"]

	// The admin follows, and nothing is for sale yet.
	turn("/admin/collections?site=portfolio&tab=a", "/admin/collections?tab=a", portfolioSite)
	if name() != "Northlight Studio" || !strings.Contains(me(), `"selling":false,"portfolio":true`) {
		t.Fatal(name(), me())
	}
	a.want(403, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-PRINT-DUNES","quantity":1}]}`)

	// The same site with prints: galleries and a shop.
	turn("/?site=prints", "/", printsSite)
	site := a.want(200, "GET", "/v1/shop/identity", "")
	if get(site, "portfolio") != true || get(site, "selling") != (absent{}) || get(site, "galleries") != true {
		t.Fatal(string(stringify(site)))
	}
	a.want(200, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-PRINT-DUNES","quantity":1}]}`)
	turn("/?site=portfolio", "/", portfolioSite)
	a.want(403, "POST", "/v1/shop/cart", `{"items":[{"sku":"DEMO-PRINT-DUNES","quantity":1}]}`)

	// Back in the shop everything is as it was, and it took no third store.
	turn("/shop?site=shop", "/shop", shopSite)
	if products := string(stringify(a.want(200, "GET", "/v1/admin/products", ""))); a.cookies["sr_demo"] != shopToken || !strings.Contains(products, "My own cup") {
		t.Fatal("another shop: ", products)
	}
	turn("/?site=portfolio", "/", portfolioSite)
	if n := count(t, d, "SELECT count(*) FROM store"); n != 3 {
		t.Fatal("stores:", n)
	}
	// A reset takes the site in view and makes the same kind again.
	a.want(200, "POST", "/demo/reset", "{}")
	a.send("GET", "/", "")
	if name() != "Northlight Studio" {
		t.Fatal(name())
	}
	turn("/shop?site=shop", "/shop", shopSite)
	if a.cookies["sr_demo"] != shopToken {
		t.Fatal("the reset took the other store too")
	}
}

// What a link may ask for, and what a stranger's cookie cannot do.
func TestSiteLinks(t *testing.T) {
	d := newDemo(t)
	a := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	if w, _ := a.send("GET", "/admin?site=prints", ""); w.Code != 200 || a.cookies["sr_admin"] == "" { // a first visit is not sent on
		t.Fatal(w.Code, w.Header())
	}
	if s := a.want(200, "GET", "/demo/session", ""); get(s, "site") != printsSite {
		t.Fatal(string(stringify(s)))
	}
	before := count(t, d, "SELECT count(*) FROM store")
	a.send("GET", "/?site=other", "")
	bot := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	bot.send("GET", "/?site=portfolio", "", "User-Agent", "Googlebot/2.1")
	if n := count(t, d, "SELECT count(*) FROM store"); n != before {
		t.Fatal("stores:", n)
	}
	// A parked store needs its CSRF token as well.
	b := &client{t: t, d: d, host: demoHost, cookies: map[string]string{}}
	b.send("GET", "/shop", "")
	b.cookies[parkedCookie] = a.cookies["sr_demo"] + "." + strings.Repeat("0", 48)
	b.send("GET", "/?site=portfolio", "")
	if b.cookies["sr_demo"] == a.cookies["sr_demo"] {
		t.Fatal("a token without its CSRF token was adopted")
	}
}
