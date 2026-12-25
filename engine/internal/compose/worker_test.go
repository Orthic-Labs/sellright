package compose_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func newWorker(t *testing.T, extra map[string]string) (*compose.Worker, error) {
	t.Helper()
	env := map[string]string{"JOBS_ENABLED": "1"}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := settings(t, env)
	if err != nil {
		t.Fatal(err)
	}
	w, err := compose.NewWorker(t.Context(), cfg, testdb.Open(t, "4"), quiet, compose.Extensions{})
	if err == nil {
		t.Cleanup(func() { w.Stop(context.Background()); w.Close(context.Background()) })
	}
	return w, err
}

// The jobs of scheduler.ts, in its order.
func TestWorkerRunsTheJobs(t *testing.T) {
	testdb.Reset(t)
	always := []string{"gateway-events", "passkey-prune", "gateway-recovery", "gateway-return-verify", "auto-deliver", "release-stale", "purge-cancelled", "trash-abandoned", "reservation-release-sweep", "cart-maintenance", "webhooks", "pending-effects", "emails",
		"listmonk-sync", "sheerid-expiry", "birthday-bonus", "restock-notify", "webhook-reaper", "processed-event-reaper", "cache-purge-drain", "session-reaper", "original-sweep", "outbox-retention", "rate-limit-reaper"}
	w, err := newWorker(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.Scheduler.Names(); !slices.Equal(got, always) {
		t.Errorf("jobs %v", got)
	}
	w, err = newWorker(t, map[string]string{"JOBS_PUSH_ENABLED": "1", "OPENAI_CAPI_PIXEL_ID": "p", "OPENAI_CAPI_KEY": "k", "CATALOG_MANIFEST_JOBS_ENABLED": "1", "CATALOG_DIR": t.TempDir(), "STORE_SLUG": "s", "JOBS_GATEWAY_RECOVERY_APPLY": "0"})
	if err != nil {
		t.Fatal(err)
	}
	got := w.Scheduler.Names()
	for _, name := range []string{"push", "openai-capi", "catalog-manifest-drain"} {
		if !slices.Contains(got, name) {
			t.Errorf("%s is missing in %v", name, got)
		}
	}
	if slices.Contains(got, "gateway-return-verify") || slices.Contains(got, "veracore-orders") {
		t.Errorf("jobs that are switched off run: %v", got)
	}
	if !slices.Contains(got, "gateway-recovery") {
		t.Errorf("a dry recovery reads and does nothing else: %v", got)
	}
	depot := map[string]string{"VERACORE_BASE_URL": "https://warehouse.example.com", "VERACORE_USERNAME": "u", "VERACORE_PASSWORD": "synthetic", "VERACORE_STORE_SLUG": "s", "JOBS_PURGE_CANCELLED_APPLY": "1"}
	if w, err = newWorker(t, depot); err != nil {
		t.Fatal(err)
	}
	if got := w.Scheduler.Names(); !slices.Contains(got, "veracore-orders") || !slices.Contains(got, "veracore-tracking") {
		t.Errorf("the warehouse is not asked: %v", got)
	}
}

func TestWorkerRefusesWhatItCannotDo(t *testing.T) {
	testdb.Reset(t)
	for name, env := range map[string]map[string]string{
		"JOBS_ENABLED": {"JOBS_ENABLED": "0"},
	} {
		if _, err := newWorker(t, env); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestStartupChecks(t *testing.T) {
	testdb.Reset(t)
	for _, c := range []struct {
		env  map[string]string
		want string
	}{{nil, ""}, {map[string]string{"PG_CONNECTION_BUDGET": "1"}, ""}, {map[string]string{"PG_CONNECTION_BUDGET": "1", "PG_CONNECTION_BUDGET_ENFORCE": "1"}, "PG_CONNECTION_BUDGET"},
		{map[string]string{"PG_CONNECTION_BUDGET_ENFORCE": "1"}, "needs PG_CONNECTION_BUDGET"}, {map[string]string{"PG_CONNECTION_BUDGET": "200", "PG_CONNECTION_BUDGET_ENFORCE": "1"}, ""}} {
		app := newApp(t, c.env, compose.Extensions{})
		if err := app.Start(t.Context()); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.env, err)
		}
	}
	o, ctx := testdb.Owner(t), t.Context()
	if _, err := o.Exec(ctx, "DELETE FROM admin_user WHERE email LIKE 'seal%'; INSERT INTO admin_user (email, totp_secret) VALUES ('seal1@example.com', 'JBSWY3DPEHPK3PXP'), ('seal2@example.com', 'enc1:kept')"); err != nil {
		t.Fatal(err)
	}
	if err := newApp(t, map[string]string{"ADMIN_TOTP_SEAL_EXISTING": "1", "SELLRIGHT_MASTER_KEY": strings.Repeat("ab", 32)}, compose.Extensions{}).Start(ctx); err != nil {
		t.Fatal(err)
	}
	var one, two string
	if err := o.QueryRow(ctx, "SELECT (SELECT totp_secret FROM admin_user WHERE email = 'seal1@example.com'), (SELECT totp_secret FROM admin_user WHERE email = 'seal2@example.com')").Scan(&one, &two); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(one, "enc1:") || two != "enc1:kept" {
		t.Errorf("sealed %q, %q", one, two)
	}
}

func TestOperatorRoutes(t *testing.T) {
	h := newApp(t, nil, compose.Extensions{}).Server.Handler()
	if code, body, head := answer(h, "GET", "/v1/openapi.json", nil); code != 200 || head.Get("Content-Type") != "application/json" || !json.Valid([]byte(body)) || !strings.HasPrefix(body, `{"openapi":"3.0.0"`) {
		t.Errorf("openapi: %d %s %.60s", code, head.Get("Content-Type"), body)
	}
	const aasa = "/.well-known/apple-app-site-association"
	if code, _, _ := answer(h, "GET", aasa, nil); code != 404 {
		t.Errorf("no apps: %d", code)
	}
	if code, body, _ := answer(h, "GET", "/v1/readyz", nil); code != 200 || body != `{"status":"ok","db":"ok"}` {
		t.Errorf("readiness for everybody: %d %s", code, body)
	}
	app := newApp(t, map[string]string{"AASA_APP_IDS": " T.a, ,T.b", "METRICS_ACCESS": "loopback"}, compose.Extensions{})
	h = app.Server.Handler()
	if code, body, _ := answer(h, "GET", aasa, nil); code != 200 || body != `{"webcredentials":{"apps":["T.a","T.b"]}}` {
		t.Errorf("apps: %d %s", code, body)
	}
	if code, body, _ := local(h, "/v1/readyz"); code != 200 || !strings.HasPrefix(body, `{"status":"ok","db":"ok","pools":{"requests":{"max":`) || !strings.HasSuffix(body, `"jobs":{"active":0,"overdue":0}}`) {
		t.Errorf("readiness for operators: %d %s", code, body)
	}
	code, body, _ := local(h, "/v1/internal/metrics")
	for _, want := range []string{`sellright_http_request_duration_seconds_count{method="GET",route="/v1/readyz",status_class="2xx"} 1`, `sellright_db_pool_connections{pool="requests",state="max"} `, "sellright_jobs_active_passes 0", `sellright_edge_purge_queue_rows{status="pending"} `, "sellright_process_resident_memory_bytes "} {
		if code != 200 || !strings.Contains(body, want) {
			t.Errorf("metrics lack %s: %d\n%s", want, code, body)
		}
	}
	if code, _, _ := answer(h, "GET", "/v1/internal/metrics", nil); code != 404 {
		t.Errorf("metrics for everybody: %d", code)
	}
}

// Mail queued by a request must not wait for the next minute: the process says so to the one with the worker.
func TestRequestWakesTheMail(t *testing.T) {
	o, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	testdb.Store(t, o, "wakes", "{}")
	if _, err := o.Exec(ctx, "LISTEN email_wake"); err != nil {
		t.Fatal(err)
	}
	h := newApp(t, nil, compose.Extensions{}).Server.Handler()
	answer(h, "GET", "/v1/shop/config", map[string]string{"X-Store-Slug": "wakes"})
	silence, end := context.WithTimeout(ctx, 600*time.Millisecond)
	defer end()
	if n, err := o.WaitForNotification(silence); err == nil {
		t.Errorf("a read said %q", n.Channel)
	}
	o = testdb.Owner(t)
	if _, err := o.Exec(ctx, "LISTEN email_wake"); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := post(h, "/v1/shop/auth/register", `{"email":"new@example.com","password":"a long Passw0rd phrase"}`, map[string]string{"X-Store-Slug": "wakes"}); code != 200 {
		t.Fatalf("register: %d %s", code, body)
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := o.WaitForNotification(wait); err != nil {
		t.Errorf("nobody was told: %v", err)
	}
}

// A store's settings changed elsewhere are read again at once.
func TestForgetsStoresOnNotice(t *testing.T) {
	o, ctx := testdb.Owner(t), t.Context()
	testdb.Reset(t)
	testdb.Store(t, o, "noted", `{"published":true}`)
	app := newApp(t, nil, compose.Extensions{})
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	h, shop := app.Server.Handler(), map[string]string{"X-Store-Slug": "noted"}
	if code, _, _ := answer(h, "GET", "/v1/shop/catalog/products", shop); code != 200 {
		t.Fatalf("open shop: %d", code)
	}
	if _, err := o.Exec(ctx, `UPDATE store SET config = '{"published":false}' WHERE slug = 'noted'`); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := o.Exec(ctx, `SELECT pg_notify('store_cache_invalidate', '{"slug":"noted"}')`); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := answer(h, "GET", "/v1/shop/catalog/products", shop); code == 404 {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the old settings are still used")
		}
	}
}

// The configuration report of a worker names its jobs.
func TestWorkerReportsItsJobs(t *testing.T) {
	testdb.Reset(t)
	owner := testdb.Owner(t)
	store := testdb.Store(t, owner, "report", "{}")
	const token = "synthetic-report-session-token"
	digest := sha256.Sum256([]byte(token))
	// There is one installation admin; another suite may have left its own.
	if _, err := owner.Exec(t.Context(), "update admin_user set is_installation_admin = false where is_installation_admin"); err != nil {
		t.Fatal(err)
	}
	var admin string
	if err := owner.QueryRow(t.Context(), "insert into admin_user (email, password_hash, is_installation_admin) values ('report@worker.test', 'x', true) returning id::text").Scan(&admin); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), "delete from admin_user where id = $1", admin) })
	for _, q := range [][]any{
		{"insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, 'owner')", admin, store},
		{"insert into session (token_hash, admin_user_id, expires_at) values ($1, $2, now() + interval '1 hour')", hex.EncodeToString(digest[:]), admin},
	} {
		if _, err := owner.Exec(t.Context(), q[0].(string), q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	w, err := newWorker(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "http://shop.invalid/v1/admin/system/effective-config", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	answered := httptest.NewRecorder()
	w.Server.Handler().ServeHTTP(answered, r)
	var report struct {
		Deployment struct {
			Jobs struct{ Names []string }
		}
	}
	if err := json.Unmarshal(answered.Body.Bytes(), &report); err != nil || answered.Code != 200 {
		t.Fatalf("%d %v %s", answered.Code, err, answered.Body)
	}
	if got := report.Deployment.Jobs.Names; !slices.Equal(got, w.Scheduler.Names()) {
		t.Errorf("the report names %v", got)
	}
}
