package compose

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The jobs of a worker do their work through the same services as the routes: a purged order is gone with its stock, and the
// warehouse's counts reach the shop. The warehouse is a stand-in on the loopback interface.
func TestJobsUseTheMountedServices(t *testing.T) {
	testdb.Reset(t)
	o, ctx := testdb.Owner(t), t.Context()
	id := testdb.Store(t, o, "jobbed", `{"published":true}`)
	if _, err := o.Exec(ctx, `WITH p AS (INSERT INTO product (store_id, slug, name, status) VALUES ('`+id+`', 'knife', 'Knife', 'active') RETURNING id),
		v AS (INSERT INTO product_variant (store_id, product_id, sku, name, price) SELECT '`+id+`', id, 'K-1', 'Knife', 100 FROM p RETURNING id),
		s AS (INSERT INTO stock (store_id, variant_id, on_hand) SELECT '`+id+`', id, 2 FROM v)
		INSERT INTO "order" (store_id, code, state, updated_at) VALUES ('`+id+`', 'OLD', 'Cancelled', now() - interval '3 days'), ('`+id+`', 'NEW', 'Cancelled', now())`); err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 100)
	depot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked <- r.Host
		if strings.Contains(string(body), "<partNumber>K-1</partNumber>") {
			_, _ = io.WriteString(w, `<GetProductAvailabilitiesResponse><WarehouseLevels><OnHand>7</OnHand><Available>7</Available></WarehouseLevels></GetProductAvailabilitiesResponse>`)
		}
	}))
	defer depot.Close()
	url, _ := testdb.Env(t)
	env := map[string]string{"NODE_ENV": "test", "DATABASE_URL": url, "RATE_LIMIT_BACKEND": "memory", "JOBS_ENABLED": "1", "JOBS_PURGE_CANCELLED_APPLY": "1", "HARNESS_RECEIVERS": strings.TrimPrefix(depot.URL, "http://"),
		"VERACORE_BASE_URL": "https://warehouse.example.com", "VERACORE_USERNAME": "u", "VERACORE_PASSWORD": "synthetic", "VERACORE_STORE_SLUG": "jobbed", "VERACORE_STOCK_APPLY": "1"}
	cfg, err := config.FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	var list []jobs.Job
	app, err := assemble(ctx, cfg, testdb.Open(t, "4"), slog.New(slog.DiscardHandler), Extensions{}, func(b *build) (err error) { list, err = b.jobs(ctx, &Worker{}); return err })
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close(context.Background())
	for _, name := range []string{"purge-cancelled", "veracore-orders", "veracore-tracking", "cache-purge-drain", "auto-deliver", "emails", "webhooks"} {
		ran := false
		for _, j := range list {
			if j.Name == name {
				ran = true
				if err := j.Run(ctx); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
		}
		if !ran {
			t.Errorf("%s is not a job", name)
		}
	}
	var left string
	var onHand int64
	if err := o.QueryRow(ctx, `SELECT (SELECT string_agg(code, ',') FROM "order" WHERE store_id = $1), (SELECT on_hand FROM stock WHERE store_id = $1)`, id).Scan(&left, &onHand); err != nil {
		t.Fatal(err)
	}
	if left != "NEW" || onHand != 7 {
		t.Errorf("orders %s, %d on hand", left, onHand)
	}
	if len(asked) == 0 || <-asked != "warehouse.example.com" {
		t.Error("the warehouse was not asked")
	}
	r := httptest.NewRequest("GET", "http://shop.invalid/v1/shop/catalog/products/knife/stock", nil)
	r.Header.Set("X-Store-Slug", "jobbed")
	w := httptest.NewRecorder()
	if app.Server.Handler().ServeHTTP(w, r); !strings.Contains(w.Body.String(), `"availableQuantity":7`) {
		t.Errorf("the shop shows %d %s", w.Code, w.Body)
	}
}
