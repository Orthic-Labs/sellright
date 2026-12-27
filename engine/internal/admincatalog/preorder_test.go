package admincatalog

import (
	"net/http"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A pre-order reserves nothing. When its product goes into normal sale, the units still owed must not be sold again.
func TestOpenPreOrdersKeepTheirUnits(t *testing.T) {
	_, send := staffed(t, testdb.Open(t, "4"), "pre-order-ends")
	c := testdb.Owner(t)
	var variant string
	if err := c.QueryRow(t.Context(), `WITH s AS (SELECT id FROM store WHERE slug = 'pre-order-ends'), p AS (INSERT INTO product (store_id, slug, name, status) SELECT id, 'p', 'P', 'active' FROM s RETURNING id)
		INSERT INTO product_variant (store_id, product_id, sku, name, price, is_pre_order) SELECT s.id, p.id, 'PRE-1', 'P', 100, true FROM s, p RETURNING id::text`).Scan(&variant); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(t.Context(), "INSERT INTO stock (variant_id, store_id, on_hand, allocated) SELECT id, store_id, 10, 0 FROM product_variant WHERE id = $1", variant); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		code, state, metadata string
		quantity, shipped     int
	}{{"O-1", "Paid", "{}", 3, 1}, {"O-2", "PendingPayment", "{}", 1, 0}, {"O-3", "Cancelled", "{}", 5, 0}, {"O-4", "Paid", `{"vendure":{}}`, 4, 0}} {
		if _, err := c.Exec(t.Context(), `WITH o AS (INSERT INTO "order" (store_id, code, state, grand_total, subtotal, metadata, is_pre_order) SELECT store_id, $2, $3::text::order_state, 100, 100, $4::text::jsonb, true FROM product_variant WHERE id = $1 RETURNING id, store_id)
			INSERT INTO order_line (store_id, order_id, variant_id, quantity, fulfilled_qty, unit_price, line_subtotal, line_total, variant_sku, variant_name) SELECT store_id, id, $1, $5, $6, 100, 100, 100, 'PRE-1', 'P' FROM o`,
			variant, o.code, o.state, o.metadata, o.quantity, o.shipped); err != nil {
			t.Fatal(err)
		}
	}
	reserved := func(want int, change string) {
		t.Helper()
		if w := send("PATCH", "/v1/admin/variants/"+variant, "application/json", change); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", change, w.Code, w.Body)
		}
		var got int
		if err := c.QueryRow(t.Context(), "SELECT allocated FROM stock WHERE variant_id = $1", variant).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d units reserved (%v), want %d", change, got, err, want)
		}
	}
	reserved(0, `{"price":200}`)
	reserved(3, `{"isPreOrder":false}`) // two left of the first order and one of the second
	reserved(3, `{"isPreOrder":false}`)
}
