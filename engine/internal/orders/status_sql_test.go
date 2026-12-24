package orders_test

import (
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/orders"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The select-list form of the payment status answers like the form filters use, and pages keep their order.
func TestPaymentStatusColumn(t *testing.T) {
	db := testdb.Owner(t)
	store := testdb.Store(t, db, "status-column", "{}")
	// newest payment last; each refund belongs to the order's first payment
	cases := []struct {
		code, state       string
		payments, refunds []string
		want              string
	}{
		{"paid", "Paid", []string{"Settled"}, nil, "paid"},
		{"partly-refunded", "PartiallyRefunded", []string{"Settled"}, []string{"Settled"}, "partially_refunded"},
		{"refunded", "Refunded", []string{"Settled"}, []string{"Settled"}, "refunded"},
		{"refund-pending", "Paid", []string{"Settled"}, []string{"Pending"}, "paid"},
		{"refund-failed", "Paid", []string{"Settled"}, []string{"Failed"}, "paid"},
		{"no-payment", "PendingPayment", nil, nil, "pending"},
		{"declined-then-authorized", "PendingPayment", []string{"Declined", "Authorized"}, nil, "authorized"},
		{"authorized-then-failed", "PendingPayment", []string{"Authorized", "Failed"}, nil, "failed"},
		{"cancelled-no-payment", "Cancelled", nil, nil, "pending"},
		{"cancelled-settled", "Cancelled", []string{"Declined", "Settled", "Authorized"}, nil, "paid"},
		{"cancelled-authorized", "Cancelled", []string{"Failed", "Authorized"}, nil, "voided"},
		{"cancelled-declined", "Cancelled", []string{"Declined", "Pending"}, nil, "failed"},
		{"cancelled-failed", "Cancelled", []string{"Failed", "Failed"}, nil, "failed"},
		{"cancelled-pending", "Cancelled", []string{"Pending"}, nil, "pending"},
	}
	for i, c := range cases {
		var id string
		if err := db.QueryRow(t.Context(), `INSERT INTO "order" (store_id, code, state, currency, subtotal, grand_total, created_at)
			VALUES ($1, $2, $3::text::order_state, 'USD', 100, 100, timestamptz '2026-01-01' + make_interval(days => $4)) RETURNING id::text`, store, c.code, c.state, i).Scan(&id); err != nil {
			t.Fatal(err)
		}
		first := ""
		for n, state := range c.payments {
			var payment string
			if err := db.QueryRow(t.Context(), `INSERT INTO payment (store_id, order_id, amount, method, state, created_at)
				VALUES ($1, $2, 100, 'manual', $3::text::payment_state, timestamptz '2026-01-01' + make_interval(secs => $4)) RETURNING id::text`, store, id, state, n).Scan(&payment); err != nil {
				t.Fatal(err)
			}
			if first == "" {
				first = payment
			}
		}
		for _, state := range c.refunds {
			if _, err := db.Exec(t.Context(), `INSERT INTO refund (store_id, payment_id, order_id, amount, state) VALUES ($1, $2, $3, 10, $4::text::refund_state)`, store, first, id, state); err != nil {
				t.Fatal(err)
			}
		}
	}
	read := func(status string, limit, offset int) (codes, statuses []string) {
		rows, err := db.Query(t.Context(), `SELECT "order".code, `+status+` FROM "order" WHERE "order".store_id = $1
			ORDER BY "order".created_at DESC, "order".id DESC LIMIT $2 OFFSET $3`, store, limit, offset)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var code, s string
			if err := rows.Scan(&code, &s); err != nil {
				t.Fatal(err)
			}
			codes, statuses = append(codes, code), append(statuses, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return codes, statuses
	}
	var codes, want []string
	for _, c := range slices.Backward(cases) {
		codes, want = append(codes, c.code), append(want, c.want)
	}
	for _, f := range []struct{ name, sql string }{{"filter", orders.PaymentStatusWithBalanceSQL()}, {"column", orders.PaymentStatusWithBalanceColumnSQL()}} {
		var gotCodes, got []string
		for offset := 0; offset < len(cases); offset += 4 {
			c, s := read(f.sql, 4, offset)
			gotCodes, got = append(gotCodes, c...), append(got, s...)
		}
		if !slices.Equal(gotCodes, codes) || !slices.Equal(got, want) {
			t.Errorf("%s:\n got %v %v\nwant %v %v", f.name, gotCodes, got, codes, want)
		}
	}
}
