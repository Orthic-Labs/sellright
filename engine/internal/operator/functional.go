package operator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	listPage  = 100
	maxOffset = 10_000 // the list route's own bound
)

// outcome tells what was proven from what was not looked at: a check with nothing to check is a skip, never a pass.
type outcome string

const (
	passed  outcome = "PASS"
	skipped outcome = "SKIP"
	failed  outcome = "FAIL"
)

type check struct {
	name   string
	result outcome
	detail string
}

// functionalCheck runs after an update's migrate and start. Any failure makes the update roll back, so nothing here may
// take a payment or send mail: the cart is deleted and checkout is never called.
func functionalCheck(r *run) int {
	const prefix = "[functional-check] crashed"
	c, db, err := r.database()
	if err != nil {
		return r.failed(prefix, err)
	}
	results := []check{{name: "database", result: passed}}
	if err := db.Ping(r.ctx); err != nil {
		results[0] = check{"database", failed, err.Error()}
	}
	more, err := r.catalogAndCart(c, db)
	if err != nil {
		return r.failed(prefix, err)
	}
	results = append(results, more...)
	queue, err := r.queue(c, db)
	if err != nil {
		return r.failed(prefix, err)
	}
	results = append(results, queue)
	if v, _ := c.Lookup("FUNCTIONAL_CHECK_FORCE_FAIL"); v == "true" {
		results = append(results, check{"forced-failure", failed, "FUNCTIONAL_CHECK_FORCE_FAIL=true"})
	}
	return r.report("[functional-check]", results)
}

// report prints one line per check, and returns the exit code: 1 when any failed.
func (r *run) report(prefix string, results []check) int {
	count := map[outcome]int{}
	for _, x := range results {
		detail := ""
		if x.detail != "" {
			detail = " — " + x.detail
		}
		count[x.result]++
		r.out("%s %s %s%s", prefix, x.result, x.name, detail)
	}
	switch {
	case count[failed] > 0:
		r.errf("%s %d check(s) failed", prefix, count[failed])
		return 1
	case count[skipped] > 0:
		r.out("%s %d check(s) passed, %d skipped", prefix, count[passed], count[skipped])
	default:
		r.out("%s all checks passed", prefix)
	}
	return 0
}

// queue proves the scheduler's advisory lock round-trips. 0x53525350 is the scheduler's namespace and key 0 is kept for
// this check, so it cannot collide with a job.
func (r *run) queue(c config.Config, db *tenancy.DB) (check, error) {
	if !c.JobsEnabled {
		return check{"queue", skipped, "skipped (JOBS_ENABLED != 1)"}, nil
	}
	const namespace, key = 0x53525350, 0
	ok := false
	err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_lock($1, $2)", namespace, key).Scan(&ok); err != nil || !ok {
			return err
		}
		_, err := tx.Exec(ctx, "SELECT pg_advisory_unlock($1, $2)", namespace, key)
		return err
	})
	switch {
	case err != nil:
		return check{"queue", failed, err.Error()}, nil
	case !ok:
		return check{"queue", failed, "advisory lock unavailable"}, nil
	}
	return check{"queue", passed, ""}, nil
}

