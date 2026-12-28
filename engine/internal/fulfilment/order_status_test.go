package fulfilment

import (
	"fmt"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The one pass over a store (tabSums) says of every order what the expressions for a single order say: each order state with
// each set of payments, shipments and units.
func TestStatusesOfTheWholeStore(t *testing.T) {
	db := testdb.Owner(t)
	store := testdb.Store(t, db, "status-sums", "{}")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	payments := [][]string{nil, {"Settled"}, {"Authorized"}, {"Declined"}, {"Pending"}, {"Declined", "Authorized"}, {"Authorized", "Failed"}, {"Failed", "Settled"}}
	shipments := [][]string{nil, {"Cancelled"}, {"Shipped"}, {"Delivered"}, {"Delivered", "Shipped"}, {"Delivered", "Cancelled"}, {"Shipped", "Cancelled"}}
	units := [][3]int{{0, 0, 0}, {2, 0, 0}, {2, 1, 0}, {2, 2, 0}, {2, 0, 2}, {2, 1, 1}} // ordered, shipped, cancelled; no line without any
	n := 0
	for _, state := range []string{"PendingPayment", "Paid", "PartiallyRefunded", "Refunded", "Cancelled"} {
		for _, paid := range payments {
			for i, sent := range shipments {
				for j, u := range units {
					n++
					total, metadata := 100, "{}"
					if (i+j)%3 == 1 { // owes money
						total = 150
					}
					if (i+j)%4 == 1 { // an import whose balance nobody knows
						metadata = `{"vendure": {"financialReconciliationV1": {}}}`
					}
					var id string
					if err := db.QueryRow(t.Context(), `INSERT INTO "order" (store_id, code, state, currency, subtotal, grand_total, metadata) VALUES ($1, $2, $3::text::order_state, 'USD', $4, $4, $5::text::jsonb) RETURNING id::text`,
						store, fmt.Sprintf("S%d", n), state, total, metadata).Scan(&id); err != nil {
						t.Fatal(err)
					}
					for k, s := range paid {
						exec(`INSERT INTO payment (store_id, order_id, amount, method, state, created_at) VALUES ($1, $2, 100, 'manual', $3::text::payment_state, timestamptz '2026-01-01' + make_interval(secs => $4))`, store, id, s, k)
					}
					for _, s := range sent {
						exec(`INSERT INTO fulfillment (store_id, order_id, state) VALUES ($1, $2, $3::text::fulfillment_state)`, store, id, s)
					}
					if u[0] > 0 {
						exec(`INSERT INTO order_line (store_id, order_id, variant_sku, variant_name, unit_price, line_subtotal, line_total, quantity, fulfilled_qty, cancelled_qty) VALUES ($1, $2, 'K', 'Thing', 50, 100, 100, $3, $4, $5)`, store, id, u[0], u[1], u[2])
					}
				}
			}
		}
	}
	rows, err := db.Query(t.Context(), `WITH `+tabSums(`"order".store_id = $1`, false)+` SELECT "order".code, `+orders.PaymentStatusWithBalanceSQL()+`, t.payment_status, `+orders.FulfillmentStatusSQL()+`, t.fulfillment_status
		FROM "order" JOIN t ON t.id = "order".id WHERE "order".store_id = $1`, store)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen, read := map[string]bool{}, 0
	for rows.Next() {
		var code, payment, sumPayment, shipping, sumShipping string
		if err := rows.Scan(&code, &payment, &sumPayment, &shipping, &sumShipping); err != nil {
			t.Fatal(err)
		}
		if read++; payment != sumPayment || shipping != sumShipping {
			t.Errorf("%s: %s and %s for the order, %s and %s in the pass over the store", code, payment, shipping, sumPayment, sumShipping)
		}
		seen[payment], seen[shipping] = true, true
	}
	if err := rows.Err(); err != nil || read != n {
		t.Fatalf("%d of %d orders: %v", read, n, err)
	}
	for _, s := range append(enumStrings(orders.PaymentStatuses()), enumStrings(orders.FulfillmentStatuses())...) {
		if !seen[s] {
			t.Errorf("no order here is %s", s)
		}
	}
}

func enumStrings[T ~string](in []T) (out []string) {
	for _, v := range in {
		out = append(out, string(v))
	}
	return out
}
