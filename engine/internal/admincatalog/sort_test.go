package admincatalog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// TestListsAreSortedAsAsked: every column of the product and customer lists, both ways, over the whole list and not one page of it (#646).
func TestListsAreSortedAsAsked(t *testing.T) {
	_, send := staffed(t, testdb.Open(t, "4"), "sorted-shop")
	c := testdb.Owner(t)
	for _, sql := range []string{
		`INSERT INTO product (store_id, slug, name, status) SELECT s.id, v.slug, v.name, v.status::product_status FROM store s, (VALUES ('a', 'Apron', 'draft'), ('b', 'Bowl', 'active'), ('c', 'Cup', 'active')) v(slug, name, status) WHERE s.slug = 'sorted-shop'`,
		`INSERT INTO product_variant (store_id, product_id, sku, name, price) SELECT p.store_id, p.id, v.sku, v.sku, v.price FROM product p JOIN store s ON s.id = p.store_id AND s.slug = 'sorted-shop' JOIN (VALUES ('b', 'B1', 900), ('b', 'B2', 700), ('c', 'C1', 300)) v(slug, sku, price) ON v.slug = p.slug`,
		`INSERT INTO stock (variant_id, store_id, on_hand) SELECT v.id, v.store_id, CASE v.sku WHEN 'C1' THEN 9 ELSE 1 END FROM product_variant v JOIN store s ON s.id = v.store_id AND s.slug = 'sorted-shop'`,
		`INSERT INTO customer (store_id, email, first_name, created_at) SELECT s.id, v.email, v.name, v.at::timestamptz FROM store s, (VALUES ('z@example.com', 'ann', '2026-01-02'), ('m@example.com', 'Bea', '2026-01-03'), ('A@example.com', NULL, '2026-01-01')) v(email, name, at) WHERE s.slug = 'sorted-shop'`,
		`INSERT INTO "order" (store_id, customer_id, code, state, currency, subtotal, grand_total) SELECT c.store_id, c.id, 'SORT-' || v.n, 'Paid', 'USD', v.total, v.total FROM customer c JOIN store s ON s.id = c.store_id AND s.slug = 'sorted-shop' JOIN (VALUES (1, 'z@example.com', 500), (2, 'z@example.com', 100), (3, 'm@example.com', 900)) v(n, email, total) ON v.email = c.email`,
	} {
		if _, err := c.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) string {
		t.Helper()
		w := send("GET", path, "", "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		var got struct {
			Items []struct{ Slug, Email string }
			Total int
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.Total != 3 {
			t.Errorf("%s: total %d", path, got.Total)
		}
		var out []string
		for _, x := range got.Items {
			out = append(out, x.Slug+strings.ToLower(strings.TrimSuffix(x.Email, "@example.com")))
		}
		return strings.Join(out, "")
	}
	for sort, want := range map[string]string{"": "abc", "?sort=name": "abc", "?sort=-name": "cba", "?sort=price": "cba", "?sort=-price": "bca", "?sort=stock": "abc", "?sort=-stock": "cba", "?sort=variants": "acb", "?sort=-variants": "bca"} {
		if got := get("/v1/admin/products" + sort); got != want {
			t.Errorf("products %s: %s, want %s", sort, got, want)
		}
	}
	if up, down := get("/v1/admin/products?sort=status"), get("/v1/admin/products?sort=-status"); up != "abc" || down != "bca" {
		t.Errorf("products by status: %s and %s", up, down)
	}
	for sort, want := range map[string]string{"": "mza", "?sort=joined": "azm", "?sort=name": "azm", "?sort=-name": "mza", "?sort=email": "amz", "?sort=-email": "zma", "?sort=orders": "amz", "?sort=-orders": "zma", "?sort=spent": "azm", "?sort=-spent": "mza"} {
		if got := get("/v1/admin/customers" + sort); got != want {
			t.Errorf("customers %s: %s, want %s", sort, got, want)
		}
	}
	if first, second := get("/v1/admin/customers?sort=-spent&pageSize=2"), get("/v1/admin/customers?sort=-spent&pageSize=2&page=2"); first+second != "mza" {
		t.Errorf("the pages of a sorted list: %s and %s", first, second)
	}
	if w := send("GET", "/v1/admin/products?sort=id;drop", "", ""); w.Code != 400 {
		t.Errorf("an order that is not on offer: %d", w.Code)
	}
}