func (r *run) catalogAndCart(c config.Config, db *tenancy.DB) ([]check, error) {
	slug, set := c.Lookup("FUNCTIONAL_CHECK_STORE_SLUG")
	if !set || strings.TrimSpace(slug) == "" {
		slug, _ = c.Lookup("BOOTSTRAP_STORE_SLUG")
	}
	if strings.TrimSpace(slug) == "" {
		return []check{{"catalog", skipped, "skipped (no BOOTSTRAP_STORE_SLUG/FUNCTIONAL_CHECK_STORE_SLUG configured)"},
			{"cart", skipped, "skipped (no store configured)"}}, nil
	}
	if r.Build == nil {
		return nil, errors.New("this build cannot assemble the engine")
	}
	serving := c
	serving.JobsEnabled = false                    // the check starts no jobs, whatever the environment says
	serving.MaintenanceFlagFile = ""               // an update asks while the shop is closed, about the shop it is about to open
	app, err := r.Build(r.ctx, serving, db, r.log) // request lines go to stdout, as there
	if err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	defer app.Close()

	var open struct {
		found     bool
		published bool
	}
	if err := r.one(db, func(ctx context.Context, tx *tenancy.Tx) error {
		var settings json.RawMessage
		err := tx.QueryRow(ctx, "SELECT coalesce(config, '{}'::jsonb) FROM store WHERE slug = $1", slug).Scan(&settings)
		if tenancy.NoRows(err) {
			return nil
		}
		open.found, open.published = err == nil, content.Published(settings)
		return err
	}); err != nil {
		return nil, err
	}
	if open.found && !open.published {
		const reason = "skipped (the store is not published yet)"
		return []check{{"catalog", skipped, reason}, {"cart", skipped, reason}}, nil
	}

	// call answers like app.request: the status, and the body decoded into out when the status is a success.
	call := func(method, path, body string, out any) (int, error) {
		var reader io.Reader
		if body != "" {
			reader = strings.NewReader(body)
		}
		req := httptest.NewRequestWithContext(r.ctx, method, "http://localhost"+path, reader)
		req.RemoteAddr = "127.0.0.1:0"
		req.Header.Set("x-store-slug", slug)
		req.Header.Set("content-type", "application/json")
		w := httptest.NewRecorder()
		app.Handler.ServeHTTP(w, req)
		if !succeeded(w.Code) {
			return w.Code, nil
		}
		return w.Code, json.Unmarshal(w.Body.Bytes(), out)
	}

	skippedAfterCatalog := check{"cart", failed, "skipped (catalog check failed)"}
	// The list carries no SKU (#521): only product detail does. Walk the listing and ask the detail of each product the
	// listing shows as available, until one has a variant a cart can take.
	var catalog check
	sku := ""
	for offset := 0; sku == ""; offset += listPage {
		var page struct {
			Items []struct {
				Slug    string `json:"slug"`
				InStock bool   `json:"inStock"`
			} `json:"items"`
			Total *int `json:"total"`
		}
		status, err := call(http.MethodGet, fmt.Sprintf("/v1/shop/catalog/products?limit=%d&offset=%d", listPage, offset), "", &page)
		if err != nil {
			return nil, err
		}
		if !succeeded(status) {
			return []check{{"catalog", failed, fmt.Sprintf("GET catalog/products -> %d", status)}, skippedAfterCatalog}, nil
		}
		total := len(page.Items)
		if page.Total != nil {
			total = *page.Total
		}
		if offset == 0 {
			catalog = check{"catalog", passed, fmt.Sprintf("%d product(s) visible", total)}
		}
		for _, item := range page.Items {
			if !item.InStock {
				continue
			}
			var product struct {
				Variants []struct {
					SKU       string `json:"sku"`
					InStock   bool   `json:"inStock"`
					Available *int   `json:"availableQuantity"`
				} `json:"variants"`
			}
			status, err := call(http.MethodGet, "/v1/shop/catalog/products/"+url.PathEscape(item.Slug), "", &product)
			if err != nil {
				return nil, err
			}
			if !succeeded(status) {
				return []check{{"catalog", failed, fmt.Sprintf("GET catalog/products/%s -> %d", item.Slug, status)}, skippedAfterCatalog}, nil
			}
			// Detail lists enabled variants only. A null quantity is a variant stock does not limit.
			for _, v := range product.Variants {
				if v.SKU != "" && v.InStock && (v.Available == nil || *v.Available >= 1) {
					sku = v.SKU
					break
				}
			}
			if sku != "" {
				break
			}
		}
		if sku == "" && (len(page.Items) == 0 || offset+len(page.Items) >= total || offset+listPage > maxOffset) {
			// No product, or none that can be bought, is a fact about the store, not about this release.
			reason := "skipped (test store has no buyable product)"
			if total == 0 {
				reason = "skipped (test store has no products)"
			}
			return []check{catalog, {"cart", skipped, reason}}, nil
		}
	}
	failedCart := func(format string, a ...any) []check {
		return []check{catalog, {"cart", failed, fmt.Sprintf(format, a...)}}
	}

	body, err := jsonx.Marshal(map[string]any{"items": []any{map[string]any{"sku": sku, "quantity": 1}}})
	if err != nil {
		return nil, err
	}
	var cart struct {
		Token      string   `json:"token"`
		GrandTotal *float64 `json:"grandTotal"`
		Lines      []struct {
			SKU       string `json:"sku"`
			Available bool   `json:"available"`
		} `json:"lines"`
	}
	status, err := call(http.MethodPost, "/v1/shop/cart", string(body), &cart)
	if err != nil {
		return nil, err
	}
	if !succeeded(status) {
		return failedCart("POST cart -> %d", status), nil
	}
	if cart.Token == "" {
		return failedCart("cart response missing token"), nil
	}
	token := cart.Token
	cart.GrandTotal, cart.Lines = nil, nil
	if status, err = call(http.MethodGet, "/v1/shop/cart/"+token, "", &cart); err != nil {
		return nil, err
	}
	totals := succeeded(status) && cart.GrandTotal != nil
	taken := false
	for _, l := range cart.Lines {
		taken = taken || l.SKU == sku && l.Available
	}
	// This is a dry run, not a real cart: remove it now rather than rely on a paused scheduler (maintenance mode).
	removed, err := r.removeCart(db, slug, token)
	removed = removed && err == nil

	switch {
	case !totals:
		return failedCart("GET cart -> %d, totals present: %t", status, totals), nil
	case !taken:
		return failedCart("cart did not take %s", sku), nil
	case !removed:
		return []check{catalog, {"cart", passed, "created and priced; clean-up failed, the cart expires by itself; no checkout/payment call made"}}, nil
	}
	return []check{catalog, {"cart", passed, "created, priced and cleaned up; no checkout/payment call made"}}, nil
}

// removeCart deletes the dry-run cart inside its store: outside a store row-level security hides it from the delete.
func (r *run) removeCart(db *tenancy.DB, slug, token string) (removed bool, err error) {
	store, err := r.storeID(db, slug)
	if err != nil || store == "" {
		return false, err
	}
	err = db.WithStore(r.ctx, store, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM cart_line WHERE store_id = $1 AND cart_id IN (SELECT id FROM cart WHERE store_id = $1 AND token = $2)", store, token); err != nil {
			return err
		}
		n, err := tx.Exec(ctx, "DELETE FROM cart WHERE store_id = $1 AND token = $2", store, token)
		removed = n > 0
		return err
	})
	return removed && err == nil, err
}

func succeeded(status int) bool { return status >= 200 && status < 300 }
